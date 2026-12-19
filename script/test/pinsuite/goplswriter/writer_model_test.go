package goplswriter

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/gregwebs/agent-vm-images/script/test/pinsuite/goplsfixture"
)

const (
	rootModule       = "golang.org/x/tools/gopls"
	pinnedGo         = "1.27.3"
	pinnedRelease    = "v0.0.1"
	rowCount         = 31
	minComparisons   = 38
	minComparedFiles = 6
	minRequests      = 1
	minChildren      = 1
	syncBound        = 180 * time.Second
)

var dataPath = goplsfixture.Data
var dockerfilePath = goplsfixture.Dockerfile

var destinations = []string{
	dataPath + "/go.mod", dataPath + "/go.sum", dataPath + "/pin.json",
	dataPath + "/gopls.go.mod", dataPath + "/THIRD_PARTY_LICENSES", dockerfilePath,
}

var publishedModes = map[string]int{
	dataPath + "/go.mod": 0o644, dataPath + "/go.sum": 0o644,
	dataPath + "/pin.json": 0o644, dataPath + "/gopls.go.mod": 0o644,
	dataPath + "/THIRD_PARTY_LICENSES": 0o644, dockerfilePath: 0o644,
}

var scratchPrefixes = []string{"upgrade-gopls.", "gopls-closure-proposal."}

var reviewArgs = []string{"--review-determination", goplsfixture.ReviewedOn, "--reviewer", goplsfixture.Reviewer}

type writerSuite struct {
	passed   int
	failures []string
}

func (s *writerSuite) Check(name string, condition bool, detail string) bool {
	if condition {
		s.passed++
		return true
	}
	if detail != "" {
		s.failures = append(s.failures, name+": "+detail)
	} else {
		s.failures = append(s.failures, name)
	}
	return false
}

func progress(format string, args ...any) {
	fmt.Printf(format+"\n", args...)
}

// --- normalization ----------------------------------------------------------

func replaceScratch(text, prefix, token string) string {
	var out strings.Builder
	index := 0
	for {
		found := strings.Index(text[index:], prefix)
		if found < 0 {
			out.WriteString(text[index:])
			return out.String()
		}
		found += index
		out.WriteString(text[index:found])
		start := found + len(prefix)
		end := start
		for end < len(text) && isAlphaNum(text[end]) {
			end++
		}
		valid := end-start >= 6 && (end == len(text) || (text[end] != '-' && !isAlphaNum(text[end])))
		if valid {
			out.WriteString(token)
			index = end
			continue
		}
		out.WriteString(text[found : found+len(prefix)])
		index = found + len(prefix)
	}
}

func isAlphaNum(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9')
}

func findScratchPrefix(text, prefix string) string {
	index := 0
	for {
		found := strings.Index(text[index:], prefix)
		if found < 0 {
			return ""
		}
		found += index
		start := found + len(prefix)
		end := start
		for end < len(text) && isAlphaNum(text[end]) {
			end++
		}
		if end-start >= 6 && (end == len(text) || (text[end] != '-' && !isAlphaNum(text[end]))) {
			return text[found:end]
		}
		index = found + len(prefix)
	}
}

func normalize(text, root, tmpdir, proxy string) string {
	type replacement struct{ value, token string }
	real := func(path string) string {
		if resolved, err := filepath.EvalSymlinks(path); err == nil {
			return resolved
		}
		return path
	}
	replacements := []replacement{
		{tmpdir, "<TMP>"}, {real(tmpdir), "<TMP>"},
		{root, "<ROOT>"}, {real(root), "<ROOT>"},
		{proxy, "<PROXY>"},
	}
	sort.SliceStable(replacements, func(i, j int) bool {
		return len(replacements[i].value) > len(replacements[j].value)
	})
	for _, entry := range replacements {
		if entry.value != "" {
			text = strings.ReplaceAll(text, entry.value, entry.token)
		}
	}
	text = replaceScratch(text, "upgrade-gopls.publish.", "<PUBWORK>")
	text = replaceScratch(text, "upgrade-gopls.", "<WORK>")
	text = replaceScratch(text, "gopls-closure-proposal.", "<PROPOSAL>")
	return text
}

