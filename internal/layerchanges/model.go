// Package layerchanges turns one workflow event into the example-layer build rows
// it must run (ADR 0010, #189).
//
// Two levels of selection keep the workflow honest: the workflow's own `paths`
// envelope stops an unrelated event from starting it, and this package narrows a
// relevant event to the contexts whose inputs changed. Discovery is the
// filesystem, not a name table, so a new `examples/layers/<name>` joins the matrix
// without a YAML edit.
package layerchanges

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

// SelectionError is a selection that must stop the workflow, never an empty
// success. Every refusal from this package carries this type.
type SelectionError struct {
	Message string
}

func (e *SelectionError) Error() string { return e.Message }

func refuse(format string, args ...any) error {
	return &SelectionError{Message: fmt.Sprintf(format, args...)}
}

// LayerName is an example layer directory name, validated on construction.
type LayerName string

// Sha is a full 40-hex commit SHA, validated on construction.
type Sha string

func (s Sha) String() string { return string(s) }

// EventKind is one of the three workflow events this selector routes.
type EventKind string

const (
	EventPullRequest      EventKind = "pull_request"
	EventPush             EventKind = "push"
	EventWorkflowDispatch EventKind = "workflow_dispatch"
)

// Architecture is one native CI runner and the platform it builds.
type Architecture struct {
	Name   string
	Runner string
}

// CI runners only. QEMU is not an acceptance path, so the requested platform and
// the runner are one decision rather than two.
var architectures = []Architecture{
	{Name: "amd64", Runner: "ubuntu-24.04"},
	{Name: "arm64", Runner: "ubuntu-24.04-arm"},
}

const (
	// Job budgets include checkout, Go setup, toolchain assertion, avm-ci build,
	// prerequisites, the cold build, summary and upload (ADR 0010, ADR 0017).
	genericTimeoutMinutes      = 160
	runtimeSuiteTimeoutMinutes = 235
	// The cold-build step: the layer runner's own supervisor plus two TERM-grace
	// windows (ADR 0010, and ADR 0014 for the egress phases). A layer with an
	// egress fixture runs the smoke inside it and gets the larger pair.
	coldBuildTimeoutMinutes       = 80  // 4500 + 2 x 90 = 4680 < 4800
	egressColdBuildTimeoutMinutes = 105 // 5700 + 2 x 290 = 6280 < 6300
	// Chrome is the one context with a runtime suite after its cold build, so it
	// is the one row that needs the larger job budget.
	chromeLayer = "chrome-devtools"
)

var runtimeSuiteLayers = map[string]struct{}{
	chromeLayer: {},
}

// Both names are matched against the whole string at every call site: a `$`
// anchor in the predecessor accepted one trailing newline, so `rust-dev\n` would
// name a directory that does not exist and an unwrapped SHA would reach git as
// two arguments.
var (
	namePattern = regexp.MustCompile(`\A[a-z0-9][a-z0-9-]*\z`)
	shaPattern  = regexp.MustCompile(`\A[0-9a-f]{40}\z`)
)

const (
	layersRelative = "examples/layers"
	egressFixtures = "script/test/fixtures/network-requests/"
	gitTimeout     = 60  // seconds
	fetchTimeout   = 120 // seconds
	zeroSHAValue   = "0000000000000000000000000000000000000000"
)

// ZeroSha is the all-zero endpoint GitHub sends for a branch that has no before
// commit.
var ZeroSha = Sha(zeroSHAValue)

// ParseLayerName validates a candidate example layer directory name.
func ParseLayerName(value string) (LayerName, error) {
	if !namePattern.MatchString(value) {
		return "", refuse("invalid example layer name: %s", pyValue(value))
	}
	return LayerName(value), nil
}

// ParseSha validates a full 40-hex commit SHA.
func ParseSha(value string) (Sha, error) {
	if !shaPattern.MatchString(value) {
		return "", refuse("not a full 40-hex commit SHA: %s", pyValue(value))
	}
	return Sha(value), nil
}

// ParseEventKind validates one of the three routed workflow events.
func ParseEventKind(value string) (EventKind, error) {
	switch EventKind(value) {
	case EventPullRequest:
		return EventPullRequest, nil
	case EventPush:
		return EventPush, nil
	case EventWorkflowDispatch:
		return EventWorkflowDispatch, nil
	default:
		return "", refuse("unsupported event name: %s", pyValue(value))
	}
}

// pyValue renders a value in the predecessor's Python-repr shape, so refusals
// that name an invalid value read the same way.
func pyValue(value any) string {
	switch typed := value.(type) {
	case nil:
		return "None"
	case string:
		return pyQuote(typed)
	default:
		return fmt.Sprintf("%v", typed)
	}
}

func pyQuote(value string) string {
	quote := '\''
	if strings.ContainsRune(value, '\'') && !strings.ContainsRune(value, '"') {
		quote = '"'
	}
	var builder strings.Builder
	builder.WriteRune(quote)
	for _, r := range value {
		switch r {
		case '\\':
			builder.WriteString(`\\`)
		case '\n':
			builder.WriteString(`\n`)
		case '\r':
			builder.WriteString(`\r`)
		case '\t':
			builder.WriteString(`\t`)
		case quote:
			builder.WriteByte('\\')
			builder.WriteRune(quote)
		default:
			if r < 0x20 || r == 0x7f {
				fmt.Fprintf(&builder, `\x%02x`, r)
				continue
			}
			builder.WriteRune(r)
		}
	}
	builder.WriteRune(quote)
	return builder.String()
}

// Row is one matrix row, in the field order the workflow's JSON consumer expects.
type Row struct {
	Layer        string `json:"layer"`
	Arch         string `json:"arch"`
	Platform     string `json:"platform"`
	Runner       string `json:"runner"`
	Timeout      int    `json:"timeout"`
	BuildTimeout int    `json:"build_timeout"`
}

// Matrix is the workflow's matrix object. Include is always a list, even when
// empty, so a selection with no layers serializes as {"include":[]}.
type Matrix struct {
	Include []Row `json:"include"`
}

// LayerJob is one row's layer/architecture decision before budgets are applied.
type LayerJob struct {
	Layer        LayerName
	Architecture Architecture
	Egress       bool
}

// MatrixRow applies the row and cold-build budgets to one job.
func (j LayerJob) MatrixRow() Row {
	timeout := genericTimeoutMinutes
	if _, runtimeSuite := runtimeSuiteLayers[string(j.Layer)]; runtimeSuite {
		timeout = runtimeSuiteTimeoutMinutes
	}
	if j.Egress {
		timeout += egressColdBuildTimeoutMinutes - coldBuildTimeoutMinutes
	}
	buildTimeout := coldBuildTimeoutMinutes
	if j.Egress {
		buildTimeout = egressColdBuildTimeoutMinutes
	}
	return Row{
		Layer:        string(j.Layer),
		Arch:         j.Architecture.Name,
		Platform:     "linux/" + j.Architecture.Name,
		Runner:       j.Architecture.Runner,
		Timeout:      timeout,
		BuildTimeout: buildTimeout,
	}
}

// Selection is the routing decision for one event.
type Selection struct {
	Layers       []LayerName
	Removed      []LayerName
	Reasons      []string
	EgressLayers map[string]struct{}
}

// Jobs expands the selected layers across both native architectures.
func (s Selection) Jobs() []LayerJob {
	jobs := make([]LayerJob, 0, len(s.Layers)*len(architectures))
	for _, layer := range s.Layers {
		_, egress := s.EgressLayers[string(layer)]
		for _, architecture := range architectures {
			jobs = append(jobs, LayerJob{
				Layer:        layer,
				Architecture: architecture,
				Egress:       egress,
			})
		}
	}
	return jobs
}

// ChangeEvent is the parsed workflow event before any git work.
type ChangeEvent struct {
	Kind      EventKind
	Base      *Sha
	Head      *Sha
	AllLayers bool
	Reason    string
}