type classifierEntry struct {
	kind    string
	pattern *regexp.Regexp
}

var classifier = []classifierEntry{
	{"summary-gopls", regexp.MustCompile(`^gopls: (\S+) -> (\S+)$`)},
	{"summary-go", regexp.MustCompile(`^go:\s+(\S+) -> (\S+)$`)},
	{"summary-directive", regexp.MustCompile(`^go directive: (\S+) -> (\S+)$`)},
	{"summary-module", regexp.MustCompile(`^module (\S+): (\S+) -> (\S+)$`)},
	{"summary-modules", regexp.MustCompile(`^modules: (\d+) selected, (\d+) unchanged$`)},
	{"summary-gosum", regexp.MustCompile(`^go\.sum: (\d+) -> (\d+) lines, (\d+) added, (\d+) removed$`)},
	{"summary-gosum-line", regexp.MustCompile(`^  ([+-]) (\S+) (\S+) (\S+)$`)},
	{"summary-file", regexp.MustCompile(`^files\[([\w.]+)\]: (\S+) -> (\S+)$`)},
	{"summary-notice", regexp.MustCompile(`^notice (\S+) (\S+): \((\S+)\) -> (\S+)$`)},
	{"summary-notices", regexp.MustCompile(`^notice files: (\d+) transported$`)},
	{"summary-signatures", regexp.MustCompile(`^signature inventory: (\d+) record\(s\)$`)},
	{"summary-determination", regexp.MustCompile(`^determination: carried=(\w+) reviewer=(\S*) reviewed_on=(\S*)$`)},
	{"summary-determination-proposed", regexp.MustCompile(`^determination: (\w+) \(carried=(\w+)\)$`)},
	{"summary-digests", regexp.MustCompile(`^scope digests: go\.mod=(\S+) go\.sum=(\S+)$`)},
	{"summary-git-diff", regexp.MustCompile(`^git diff -- (\S+ ?\S*)$`)},
	{"missing-prerequisite", regexp.MustCompile(`^missing prerequisite: (\S+)$`)},
	{"report-published", regexp.MustCompile(`^gopls-closure: published \((\S+)\):$`)},
	{"report-destination", regexp.MustCompile(`^  (examples/\S+)$`)},
	{"report-unchanged", regexp.MustCompile(`^gopls-closure: unchanged \((\S+)\); nothing published$`)},
	{"check-verified", regexp.MustCompile(`^gopls-closure: committed closure verified$`)},
	{"check-gopls", regexp.MustCompile(`^gopls=(\S+)$`)},
	{"check-go", regexp.MustCompile(`^go=(\S+)$`)},
	{"refusal", regexp.MustCompile(`^gopls-closure: refusing (.*)$`)},
	{"renewal-refusal", regexp.MustCompile(`^module-channel determination requires renewed review: (.*)$`)},
	{"proposal-retained", regexp.MustCompile(`^gopls-closure: proposal retained at (.+)$`)},
	{"diagnostic", regexp.MustCompile(`^gopls-closure: (.*)$`)},
	{"go-transcript", regexp.MustCompile(`^gopls-closure-update: (.*)$`)},
	{"proposal-hint", regexp.MustCompile(`^  review those exact bytes, then rerun the renewal against them:$`)},
	{"proposal-rerun", regexp.MustCompile(`^    (?:bash|avm-pin) .*$`)},
	{"proposal-rerun-option", regexp.MustCompile(`^      --proposal .*$`)},
	{"proposal-intro", regexp.MustCompile(`^Publishing does not approve anything; review the diff before committing:$`)},
	{"proposal-diff", regexp.MustCompile(`^  git diff -- (\S+) ?(\S*)$`)},
	{"pause-observed", regexp.MustCompile(`^pause observed: \S+$`)},
	{"fixture-seam", regexp.MustCompile(`^avm-pin-fixture: (.*)$`)},
	{"gates-intro", regexp.MustCompile(`^Next gates for this change:$`)},
	{"gates-command", regexp.MustCompile(`^  (\S.*)$`)},
	{"gates-continuation", regexp.MustCompile(`^    (\S.*)$`)},
}

type mappingEntry struct {
	pattern *regexp.Regexp
	token   string // empty means drop
	drop    bool
}

var mapping = []mappingEntry{
	{regexp.MustCompile(`^usage: gopls-upgrade --root DIR VERSION .*$`), "", true},
	{regexp.MustCompile(`^       gopls-upgrade --root DIR --check$`), "", true},
	{regexp.MustCompile(`^  avm-pin gopls-upgrade --root "\$PWD" --check$`), "", true},
	{regexp.MustCompile(`^  go test -count=1 \./internal/publication/\.\.\. \./internal/goplsstage/\.\.\. \./internal/goplswriter/\.\.\.$`), "", true},
	{regexp.MustCompile(`^  bash script/test/contracts\.sh$`), "", true},
	{regexp.MustCompile(`^gopls-closure: refusing the reviewed proposal changed since it was retained: (\S+)$`), "proposal-drift", false},
	{regexp.MustCompile(`^gopls-closure: (\S+: bytes differ from the committed digest)$`), "bytes-drifted", false},
	{regexp.MustCompile(`^gopls-closure-update: expected exactly one ARG GOPLS_VERSION line$`), "dockerfile-slot", false},
	{regexp.MustCompile(`^restore incomplete \((\S+): .*\)$`), "rollback-failed", false},
	{regexp.MustCompile(`^recovery material retained at <TMP>/<PUBWORK>$`), "", true},
	{regexp.MustCompile(`^owner scratch retained at <TMP>/<WORK>$`), "", true},
	{regexp.MustCompile(`^STOP: recover <TMP>/<PUBWORK> together with <TMP>/<WORK> before further edits/builds/commits$`), "stop-recover", false},
	{regexp.MustCompile(`^avm-pin-fixture: paused at .*$`), "pause-observed", false},
	{regexp.MustCompile(`^interrupted before publication; sources unchanged$`), "interrupted-before-publication", false},
	{regexp.MustCompile(`^publication interrupted; sources restored$`), "interrupted-restored", false},
	{regexp.MustCompile(`^publication result undecided when the signal arrived$`), "undecided", false},
	{regexp.MustCompile(`^    avm-pin gopls-upgrade --root "\$PWD" VERSION --review-determination YYYY-MM-DD --reviewer NAME --proposal <TMP>/<PROPOSAL>$`), "", true},
	{regexp.MustCompile(`^publication failed \((\S+): the fixture refused the write\); restoring$`), "publish-failed", false},
}

var mappingUses = map[int]int{}

type Token struct {
	Kind    string
	Groups  []string
	Line    string
	Unknown bool
}

func classifyLine(line string, side string) *Token {
	for index, entry := range mapping {
		match := entry.pattern.FindStringSubmatch(line)
		if match == nil {
			continue
		}
		mappingUses[index]++
		if entry.drop {
			return nil
		}
		return &Token{Kind: entry.token, Groups: match[1:]}
	}
	for _, entry := range classifier {
		match := entry.pattern.FindStringSubmatch(line)
		if match != nil {
			return &Token{Kind: entry.kind, Groups: match[1:]}
		}
	}
	return &Token{Line: line, Unknown: true}
}

func classify(text, side string) []*Token {
	tokens := []*Token{}
	for _, line := range strings.Split(text, "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		if token := classifyLine(line, side); token != nil {
			tokens = append(tokens, token)
		}
	}
	return tokens
}