// Routing table (see ADR 0010): a change here selects every layer, because these
// files are inputs to every build; a change to a layer's own directory selects
// that layer. Anything else changes no layer, and editing a base recipe does not
// change an example's frozen released parent.
var sharedInputs = map[string]struct{}{
	"script/ci/layer-changes.sh":            {},
	"script/ci/layer-build.sh":              {},
	"script/ci/assert-go-toolchain.sh":      {},
	"go.mod":                                {},
	"go.sum":                                {},
	"script/test/host-watchdog.py":          {},
	"script/test/require-daemon-builder.sh": {},
	"script/ci/apt-install.sh":              {},
	"script/test/contracts.sh":              {},
	"script/test/example-layers.sh":         {},
	// The reviewed ARG sets: the awk gate's data, read for every layer's verdict.
	"script/test/reviewed-args.txt":        {},
	".github/workflows/contracts.yml":      {},
	".github/workflows/example-layers.yml": {},
	// Kept during the rename transition so a merge-base that predates it still
	// schedules the renamed workflow.
	".github/workflows/chrome-example.yml": {},
	// Parent inventory and source policy: every layer's parent is decided there.
	"images/parent-pins.json": {},
	// Every layer's INSPECT phase checks the built image's request labels.
	"script/test/network_requests.py": {},
}

type prefixReason struct {
	prefix string
	reason string
}

var (
	sharedPrefixes = []prefixReason{
		{"script/test/image-sources/", "shared parent inventory or source policy"},
		{"cmd/avm-ci/", "shared CI binary source"},
		{"internal/layerbuild/", "shared CI binary source"},
		{"vendor/", "shared build input"},
	}
	selectorPrefixes = []prefixReason{
		{"internal/layerchanges/", "shared selector source"},
	}
)

var chromeInputs = map[string]struct{}{
	"script/test/chrome-example.sh":          {},
	"script/test/chrome-example-watchdog.sh": {},
	"script/build/chrome-mcp-provenance.sh":  {},
}

var chromePrefixes = []string{"script/test/fixtures/chrome-example/"}

// Network-request egress smoke (ADR 0014): its runner, the reused addon and the
// proxy pin select every layer that has a fixture; a fixture directory selects
// its own layer. Discovery is the filesystem, like the layers themselves. The
// proxy-pin reader is copied into the runner (no shared helper), so the runner
// path covers it.
var egressInputs = map[string]struct{}{
	"script/test/network-requests-egress.sh":                    {},
	"script/test/fixtures/installer-egress/addon.py":            {},
	"script/test/fixtures/installer-egress/mitmproxy-image.ref": {},
}

// ParseEvent turns one workflow payload into a change event.
func ParseEvent(name string, payload any) (ChangeEvent, error) {
	object, isObject := payload.(map[string]any)
	if !isObject {
		return ChangeEvent{}, refuse("event payload is not a JSON object")
	}
	kind, err := ParseEventKind(name)
	if err != nil {
		return ChangeEvent{}, err
	}
	if kind == EventWorkflowDispatch {
		return ChangeEvent{Kind: kind, AllLayers: true, Reason: "manual dispatch selects every layer"}, nil
	}
	if kind == EventPullRequest {
		value, present := object["pull_request"]
		request, isObject := value.(map[string]any)
		if !present || !isObject {
			return ChangeEvent{}, refuse("pull_request event without a pull_request object")
		}
		base, err := eventSha(nestedSha(request["base"]), "pull_request.base.sha")
		if err != nil {
			return ChangeEvent{}, err
		}
		head, err := eventSha(nestedSha(request["head"]), "pull_request.head.sha")
		if err != nil {
			return ChangeEvent{}, err
		}
		return ChangeEvent{Kind: kind, Base: &base, Head: &head}, nil
	}
	before, err := eventSha(object["before"], "before")
	if err != nil {
		return ChangeEvent{}, err
	}
	after, err := eventSha(object["after"], "after")
	if err != nil {
		return ChangeEvent{}, err
	}
	if before == ZeroSha {
		// A new branch: there is no earlier endpoint to compare, so the safe
		// answer is every layer rather than none.
		return ChangeEvent{Kind: kind, AllLayers: true, Reason: "push without a before commit"}, nil
	}
	return ChangeEvent{Kind: kind, Base: &before, Head: &after}, nil
}

// nestedSha accepts GitHub's nested endpoint object as well as a bare SHA.
func nestedSha(value any) any {
	if object, isObject := value.(map[string]any); isObject {
		return object["sha"]
	}
	return value
}