func tokenString(token *Token) string {
	if token.Unknown {
		return fmt.Sprintf("unknown '%s'", token.Line)
	}
	return fmt.Sprintf("%s[%s]", token.Kind, strings.Join(token.Groups, " "))
}

func describeTokens(tokens []*Token, limit int) string {
	if limit == 0 {
		limit = 10
	}
	parts := []string{}
	for index, token := range tokens {
		if index >= limit {
			break
		}
		parts = append(parts, tokenString(token))
	}
	if len(tokens) > limit {
		parts = append(parts, fmt.Sprintf("... %d more", len(tokens)-limit))
	}
	return strings.Join(parts, " | ")
}

type frozenToken struct {
	Kind   string
	Groups []string
}

func tokenEqual(one, other *Token) bool {
	return one.Kind == other.Kind && reflect.DeepEqual(one.Groups, other.Groups)
}

func tokenDifference(left []frozenToken, right []*Token) string {
	limit := len(left)
	if len(right) < limit {
		limit = len(right)
	}
	for index := 0; index < limit; index++ {
		rightToken := &Token{Kind: right[index].Kind, Groups: right[index].Groups}
		if right[index].Unknown {
			rightToken.Unknown = true
			rightToken.Line = right[index].Line
		}
		leftToken := &Token{Kind: left[index].Kind, Groups: left[index].Groups}
		if !tokenEqual(leftToken, rightToken) {
			return fmt.Sprintf("first difference at token %d: frozen %s Go %s",
				index, describeTokens([]*Token{leftToken}, 10), describeTokens([]*Token{rightToken}, 10))
		}
	}
	if len(left) != len(right) {
		longerSide := "frozen"
		if len(right) > len(left) {
			longerSide = "Go"
		}
		var tail string
		if longerSide == "frozen" {
			converted := []*Token{}
			for _, token := range left[limit:] {
				converted = append(converted, &Token{Kind: token.Kind, Groups: token.Groups})
			}
			tail = describeTokens(converted, 10)
		} else {
			tail = describeTokens(right[limit:], 10)
		}
		return fmt.Sprintf("the %s stream has %d tokens past the other's: %s",
			longerSide, maxInt(len(left), len(right)), tail)
	}
	return ""
}

func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}

func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}

func tokensOfKind(tokens []*Token, kind string) []*Token {
	found := []*Token{}
	for _, token := range tokens {
		if !token.Unknown && token.Kind == kind {
			found = append(found, token)
		}
	}
	return found
}

func frozenTokens(tokens []*Token) []frozenToken {
	found := []frozenToken{}
	for _, token := range tokens {
		if !token.Unknown {
			found = append(found, frozenToken{Kind: token.Kind, Groups: token.Groups})
		}
	}
	return found
}

// --- observations -----------------------------------------------------------

type Run struct {
	root           string
	tmpdir         string
	status         int
	stdout         string
	stderr         string
	treeBefore     map[string]goplsfixture.Entry
	treeAfter      map[string]goplsfixture.Entry
	tmpBefore      map[string]goplsfixture.Entry
	tmpAfter       map[string]goplsfixture.Entry
	requests       []string
	extra          map[string]any
	proxyURL       string
	supervisorRoot string
	isStub         bool
	tokenCache     []*Token
	tokenReady     bool
}

func (r *Run) Tokes() []*Token {
	if r.tokenReady {
		return r.tokenCache
	}
	if r.isStub {
		r.tokenCache = []*Token{}
		r.tokenReady = true
		return r.tokenCache
	}
	tokens := append(classify(r.NormalizedStdout(), "go"), classify(r.NormalizedStderr(), "go")...)
	r.tokenCache = tokens
	r.tokenReady = true
	return tokens
}

func (r *Run) NormalizedStdout() string {
	if r.isStub {
		return ""
	}
	return normalize(r.stdout, r.root, r.tmpdir, r.proxyURL)
}

func (r *Run) NormalizedStderr() string {
	if r.isStub {
		return ""
	}
	return normalize(r.stderr, r.root, r.tmpdir, r.proxyURL)
}

func (r *Run) Changed() map[string]goplsfixture.Entry {
	if r.isStub {
		return map[string]goplsfixture.Entry{}
	}
	found := map[string]goplsfixture.Entry{}
	for name, value := range r.treeAfter {
		if before, ok := r.treeBefore[name]; !ok || before != value {
			found[name] = value
		}
	}
	return found
}

func (r *Run) File(relative string) []byte {
	if r.isStub {
		return nil
	}
	path := filepath.Join(r.root, relative)
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() {
		return nil
	}
	body, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	return body
}

func (r *Run) Mode(relative string) int {
	if r.isStub {
		return -1
	}
	info, err := os.Stat(filepath.Join(r.root, relative))
	if err != nil {
		return -1
	}
	return int(info.Mode().Perm())
}

func (r *Run) Kept(name string) bool {
	if r.isStub {
		return false
	}
	for entry := range r.treeAfter {
		if entry == name || strings.HasPrefix(entry, name+"/") {
			return true
		}
	}
	return false
}

func stubRun(goRun *Run) *Run {
	treeBefore := map[string]goplsfixture.Entry{}
	for key, value := range goRun.treeBefore {
		treeBefore[key] = value
	}
	treeAfter := map[string]goplsfixture.Entry{}
	for key, value := range treeBefore {
		treeAfter[key] = value
	}
	return &Run{
		root: goRun.root, tmpdir: goRun.tmpdir, status: goRun.status,
		treeBefore: treeBefore, treeAfter: treeAfter,
		tmpBefore: map[string]goplsfixture.Entry{}, tmpAfter: map[string]goplsfixture.Entry{},
		requests: []string{}, extra: map[string]any{}, isStub: true,
	}
}

func moduleRequests(paths []string) []string {
	set := map[string]bool{}
	for _, path := range paths {
		if !strings.Contains(path, "/@v/") || strings.HasSuffix(path, "/@v/list") ||
			strings.HasSuffix(path, "/@latest") {
			continue
		}
		set[path] = true
	}
	keys := make([]string, 0, len(set))
	for key := range set {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}

func frozenChanged(run *Run) map[string][]string {
	found := map[string][]string{}
	for name, entry := range run.Changed() {
		found[name] = []string{entry.Kind, fmt.Sprintf("%04o", entry.Mode), entry.Digest}
	}
	return found
}

func frozenDifference(observed, frozen map[string][]string) string {
	names := map[string]bool{}
	for name := range observed {
		names[name] = true
	}
	for name := range frozen {
		names[name] = true
	}
	keys := make([]string, 0, len(names))
	for name := range names {
		keys = append(keys, name)
	}
	sort.Strings(keys)
	problems := []string{}
	for _, name := range keys {
		value, inObserved := observed[name]
		frozenValue, inFrozen := frozen[name]
		switch {
		case !inFrozen:
			problems = append(problems, name+" only in the run")
		case !inObserved:
			problems = append(problems, name+" only in frozen-writer.json")
		case !reflect.DeepEqual(value, frozenValue):
			problems = append(problems, fmt.Sprintf("%s: run %v frozen %v", name, value, frozenValue))
		}
		if len(problems) >= 6 {
			problems = append(problems, "...")
			break
		}
	}
	return strings.Join(problems, "; ")
}

type frozenWriterEntry struct {
	Status        int
	Tokens        []frozenToken
	Changed       map[string][]string
	ModuleObjects *[]string
}

var frozenDocument map[string]*frozenWriterEntry

func loadFrozen(path string, suite *writerSuite) map[string]*frozenWriterEntry {
	document := map[string]*frozenWriterEntry{}
	body, err := os.ReadFile(path)
	if err != nil {
		suite.Check("frozen-writer.json is an object of row observations", false, path)
		return document
	}
	decoded, decodeErr := decodeJSONMap(body)
	if decodeErr != nil || len(decoded) == 0 {
		suite.Check("frozen-writer.json is an object of row observations", false, path)
		return document
	}
	suite.Check("frozen-writer.json is an object of row observations", true, "")
	names := make([]string, 0, len(decoded))
	for name := range decoded {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		entry, shape := decodeWriterEntry(decoded[name])
		suite.Check(fmt.Sprintf("frozen-writer.json entry '%s' has the frozen shape", name),
			shape, "")
		if shape {
			document[name] = entry
		}
	}
	return document
}

func decodeJSONMap(body []byte) (map[string]any, error) {
	var decoded any
	decoder := json.NewDecoder(strings.NewReader(string(body)))
	decoder.UseNumber()
	if err := decoder.Decode(&decoded); err != nil {
		return nil, err
	}
	object, ok := decoded.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("not an object")
	}
	return object, nil
}