func eventSha(value any, field string) (Sha, error) {
	text, isString := value.(string)
	if !isString || !shaPattern.MatchString(text) {
		return "", refuse("%s is not a full 40-hex commit SHA: %s", field, pyValue(value))
	}
	return Sha(text), nil
}

// DiscoverLayers lists every real build context under examples/layers, in name
// order. A symlinked context or recipe is refused rather than followed.
func DiscoverLayers(root string) ([]LayerName, error) {
	directory := filepath.Join(root, filepath.FromSlash(layersRelative))
	info, err := os.Stat(directory)
	if err != nil || !info.IsDir() {
		return nil, refuse("missing example layer directory: %s", layersRelative)
	}
	entries, err := os.ReadDir(directory)
	if err != nil {
		return nil, refuse("missing example layer directory: %s", layersRelative)
	}
	found := make([]LayerName, 0, len(entries))
	for _, entry := range entries {
		name := entry.Name()
		path := filepath.Join(directory, name)
		entryInfo, err := os.Lstat(path)
		if err != nil {
			return nil, refuse("cannot read example layer %s: %v", name, err)
		}
		if entryInfo.Mode()&os.ModeSymlink != 0 {
			return nil, refuse("example layer %s is a symlink", name)
		}
		if !entryInfo.IsDir() {
			continue
		}
		recipePath := filepath.Join(path, "Dockerfile")
		recipeInfo, err := os.Lstat(recipePath)
		if err == nil && recipeInfo.Mode()&os.ModeSymlink != 0 {
			return nil, refuse("example layer %s Dockerfile is a symlink", name)
		}
		if err != nil || !recipeInfo.Mode().IsRegular() {
			return nil, refuse("example layer %s has no regular Dockerfile", name)
		}
		layer, err := ParseLayerName(name)
		if err != nil {
			return nil, err
		}
		found = append(found, layer)
	}
	return found, nil
}

// DiscoverEgressLayers is the known layers that have an egress fixture.
//
// A symlink counts, so the larger ceiling follows the same fact the layer runner
// refuses in PREFLIGHT: the bound is chosen by what is on disk, never by a list
// of layer names.
func DiscoverEgressLayers(root string, layers []LayerName) map[string]struct{} {
	found := map[string]struct{}{}
	directory := filepath.Join(root, filepath.FromSlash(egressFixtures))
	info, err := os.Stat(directory)
	if err != nil || !info.IsDir() {
		return found
	}
	for _, layer := range layers {
		child := filepath.Join(directory, string(layer))
		childInfo, err := os.Lstat(child)
		if err != nil {
			continue
		}
		if childInfo.Mode()&os.ModeSymlink != 0 || childInfo.IsDir() {
			found[string(layer)] = struct{}{}
		}
	}
	return found
}