func decodeWriterEntry(raw any) (*frozenWriterEntry, bool) {
	object, ok := raw.(map[string]any)
	if !ok {
		return nil, false
	}
	statusValue, hasStatus := object["status"]
	tokensValue, hasTokens := object["tokens"]
	changedValue, hasChanged := object["changed"]
	modulesValue, hasModules := object["module_objects"]
	if !hasStatus || !hasTokens || !hasChanged || !hasModules {
		return nil, false
	}
	statusNumber, ok := statusValue.(json.Number)
	if !ok {
		return nil, false
	}
	status, err := strconv.Atoi(statusNumber.String())
	if err != nil {
		return nil, false
	}
	tokenList, ok := tokensValue.([]any)
	if !ok {
		return nil, false
	}
	tokens := []frozenToken{}
	for _, item := range tokenList {
		pair, ok := item.([]any)
		if !ok || len(pair) != 2 {
			return nil, false
		}
		kind, ok := pair[0].(string)
		if !ok {
			return nil, false
		}
		groupList, ok := pair[1].([]any)
		if !ok {
			return nil, false
		}
		groups := []string{}
		for _, group := range groupList {
			text, ok := group.(string)
			if !ok {
				return nil, false
			}
			groups = append(groups, text)
		}
		tokens = append(tokens, frozenToken{kind, groups})
	}
	changedObject, ok := changedValue.(map[string]any)
	if !ok {
		return nil, false
	}
	changed := map[string][]string{}
	for name, value := range changedObject {
		list, ok := value.([]any)
		if !ok {
			return nil, false
		}
		parts := []string{}
		for _, part := range list {
			text, ok := part.(string)
			if !ok {
				return nil, false
			}
			parts = append(parts, text)
		}
		changed[name] = parts
	}
	var moduleObjects *[]string
	if modulesValue != nil {
		list, ok := modulesValue.([]any)
		if !ok {
			return nil, false
		}
		values := []string{}
		for _, part := range list {
			text, ok := part.(string)
			if !ok {
				return nil, false
			}
			values = append(values, text)
		}
		moduleObjects = &values
	}
	return &frozenWriterEntry{Status: status, Tokens: tokens, Changed: changed,
		ModuleObjects: moduleObjects}, true
}

// --- rows and comparison ----------------------------------------------------

type expectFn func(name string, condition bool, detail string)
type checkFunc func(*RowRun, expectFn)

type Row struct {
	name             string
	family           string
	goStatuses       []int
	arguments        []string
	argumentsFn      func(*Context, *rowCase) []string
	goEnv            map[string]string
	goSeams          string
	hold             *holdSpec
	signalAt         string
	mutate           func(root string) func()
	compared         bool
	retains          []string
	comparesRequests bool
	checks           []checkFunc
	cases            []*rowCase
	caseChecks       map[string][]checkFunc
	copyFrom         string
	umask            *int
	tmpdirQuote      bool
	signalled        []string
	publishes        bool
	comparedFiles    int
}

type holdSpec struct{ path, version, kind string }