// SelectLayers routes changed paths to the layer matrix.
func SelectLayers(layers []LayerName, paths []string, allLayers bool, egressLayers map[string]struct{}) (Selection, error) {
	known := make(map[string]struct{}, len(layers))
	for _, layer := range layers {
		known[string(layer)] = struct{}{}
	}
	selected := make(map[string]struct{})
	if allLayers {
		for name := range known {
			selected[name] = struct{}{}
		}
	}
	removed := make(map[string]struct{})
	reasons := make(map[string]struct{})
	for _, path := range paths {
		if reason, shared := sharedReason(path); shared {
			for name := range known {
				selected[name] = struct{}{}
			}
			reasons[reason] = struct{}{}
			continue
		}
		if isEgressInput(path) {
			for name := range egressLayers {
				if _, isKnown := known[name]; isKnown {
					selected[name] = struct{}{}
				}
			}
			reasons[fmt.Sprintf("egress smoke input: %s", path)] = struct{}{}
			continue
		}
		if egressContext, isFixture := egressFixtureLayer(path); isFixture {
			if _, isKnown := known[egressContext]; isKnown {
				selected[egressContext] = struct{}{}
				reasons[fmt.Sprintf("%s egress fixture changed", egressContext)] = struct{}{}
			} else {
				removed[egressContext] = struct{}{}
				reasons[fmt.Sprintf("%s egress fixture for an unknown layer", egressContext)] = struct{}{}
			}
			continue
		}
		if isChromeInput(path) {
			if _, isKnown := known[chromeLayer]; isKnown {
				selected[chromeLayer] = struct{}{}
			}
			reasons["chrome-devtools runtime inputs changed"] = struct{}{}
			continue
		}
		context, isLayer := layerSegment(path)
		if !isLayer {
			continue
		}
		if _, isKnown := known[context]; isKnown {
			selected[context] = struct{}{}
			reasons[fmt.Sprintf("%s inputs changed", context)] = struct{}{}
		} else {
			removed[context] = struct{}{}
			reasons[fmt.Sprintf("%s context removed or not buildable", context)] = struct{}{}
		}
	}
	selection := Selection{
		Layers:       make([]LayerName, 0, len(selected)),
		Removed:      make([]LayerName, 0, len(removed)),
		Reasons:      sortedSet(reasons),
		EgressLayers: map[string]struct{}{},
	}
	for _, name := range sortedKeys(selected) {
		layer, err := ParseLayerName(name)
		if err != nil {
			return Selection{}, err
		}
		selection.Layers = append(selection.Layers, layer)
	}
	for _, name := range sortedKeys(removed) {
		layer, err := ParseLayerName(name)
		if err != nil {
			return Selection{}, err
		}
		selection.Removed = append(selection.Removed, layer)
	}
	for _, layer := range layers {
		if _, egress := egressLayers[string(layer)]; egress {
			selection.EgressLayers[string(layer)] = struct{}{}
		}
	}
	return selection, nil
}

// MatrixFor renders the selection's jobs as the workflow matrix object.
func MatrixFor(selection Selection) Matrix {
	jobs := selection.Jobs()
	rows := make([]Row, 0, len(jobs))
	for _, job := range jobs {
		rows = append(rows, job.MatrixRow())
	}
	return Matrix{Include: rows}
}

func sharedReason(path string) (string, bool) {
	if _, shared := sharedInputs[path]; shared {
		return fmt.Sprintf("shared build input: %s", path), true
	}
	for _, entry := range sharedPrefixes {
		if strings.HasPrefix(path, entry.prefix) {
			return fmt.Sprintf("%s: %s", entry.reason, path), true
		}
	}
	for _, entry := range selectorPrefixes {
		if strings.HasPrefix(path, entry.prefix) {
			return fmt.Sprintf("%s: %s", entry.reason, path), true
		}
	}
	return "", false
}

func hasPrefix(path string, prefixes []string) bool {
	for _, prefix := range prefixes {
		if strings.HasPrefix(path, prefix) {
			return true
		}
	}
	return false
}

func isChromeInput(path string) bool {
	if _, chrome := chromeInputs[path]; chrome {
		return true
	}
	return hasPrefix(path, chromePrefixes)
}

func isEgressInput(path string) bool {
	if _, egress := egressInputs[path]; egress {
		return true
	}
	if !strings.HasPrefix(path, egressFixtures) {
		return false
	}
	layer, _ := egressFixtureLayer(path)
	return layer == ""
}

// egressFixtureLayer names the layer whose fixture directory holds path, or ""
// for a shared fixture. The second result is false when path is not under the
// fixture root at all.
func egressFixtureLayer(path string) (string, bool) {
	if !strings.HasPrefix(path, egressFixtures) {
		return "", false
	}
	name, remainder, found := strings.Cut(strings.TrimPrefix(path, egressFixtures), "/")
	if !found || remainder == "" {
		return "", true
	}
	return name, true
}

// layerSegment names the layer whose directory contains path, matching whole
// path segments only.
func layerSegment(path string) (string, bool) {
	parts := strings.Split(path, "/")
	if len(parts) < 3 || parts[0] != "examples" || parts[1] != "layers" {
		return "", false
	}
	name := parts[2]
	if !namePattern.MatchString(name) {
		return "", false
	}
	return name, true
}

func sortedKeys(set map[string]struct{}) []string {
	keys := make([]string, 0, len(set))
	for key := range set {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}

func sortedSet(set map[string]struct{}) []string {
	return sortedKeys(set)
}