type rowCase struct {
	label           string
	seams           string
	hasSeams        bool
	goStatus        *int
	goArguments     []string
	hasGoArguments  bool
	goEnv           map[string]string
	prepare         func(*Context, *Row, *Run)
	checks          []checkFunc
	goTmpdirInTree  string
	goTmpdirLiteral string
}

type RowRun struct {
	row           *Row
	label         string
	goRun         *Run
	reminder      map[string]any
	comparedFiles int
	ctx           *Context
}

func (r *RowRun) Describe() string {
	if r.label != "" {
		return "R" + r.row.name + "/" + r.label
	}
	return "R" + r.row.name
}

func compare(run *RowRun) []string {
	failures := []string{}
	row, goRun := run.row, run.goRun
	label := run.Describe()
	expect := func(name string, condition bool, detail string) {
		if !condition {
			if detail != "" {
				failures = append(failures, label+" "+name+" ("+detail+")")
			} else {
				failures = append(failures, label+" "+name)
			}
		}
	}
	declared := false
	for _, status := range row.goStatuses {
		if goRun.status == status {
			declared = true
		}
	}
	expect("the Go writer exited with the declared status", declared,
		fmt.Sprintf("%d, declared %v", goRun.status, row.goStatuses))
	frozen := frozenDocument[label]
	if frozen == nil {
		failures = append(failures, "frozen-writer.json has no entry for "+label)
	} else {
		expect("the Go writer exited with the frozen status", goRun.status == frozen.Status,
			fmt.Sprintf("%d, frozen %d", goRun.status, frozen.Status))
		expect("the Go writer printed the frozen tokens",
			reflect.DeepEqual(frozenTokens(goRun.Tokes()), frozen.Tokens),
			tokenDifference(frozen.Tokens, goRun.Tokes()))
		expect("the Go checkout changed exactly the frozen paths",
			reflect.DeepEqual(frozenChanged(goRun), frozen.Changed),
			frozenDifference(frozenChanged(goRun), frozen.Changed))
		if frozen.ModuleObjects != nil {
			observed := moduleRequests(goRun.requests)
			expect("the Go stager asked for the frozen module objects",
				reflect.DeepEqual(observed, *frozen.ModuleObjects),
				fmt.Sprintf("%v, frozen %v", observed, *frozen.ModuleObjects))
		}
	}
	unknown := []string{}
	for _, token := range goRun.Tokes() {
		if token.Unknown {
			unknown = append(unknown, token.Line)
			if len(unknown) >= 3 {
				break
			}
		}
	}
	expect("the Go stream is classified", len(unknown) == 0, fmt.Sprintf("unknown: %v", unknown))
	if row.compared && frozen != nil {
		run.comparedFiles += len(frozen.Changed)
	}
	retainsGo := false
	for _, name := range row.retains {
		if strings.ToLower(name) == "go" {
			retainsGo = true
		}
	}
	if retainsGo {
		expect("the Go writer retained its recovery material", len(goRun.tmpAfter) > 0,
			"nothing under its TMPDIR")
	} else {
		expect("the Go writer removed its scratch material", len(goRun.tmpAfter) == 0,
			fmt.Sprintf("%v", firstKeys(goRun.tmpAfter, 4)))
	}
	if row.comparesRequests {
		objects := moduleRequests(goRun.requests)
		expect("the Go stager asked the proxy for module objects", len(objects) >= minRequests,
			fmt.Sprintf("%d objects", len(objects)))
	}
	specific := append([]checkFunc{}, row.checks...)
	if row.caseChecks != nil {
		if checks := row.caseChecks[run.label]; checks != nil {
			specific = append(specific, checks...)
		}
		if checks := row.caseChecks["*"]; checks != nil {
			specific = append(specific, checks...)
		}
	}
	for _, check := range specific {
		check(run, expect)
	}
	return failures
}

func firstKeys[V any](values map[string]V, limit int) []string {
	keys := make([]string, 0, len(values))
	for key := range values {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	if len(keys) > limit {
		keys = keys[:limit]
	}
	return keys
}
