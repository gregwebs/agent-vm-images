package goplsmaintenance

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"sort"
	"strings"
	"syscall"
	"time"

	"github.com/gregwebs/agent-vm-images/script/test/pinsuite/goplsfixture"
)

func sortedNames(directory string) []string {
	entries, err := os.ReadDir(directory)
	if err != nil {
		return nil
	}
	names := make([]string, 0, len(entries))
	for _, entry := range entries {
		names = append(names, entry.Name())
	}
	sort.Strings(names)
	return names
}

func dirExists(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.IsDir()
}

func fileExists(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.Mode().IsRegular()
}

func readText(path string) string {
	body, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	return string(body)
}

func mtimeNanos(path string) int64 {
	info, err := os.Stat(path)
	if err != nil {
		return -1
	}
	return info.ModTime().UnixNano()
}

func mapsEqualSnapshot(a, b map[string]snapEntry) bool {
	if len(a) != len(b) {
		return false
	}
	for key, value := range a {
		if b[key] != value {
			return false
		}
	}
	return true
}

func mapsEqualDigests(a, b map[string]string) bool {
	if len(a) != len(b) {
		return false
	}
	for key, value := range a {
		if b[key] != value {
			return false
		}
	}
	return true
}

func pathsOf(dir string) []string {
	found := []string{}
	if !dirExists(dir) {
		return found
	}
	_ = filepath.WalkDir(dir, func(path string, entry os.DirEntry, err error) error {
		if err == nil {
			found = append(found, path)
		}
		return nil
	})
	sort.Strings(found)
	return found
}

func runInside() int {
	fmt.Println(goplsfixture.FrozenLine)
	root := os.Getenv(insideRootVariable)
	binary := os.Getenv(insideBinaryVariable)
	goRoot := os.Getenv(insideGoRootVariable)
	if root == "" || !dirExists(filepath.Join(root, "pin")) {
		fmt.Fprintln(os.Stderr, "gopls-closure-maintenance: --inside needs the supervisor scratch root")
		return 2
	}
	pinDir := filepath.Join(root, "pin")
	if binary == "" || !fileExists(binary) {
		fmt.Fprintln(os.Stderr, "gopls-closure-maintenance: --inside needs the fixture writer the supervisor built")
		return 2
	}
	repoRoot, err := goplsfixture.RepositoryRoot()
	if err != nil {
		fmt.Fprintf(os.Stderr, "gopls-closure-maintenance: %v\n", err)
		return 1
	}
	var alternate alternateFile
	alternateBody, err := os.ReadFile(filepath.Join(root, secondGoFile))
	if err != nil {
		fmt.Fprintf(os.Stderr, "gopls-closure-maintenance: %v\n", err)
		return 1
	}
	_ = json.Unmarshal(alternateBody, &alternate)
	var alternateRoot *string
	if alternate.Root != "" {
		value := alternate.Root
		alternateRoot = &value
	}
	toolsBody, err := os.ReadFile(filepath.Join(root, goplsfixture.WriterToolsFile))
	if err != nil {
		fmt.Fprintf(os.Stderr, "gopls-closure-maintenance: %v\n", err)
		return 1
	}
	var writerTools []string
	_ = json.Unmarshal(toolsBody, &writerTools)
	unlistedBody, err := os.ReadFile(filepath.Join(root, goplsfixture.UnlistedFile))
	if err != nil {
		fmt.Fprintf(os.Stderr, "gopls-closure-maintenance: %v\n", err)
		return 1
	}
	var unlistedMap map[string]any
	_ = json.Unmarshal(unlistedBody, &unlistedMap)
	var unlisted *string
	if value, ok := unlistedMap["path"].(string); ok {
		unlisted = &value
	}
	inventory := goplsfixture.FullInventory(goRoot, pinDir, writerTools, alternateRoot)
	proofs := []goplsfixture.Proof{}
	prove := func() string {
		proof := goplsfixture.ConfinementProof(writerTools, unlisted)
		proofs = append(proofs, proof)
		if !proof.Proven {
			return proof.Detail
		}
		return ""
	}
	readable := []string{repoRoot, goRoot}
	if alternateRoot != nil {
		readable = append(readable, *alternateRoot)
	}
	if unlisted != nil {
		readable = append(readable, *unlisted)
	}
	self, err := os.Executable()
	if err != nil {
		fmt.Fprintf(os.Stderr, "gopls-closure-maintenance: %v\n", err)
		return 1
	}
	if resolved, err := filepath.EvalSymlinks(self); err == nil {
		self = resolved
	}
	executables := append(append([]string{}, inventory...), self)
	boundary := goplsfixture.Boundary{
		Scratch: root, Executables: executables,
		Writable: []string{root, os.TempDir(), "/tmp", "/private/tmp"},
		Readable: readable, Root: root,
		Witness: func(path string) bool {
			return goplsfixture.SecondPassWitnessed(path, runtime.GOOS, goplsfixture.NetnsPath)
		},
	}
	if err := boundary.Enter(prove); err != nil {
		if refusal, ok := err.(*goplsfixture.Refusal); ok {
			fmt.Fprintf(os.Stderr, "ISOLATION-UNAVAILABLE: %s\n", refusal.Reason)
			return 3
		}
		fmt.Fprintf(os.Stderr, "gopls-closure-maintenance: %v\n", err)
		return 1
	}
	if len(proofs) == 0 {
		proofs = append(proofs, goplsfixture.Proof{})
	}
	proof := proofs[len(proofs)-1]
	s := newMaintSuite()
	s.testBoundaryProof(root, pinDir, inventory, proof, alternateRoot)

	proposalsBefore := retainedProposals()
	fixtureRoot, err := goplsfixture.Build(filepath.Join(root, "fixture"), goRoot, filepath.Join(pinDir, pinName))
	if err != nil {
		fmt.Fprintf(os.Stderr, "gopls-closure-maintenance: %v\n", err)
		return 1
	}
	runBlocks(s, fixtureRoot, root, pinDir, alternate)
	fixtureRoot.Proxy.Close()
	for path := range retainedProposals() {
		if !proposalsBefore[path] {
			goplsfixture.RemoveTree(path)
		}
	}
	goplsfixture.RemoveTree(root)

	fmt.Println()
	for _, family := range maintFamilies {
		if family.floor <= 0 {
			s.failures = append(s.failures, fmt.Sprintf("family '%s': floor %d, and only a conditional NOT RUN may have no floor", family.name, family.floor))
		}
	}
	for name := range s.notRunFamilies {
		if name != "second compiler" {
			s.failures = append(s.failures, fmt.Sprintf("family '%s' printed NOT RUN but is not conditional", name))
		}
		if s.counts[name] != 0 {
			s.failures = append(s.failures, fmt.Sprintf("family '%s' printed NOT RUN but ran %d checks", name, s.counts[name]))
		}
	}
	expectedTotal := 0
	for _, family := range maintFamilies {
		if s.notRunFamilies[family.name] {
			fmt.Printf("family '%s': NOT RUN, %d checks, no floor (the table's is %d)\n",
				family.name, s.counts[family.name], family.floor)
			continue
		}
		expectedTotal += family.floor
		line := fmt.Sprintf("family '%s': %d checks, floor %d", family.name, s.counts[family.name], family.floor)
		fmt.Println(line)
		if s.counts[family.name] < family.floor || s.counts[family.name] == 0 {
			s.failures = append(s.failures, line)
		}
	}
	if s.passed < expectedTotal {
		s.failures = append(s.failures, fmt.Sprintf("%d checks, floor %d", s.passed, expectedTotal))
	}
	if len(s.failures) > 0 {
		fmt.Printf("FAILED %d case(s): %s\n", len(s.failures), strings.Join(s.failures, ", "))
		return 1
	}
	atFloors := 0
	for _, family := range maintFamilies {
		if s.counts[family.name] == family.floor && !s.notRunFamilies[family.name] {
			atFloors++
		}
	}
	fmt.Printf("gopls-closure maintenance suite passed (%d checks; %d families, %d at their floors)\n",
		s.passed, len(maintFamilies), atFloors)
	return 0
}

func runBlocks(s *maintSuite, fixtureRoot *goplsfixture.Fixture, root, pinDir string, alternate alternateFile) {
	review := []string{"--review-determination", goplsfixture.ReviewedOn, "--reviewer", goplsfixture.Reviewer}
	data := goplsfixture.Data
	dockerfileRel := goplsfixture.Dockerfile
	seams := func(value string) map[string]string {
		return map[string]string{seamsVariable: value}
	}

	// --- first adoption ---------------------------------------------------
	s.block("first adoption")
	work := makeTree(filepath.Join(root, "repo-first"))
	dataDir := filepath.Join(work, data)
	result := runWriter(fixtureRoot, work, pinDir,
		append([]string{"v0.0.1"}, review...), nil, 0)
	s.check("first adoption published (status 0)", result.Status == 0, lastN(result.Stdout, 1200)+lastN(result.Stderr, 800))
	names := sortedNames(dataDir)
	expectedNames := []string{"THIRD_PARTY_LICENSES", "go.mod", "go.sum", "gopls.go.mod", "pin.json"}
	s.check("exactly the five closure files plus the Dockerfile exist",
		dirExists(dataDir) && reflect.DeepEqual(names, expectedNames), fmt.Sprintf("(%v)", names))
	document := map[string]any{"authentication": map[string]any{}}
	if fileExists(filepath.Join(dataDir, "pin.json")) {
		document = goplsfixture.ReadPinDocument(dataDir)
	}
	auth := goplsfixture.AsObject(document["authentication"])
	s.check("the committed record names the reviewer and the review date",
		auth["reviewer"] == goplsfixture.Reviewer && auth["reviewed_on"] == goplsfixture.ReviewedOn, "")
	s.check("the Dockerfile assertion is unchanged when the version matches",
		strings.Contains(readText(filepath.Join(work, dockerfileRel)), "ARG GOPLS_VERSION=v0.0.1"), "")
	s.check("the writer staged the release itself through the fixture proxy",
		strings.Contains(result.Stdout, "gopls: (none) -> v0.0.1"), lastN(result.Stdout, 600))

	// --- --check touches nothing -----------------------------------------
	s.block("--check touches nothing (G6)")
	destinations := []string{
		filepath.Join(dataDir, "go.mod"), filepath.Join(dataDir, "go.sum"),
		filepath.Join(dataDir, "gopls.go.mod"), filepath.Join(dataDir, "THIRD_PARTY_LICENSES"),
		filepath.Join(dataDir, "pin.json"), filepath.Join(work, dockerfileRel),
	}
	mtimes := map[string]int64{}
	for _, path := range destinations {
		mtimes[path] = mtimeNanos(path)
	}
	fixtureRoot.Proxy.ClearRequests()
	result = writerCheck(fixtureRoot, work, pinDir, nil)
	s.check("--check passes on the published tree", result.Status == 0, lastN(result.Stderr, 400))
	s.check("--check prints the committed selection",
		strings.Contains(result.Stdout, "gopls=v0.0.1") &&
			strings.Contains(result.Stdout, "go="+goplsfixture.PinnedGo), lastN(result.Stdout, 300))
	changed := []string{}
	for _, path := range destinations {
		if mtimeNanos(path) != mtimes[path] {
			changed = append(changed, path)
		}
	}
	s.check("all six committed destinations keep their mtime across --check", len(changed) == 0,
		fmt.Sprintf("(%v)", changed))
	s.check("--check asked the loopback proxy for nothing", len(fixtureRoot.Proxy.RequestedPaths()) == 0,
		fmt.Sprintf("(%v)", fixtureRoot.Proxy.RequestedPaths()))

	// --- mutated pin control ---------------------------------------------
	s.block("--check against a mutated pin (G6 control)")
	mutated := makeTree(filepath.Join(root, "repo-mutated-pin"))
	copyTree(dataDir, filepath.Join(mutated, data))
	record := goplsfixture.ReadPinDocument(filepath.Join(mutated, data))
	record["gopls"] = "v0.0.4"
	goplsfixture.WritePinDocument(filepath.Join(mutated, data), record)
	before := snapshot(filepath.Join(mutated, data))
	result = writerCheck(fixtureRoot, mutated, pinDir, nil)
	output := result.Stdout + result.Stderr
	s.check("a mutated pin makes --check exit 1", result.Status == 1, lastN(output, 400))
	s.check("the mutated-pin refusal names the pin it read",
		strings.Contains(output, "golang.org/x/tools/gopls@v0.0.1 != golang.org/x/tools/gopls@v0.0.4"),
		lastN(output, 400))
	s.check("the mutated-pin refusal changed no committed byte",
		mapsEqualSnapshot(snapshot(filepath.Join(mutated, data)), before), "")
	goplsfixture.RemoveTree(mutated)

	// --- idempotent repeat -----------------------------------------------
	s.block("idempotent repeat")
	before = snapshot(dataDir)
	dockerfileBefore := mtimeNanos(filepath.Join(work, dockerfileRel))
	result = runWriter(fixtureRoot, work, pinDir, []string{"v0.0.1"}, nil, 0)
	s.check("a rerun reports unchanged", strings.Contains(result.Stdout, "unchanged"), lastN(result.Stdout, 300))
	s.check("a rerun exits 0", result.Status == 0, lastN(result.Stderr, 300))
	s.check("a rerun changes no committed byte or mtime",
		mapsEqualSnapshot(snapshot(dataDir), before), "")
	s.check("a rerun does not touch the Dockerfile",
		mtimeNanos(filepath.Join(work, dockerfileRel)) == dockerfileBefore, "")

	// --- refusals ---------------------------------------------------------
	s.block("usage, CI and review refusals")
	result = runWriter(fixtureRoot, work, pinDir, []string{"v0.0.1"},
		map[string]string{"GITHUB_ACTIONS": "true"}, 0)
	s.check("publishing under GITHUB_ACTIONS is refused with status 2", result.Status == 2,
		lastN(result.Stderr, 200))
	for _, bad := range []string{"latest", "v0.23", "master", "v0.0.1-pre.1"} {
		result = runWriter(fixtureRoot, work, pinDir, []string{bad}, nil, 0)
		s.check(fmt.Sprintf("a non-exact version %q is refused with status 2", bad),
			result.Status == 2, lastN(result.Stdout, 200))
	}
	result = runWriter(fixtureRoot, work, pinDir, []string{}, nil, 0)
	s.check("a missing version is usage (status 2)", result.Status == 2, "")
	result = runWriter(fixtureRoot, work, pinDir,
		[]string{"v0.0.1", "--review-determination", "2026-01-02"}, nil, 0)
	s.check("review flags given alone are usage (status 2)", result.Status == 2, lastN(result.Stderr, 200))
	result = runWriter(fixtureRoot, work, pinDir,
		[]string{"v0.0.1", "--review-determination", "02/01/2026", "--reviewer", "x"}, nil, 0)
	s.check("a malformed review date is refused with status 2", result.Status == 2, "")

	// --- partial pinned state --------------------------------------------
	s.block("partial state")
	broken := makeTree(filepath.Join(root, "repo-partial"))
	copyTree(dataDir, filepath.Join(broken, data))
	_ = os.Remove(filepath.Join(broken, data, "pin.json"))
	result = runWriter(fixtureRoot, broken, pinDir,
		append([]string{"v0.0.1"}, review...), nil, 0)
	s.check("partial pinned state is refused", result.Status == 1, lastN(result.Stderr, 300))
	s.check("the refusal names partial/unrecognized data",
		strings.Contains(result.Stderr, "partial or unrecognized"), lastN(result.Stderr, 300))

	// --- scope change without review -------------------------------------
	s.block("scope change without review")
	renew := makeTree(filepath.Join(root, "repo-renew"))
	copyTree(dataDir, filepath.Join(renew, data))
	before = snapshot(filepath.Join(renew, data))
	result = runWriter(fixtureRoot, renew, pinDir, []string{"v0.0.3"}, nil, 0)
	output = result.Stdout + result.Stderr
	s.check("a new module graph without review is refused (status 1)", result.Status == 1,
		lastN(result.Stdout, 600)+lastN(result.Stderr, 400))
	s.check("the refusal names the renewed-review requirement",
		strings.Contains(output, "module-channel determination requires renewed review"), lastN(output, 400))
	s.check("the proposal prints the module table diff",
		strings.Contains(output, "module example.test/dep: v1.0.0 -> v1.2.0") ||
			strings.Contains(output, "module example.test/dep"), lastN(output, 800))
	s.check("the proposal prints the scope digests and the diff command",
		strings.Contains(output, "scope digests:") &&
			strings.Contains(output, "git diff -- examples/layers/go-dev"), "")
	s.check("the refusal names the previous reviewer and date",
		strings.Contains(output, goplsfixture.Reviewer) &&
			strings.Contains(output, goplsfixture.ReviewedOn), "")
	s.check("the refused run changed no committed byte",
		mapsEqualSnapshot(snapshot(filepath.Join(renew, data)), before), "")

	s.block("scope change with review")
	result = runWriter(fixtureRoot, renew, pinDir,
		[]string{"v0.0.3", "--review-determination", "2026-02-03", "--reviewer", "second-reviewer"}, nil, 0)
	s.check("an explicit reviewed renewal publishes (status 0)", result.Status == 0,
		lastN(result.Stdout, 800)+lastN(result.Stderr, 400))
	document = goplsfixture.ReadPinDocument(filepath.Join(renew, data))
	auth = goplsfixture.AsObject(document["authentication"])
	s.check("the renewal records the new reviewer and date",
		auth["reviewer"] == "second-reviewer" && auth["reviewed_on"] == "2026-02-03", "")
	s.check("the Dockerfile follows the new release",
		strings.Contains(readText(filepath.Join(renew, dockerfileRel)), "ARG GOPLS_VERSION=v0.0.3"), "")
	s.check("the proposal named the notice/evidence delta",
		strings.Contains(result.Stdout, "notice files:"), lastN(result.Stdout, 600))

	// --- staging failure --------------------------------------------------
	s.block("staging failure")
	failed := makeTree(filepath.Join(root, "repo-404"))
	copyTree(dataDir, filepath.Join(failed, data))
	before = snapshot(filepath.Join(failed, data))
	beforeRecovery := recoveryMaterial()
	dockerfileBytes, _ := os.ReadFile(filepath.Join(failed, dockerfileRel))
	fixtureRoot.Proxy.Withhold(goplsfixture.Leaf, "v1.0.0", "zip")
	result = runWriter(fixtureRoot, failed, pinDir, []string{"v0.0.3"}, nil, 0)
	fixtureRoot.Proxy.ClearFault(goplsfixture.Leaf, "v1.0.0", "zip")
	s.check("a 404 while staging fails with status 1", result.Status == 1,
		lastN(result.Stdout, 400)+lastN(result.Stderr, 400))
	s.check("a staging failure changes no destination",
		mapsEqualSnapshot(snapshot(filepath.Join(failed, data)), before), "")
	currentDockerfile, _ := os.ReadFile(filepath.Join(failed, dockerfileRel))
	s.check("a staging failure leaves the Dockerfile unchanged",
		bytes.Equal(currentDockerfile, dockerfileBytes), "")
	leaked := []string{}
	for path := range recoveryMaterial() {
		if !beforeRecovery[path] {
			leaked = append(leaked, path)
		}
	}
	s.check("a staging failure removes the writer work directory", len(leaked) == 0, "")

	// --- adoption restriction --------------------------------------------
	s.block("adoption restriction")
	restricted := makeTree(filepath.Join(root, "repo-restricted"))
	copyTree(dataDir, filepath.Join(restricted, data))
	before = snapshot(filepath.Join(restricted, data))
	result = runWriter(fixtureRoot, restricted, pinDir,
		[]string{"v0.0.2", "--review-determination", "2026-02-04", "--reviewer", "second-reviewer"}, nil, 0)
	output = result.Stdout + result.Stderr
	s.check("a root -> dep -> leaf selection the root does not name is refused",
		result.Status == 1, lastN(output, 500))
	s.check("the refusal names the module and the remediation",
		strings.Contains(output, "example.test/leaf is not required by the root module") &&
			strings.Contains(output, "current-pin adoption restriction changed"), lastN(output, 600))
	s.check("the refused adoption changed no committed byte",
		mapsEqualSnapshot(snapshot(filepath.Join(restricted, data)), before), "")

	// --- licence layouts --------------------------------------------------
	s.block("licence layouts")
	for _, version := range []string{"v0.0.5", "v0.0.6"} {
		layout := makeTree(filepath.Join(root, "repo-layout-"+version))
		copyTree(dataDir, filepath.Join(layout, data))
		before = snapshot(filepath.Join(layout, data))
		result = runWriter(fixtureRoot, layout, pinDir,
			[]string{version, "--review-determination", "2026-02-05", "--reviewer", "second-reviewer"}, nil, 0)
		output = result.Stdout + result.Stderr
		s.check(version+": an unreviewed notice layout is refused",
			result.Status == 1 && strings.Contains(output, "unsupported license layout"), lastN(output, 500))
		s.check(version+": the refusal changed no committed byte",
			mapsEqualSnapshot(snapshot(filepath.Join(layout, data)), before), "")
	}

	// --- signature inventory drift ---------------------------------------
	s.block("signature inventory")
	inventoryTree := makeTree(filepath.Join(root, "repo-inventory"))
	copyTree(dataDir, filepath.Join(inventoryTree, data))
	before = snapshot(filepath.Join(inventoryTree, data))
	result = runWriter(fixtureRoot, inventoryTree, pinDir,
		[]string{"v0.0.7", "--review-determination", "2026-02-06", "--reviewer", "second-reviewer"}, nil, 0)
	output = result.Stdout + result.Stderr
	s.check("a selected path at another version needs an inventory review",
		result.Status == 1 &&
			strings.Contains(output, "signature inventory needs review for github.com/fsnotify/fsnotify@v1.8.0"),
		lastN(output, 600))
	s.check("the inventory refusal changed no committed byte",
		mapsEqualSnapshot(snapshot(filepath.Join(inventoryTree, data)), before), "")

	// --- compiler mismatch -----------------------------------------------
	s.block("compiler mismatch")
	mismatch := makeTree(filepath.Join(root, "repo-compiler"))
	copyTree(dataDir, filepath.Join(mismatch, data))
	goplsfixture.Must(os.WriteFile(filepath.Join(mismatch, dockerfileRel),
		[]byte("ARG GO_VERSION=1.28.0\nFROM fixture\nARG GOPLS_VERSION=v0.0.1\n"), 0o644))
	before = snapshot(filepath.Join(mismatch, data))
	result = runWriter(fixtureRoot, mismatch, pinDir, []string{"v0.0.1"}, nil, 0)
	output = result.Stdout + result.Stderr
	s.check("a layer pin the fixture cannot provide fails with status 1", result.Status == 1, lastN(output, 500))
	s.check("the failure names the maintenance compiler",
		strings.Contains(output, "maintenance compiler") || strings.Contains(output, "go1.28.0"), lastN(output, 400))
	s.check("the compiler failure changed no committed byte",
		mapsEqualSnapshot(snapshot(filepath.Join(mismatch, data)), before), "")

	// --- destination changed during staging ------------------------------
	s.block("destination changed during staging")
	racing := makeTree(filepath.Join(root, "repo-racing"))
	copyTree(dataDir, filepath.Join(racing, data))
	held := fixtureRoot.Proxy.Hold(goplsfixture.Root, "v0.0.3", "zip")
	process := startWriter(fixtureRoot, racing, pinDir,
		[]string{"v0.0.3", "--review-determination", "2026-02-08", "--reviewer", "fourth-reviewer"}, "racing", nil)
	heldArrived := held.Wait(120 * time.Second)
	s.check("the proxy held a module object the writer asked for", heldArrived, fmt.Sprintf("(%s)", held.Path))
	dockerfileBody, _ := os.ReadFile(filepath.Join(racing, dockerfileRel))
	goplsfixture.Must(os.WriteFile(filepath.Join(racing, dockerfileRel), append(dockerfileBody, []byte("# changed while staging\n")...), 0o644))
	held.Release()
	refusedResult, finishedOK := finished(process, 300*time.Second)
	output = refusedResult.Stdout + refusedResult.Stderr
	s.check("a destination changed during staging is refused",
		finishedOK && refusedResult.Status == 1 && strings.Contains(output, "changed during staging"), lastN(output, 400))

	// --- publication failures --------------------------------------------
	s.block("publication failure")
	publisherFailure := makeTree(filepath.Join(root, "repo-publish-fail"))
	result = runWriter(fixtureRoot, publisherFailure, pinDir,
		append([]string{"v0.0.1"}, review...), seams("fail-write=5"), 0)
	s.check("a failed publication exits 1", result.Status == 1,
		lastN(result.Stdout, 400)+lastN(result.Stderr, 400))
	publishedData := filepath.Join(publisherFailure, data)
	hasFiles := false
	for _, path := range pathsOf(publishedData) {
		if fileExists(path) {
			hasFiles = true
		}
	}
	s.check("a failed publication leaves no closure file behind", !dirExists(publishedData) || !hasFiles, "")
	s.check("a failed publication leaves no empty directory to poison a retry", !dirExists(publishedData), "")
	s.check("a failed publication records status 1, not 3",
		!strings.Contains(result.Stderr, "STOP: recover"), lastN(result.Stderr, 300))
	result = runWriter(fixtureRoot, publisherFailure, pinDir,
		append([]string{"v0.0.1"}, review...), nil, 0)
	s.check("a retry after a restored failure succeeds", result.Status == 0,
		lastN(result.Stdout, 500)+lastN(result.Stderr, 300))
	s.check("the retry published the record", fileExists(filepath.Join(publishedData, "pin.json")), "")

	s.block("undecided recovery")
	recoveryTree := makeTree(filepath.Join(root, "repo-recovery"))
	copyTree(dataDir, filepath.Join(recoveryTree, data))
	beforeRecovery = recoveryMaterial()
	result = runWriter(fixtureRoot, recoveryTree, pinDir,
		[]string{"v0.0.3", "--review-determination", "2026-02-07", "--reviewer", "third-reviewer"},
		seams("fail-write=5,fail-restore=0"), 0)
	output = result.Stdout + result.Stderr
	s.check("an incomplete rollback exits 3", result.Status == 3, lastN(output, 600))
	retained := []string{}
	for path := range recoveryMaterial() {
		if !beforeRecovery[path] {
			retained = append(retained, path)
		}
	}
	sort.Strings(retained)
	recordHolder := []string{}
	for _, path := range retained {
		if fileExists(filepath.Join(path, "recovery.json")) {
			recordHolder = append(recordHolder, path)
		}
	}
	s.check("the incomplete rollback retains its publication work directory",
		len(recordHolder) == 1, fmt.Sprintf("(%v)", retained))
	if len(recordHolder) > 0 {
		workDirectory := recordHolder[0]
		s.check("the retained directory carries the transaction backups",
			dirExists(filepath.Join(workDirectory, "backup")), "")
		s.check("the writer prints the recovery instruction", strings.Contains(output, "STOP: recover"), "")
	}
	for _, path := range retained {
		goplsfixture.RemoveTree(path)
	}

	// --- signal during staging ------------------------------------------
	s.block("signal during staging")
	interrupted := makeTree(filepath.Join(root, "repo-signal"))
	copyTree(dataDir, filepath.Join(interrupted, data))
	before = snapshot(filepath.Join(interrupted, data))
	beforeRecovery = recoveryMaterial()
	held = fixtureRoot.Proxy.Hold(goplsfixture.Root, "v0.0.3", "zip")
	process = startWriter(fixtureRoot, interrupted, pinDir, []string{"v0.0.3"}, "staging", nil)
	s.check("the proxy held a module object the staging writer asked for",
		held.Wait(120*time.Second), fmt.Sprintf("(%s)", held.Path))
	verdict := goplsfixture.SendSignal(root, process.Pid())
	held.Release()
	signalResult, signalOK := finished(process, 300*time.Second)
	s.check("the supervisor delivered SIGTERM to the writer it owns", verdict == "sent", verdict)
	s.check("a signal during staging exits 143",
		signalOK && signalResult.Status == 143,
		fmt.Sprintf("(status %d) %s %s", signalResult.Status, lastN(signalResult.Stdout, 300), lastN(signalResult.Stderr, 300)))
	s.check("a signal during staging changes no committed byte",
		mapsEqualSnapshot(snapshot(filepath.Join(interrupted, data)), before), "")
	leaked = []string{}
	for path := range recoveryMaterial() {
		if !beforeRecovery[path] {
			leaked = append(leaked, path)
		}
	}
	s.check("a signal during staging removes the work directory", len(leaked) == 0, "(retained work)")

	// --- signal mid-copy -------------------------------------------------
	s.block("signal mid-copy (R13c)")
	midcopy := makeTree(filepath.Join(root, "repo-signal-copy"))
	copyTree(dataDir, filepath.Join(midcopy, data))
	dockerfileBeforeBytes, _ := os.ReadFile(filepath.Join(midcopy, dockerfileRel))
	beforeRecovery = recoveryMaterial()
	process = startWriter(fixtureRoot, midcopy, pinDir,
		[]string{"v0.0.3", "--review-determination", "2026-03-06", "--reviewer", "signal-reviewer"}, "r13c",
		seams("pause-at=publish:2"))
	s.check("the writer reached the copy of destination 2",
		awaitOutput(process, pausedPrefix+" publish:2", 300*time.Second), "")
	verdict = goplsfixture.SendSignal(root, process.Pid())
	signalResult, signalOK = finished(process, 300*time.Second)
	output = signalResult.Stdout + signalResult.Stderr
	s.check("the supervisor delivered SIGTERM to the writer it owns", verdict == "sent", verdict)
	s.check("a signal mid-copy exits 143", signalOK && signalResult.Status == 143,
		fmt.Sprintf("(status %d) %s", signalResult.Status, lastN(output, 600)))
	currentDockerfile, _ = os.ReadFile(filepath.Join(midcopy, dockerfileRel))
	s.check("a signal mid-copy restores every source",
		mapsEqualDigests(digests(filepath.Join(midcopy, data)), digests(dataDir)) &&
			bytes.Equal(currentDockerfile, dockerfileBeforeBytes), lastN(output, 600))
	retained = []string{}
	for path := range recoveryMaterial() {
		if !beforeRecovery[path] {
			retained = append(retained, path)
		}
	}
	hasBackup := false
	for _, path := range retained {
		if dirExists(filepath.Join(path, "backup")) {
			hasBackup = true
		}
	}
	s.check("a restored interruption retains its numbered backups", hasBackup, fmt.Sprintf("(%v)", retained))
	s.check("a restored interruption tells the maintainer to recover",
		strings.Contains(output, "STOP: recover"), lastN(output, 400))
	for _, path := range retained {
		goplsfixture.RemoveTree(path)
	}

	// --- signal after the copies ----------------------------------------
	s.block("signal after the copies, before the outcome (R13d)")
	publishing := makeTree(filepath.Join(root, "repo-signal-publish"))
	copyTree(dataDir, filepath.Join(publishing, data))
	beforeRecovery = recoveryMaterial()
	process = startWriter(fixtureRoot, publishing, pinDir,
		[]string{"v0.0.3", "--review-determination", "2026-03-06", "--reviewer", "signal-reviewer"}, "r13d",
		seams("pause-at=returned"))
	s.check("the writer copied every destination",
		awaitOutput(process, pausedPrefix+" returned", 300*time.Second), "")
	verdict = goplsfixture.SendSignal(root, process.Pid())
	signalResult, signalOK = finished(process, 300*time.Second)
	output = signalResult.Stdout + signalResult.Stderr
	s.check("the supervisor delivered SIGTERM to the writer it owns", verdict == "sent", verdict)
	s.check("a signal after the copies reports the undecided status 3",
		signalOK && signalResult.Status == 3,
		fmt.Sprintf("(status %d) %s", signalResult.Status, lastN(output, 600)))
	publishingNames := sortedNames(filepath.Join(publishing, data))
	s.check("an undecided publication leaves the staged bytes published",
		reflect.DeepEqual(publishingNames, expectedNames) &&
			strings.Contains(readText(filepath.Join(publishing, dockerfileRel)), "ARG GOPLS_VERSION=v0.0.3"),
		lastN(output, 400))
	retained = []string{}
	for path := range recoveryMaterial() {
		if !beforeRecovery[path] {
			retained = append(retained, path)
		}
	}
	hasRecovery := false
	for _, path := range retained {
		if fileExists(filepath.Join(path, "recovery.json")) {
			hasRecovery = true
		}
	}
	s.check("an undecided publication retains recovery.json", hasRecovery, fmt.Sprintf("(%v)", retained))
	s.check("an undecided publication prints the recovery instruction",
		strings.Contains(output, "STOP: recover"), lastN(output, 400))
	for _, path := range retained {
		goplsfixture.RemoveTree(path)
	}

	// --- retained proposal ----------------------------------------------
	s.block("retained proposal")
	proposalTree := makeTree(filepath.Join(root, "repo-proposal"))
	copyTree(dataDir, filepath.Join(proposalTree, data))
	before = snapshot(filepath.Join(proposalTree, data))
	result = runWriter(fixtureRoot, proposalTree, pinDir, []string{"v0.0.3"}, nil, 0)
	output = result.Stdout + result.Stderr
	s.check("a renewal refusal exits 1", result.Status == 1, lastN(output, 400))
	kept := retainedProposal(result)
	s.check("the refusal prints the retained proposal path", kept != "", lastN(output, 600))
	if kept != "" {
		proposedNames := sortedNames(filepath.Join(kept, "gopls-closure"))
		s.check("the retained proposal holds the exact proposed files",
			reflect.DeepEqual(proposedNames, []string{"THIRD_PARTY_LICENSES", "go.mod", "go.sum",
				"gopls.go.mod", "pin.proposal.json"}),
			fmt.Sprintf("(%v)", proposedNames))
		s.check("the retained proposal carries the Dockerfile and the printed diff",
			fileExists(filepath.Join(kept, "Dockerfile")) && fileExists(filepath.Join(kept, "proposal.txt")), "")
		diffText := readText(filepath.Join(kept, "proposal.txt"))
		s.check("the retained diff carries per-line go.sum deltas, not only counts",
			strings.Contains(diffText, "go.sum:") &&
				(strings.Contains(diffText, "\n  + ") || strings.Contains(diffText, "\n  - ")),
			lastN(diffText, 600))
		s.check("the retained diff names the notice and signature deltas explicitly",
			strings.Contains(diffText, "notice ") && strings.Contains(diffText, "signature inventory"),
			lastN(diffText, 600))
		proposalDocument := goplsfixture.AsObject(goplsfixture.DecodeJSON(
			readBytes(filepath.Join(kept, "gopls-closure", "pin.proposal.json"))))
		proposalAuth := goplsfixture.AsObject(proposalDocument["authentication"])
		s.check("the retained proposal has no review date or reviewer",
			proposalAuth["reviewed_on"] == nil && proposalAuth["reviewer"] == nil, "")
		s.check("the retained proposal is not a readable pin",
			!fileExists(filepath.Join(kept, "gopls-closure", "pin.json")), "")
	}
	s.check("the refusal published nothing into the checkout",
		mapsEqualSnapshot(snapshot(filepath.Join(proposalTree, data)), before), "")

	s.block("renewal bound to the retained proposal")
	if kept == "" {
		s.check("a retained proposal was available to bind", false, "")
	} else {
		result = runWriter(fixtureRoot, proposalTree, pinDir,
			[]string{"v0.0.3", "--review-determination", "2026-03-01", "--reviewer", "binder",
				"--proposal", kept}, nil, 0)
		s.check("an approved run bound to the proposal publishes (status 0)",
			result.Status == 0, lastN(result.Stdout, 800)+lastN(result.Stderr, 400))
		document = goplsfixture.ReadPinDocument(filepath.Join(proposalTree, data))
		s.check("the approved run records the renewed review",
			goplsfixture.AsObject(document["authentication"])["reviewer"] == "binder", "")
	}

	s.block("a proposal must be a real retained proposal")
	unchangedTree := makeTree(filepath.Join(root, "repo-proposal-invalid"))
	copyTree(dataDir, filepath.Join(unchangedTree, data))
	before = snapshot(filepath.Join(unchangedTree, data))
	result = runWriter(fixtureRoot, unchangedTree, pinDir,
		append(append([]string{"v0.0.1"}, review...), "--proposal", filepath.Join(root, "no-such-proposal")), nil, 0)
	output = result.Stdout + result.Stderr
	s.check("a nonexistent --proposal is refused even when nothing would change",
		result.Status == 1 && strings.Contains(output, "--proposal is not a directory"), lastN(output, 400))
	s.check("the invalid-proposal refusal changed no committed byte",
		mapsEqualSnapshot(snapshot(filepath.Join(unchangedTree, data)), before), "")
	empty := filepath.Join(root, "empty-proposal")
	goplsfixture.Must(os.MkdirAll(empty, 0o755))
	result = runWriter(fixtureRoot, unchangedTree, pinDir,
		append(append([]string{"v0.0.1"}, review...), "--proposal", empty), nil, 0)
	output = result.Stdout + result.Stderr
	s.check("a directory that is not a retained proposal is refused",
		result.Status == 1 && strings.Contains(output, "not a retained proposal"), lastN(output, 400))

	s.block("renewal refused when the proposal changed")
	driftedTree := makeTree(filepath.Join(root, "repo-proposal-drift"))
	copyTree(dataDir, filepath.Join(driftedTree, data))
	result = runWriter(fixtureRoot, driftedTree, pinDir, []string{"v0.0.3"}, nil, 0)
	kept = retainedProposal(result)
	s.check("a second proposal was retained", kept != "", lastN(result.Stdout+result.Stderr, 400))
	if kept != "" {
		goSumPath := filepath.Join(kept, "gopls-closure", "go.sum")
		body, _ := os.ReadFile(goSumPath)
		goplsfixture.Must(os.WriteFile(goSumPath, append(body, '\n'), 0o644))
		before = snapshot(filepath.Join(driftedTree, data))
		result = runWriter(fixtureRoot, driftedTree, pinDir,
			[]string{"v0.0.3", "--review-determination", "2026-03-02", "--reviewer", "binder",
				"--proposal", kept}, nil, 0)
		output = result.Stdout + result.Stderr
		s.check("a changed proposal is refused before publication",
			result.Status == 1 &&
				strings.Contains(output, "the reviewed proposal changed since it was retained"),
			lastN(output, 400))
		s.check("the refused binding published nothing",
			mapsEqualSnapshot(snapshot(filepath.Join(driftedTree, data)), before), "")
		goplsfixture.RemoveTree(kept)
	}

	s.block("a changed Dockerfile in the proposal")
	result = runWriter(fixtureRoot, driftedTree, pinDir, []string{"v0.0.3"}, nil, 0)
	kept = retainedProposal(result)
	s.check("a proposal was retained for the Dockerfile control", kept != "", lastN(result.Stdout+result.Stderr, 400))
	if kept != "" {
		dockerfilePath := filepath.Join(kept, "Dockerfile")
		body, _ := os.ReadFile(dockerfilePath)
		goplsfixture.Must(os.WriteFile(dockerfilePath, []byte(strings.Replace(string(body),
			"ARG GOPLS_VERSION=v0.0.3", "ARG GOPLS_VERSION=v0.0.3 ", 1)), 0o644))
		before = snapshot(filepath.Join(driftedTree, data))
		result = runWriter(fixtureRoot, driftedTree, pinDir,
			[]string{"v0.0.3", "--review-determination", "2026-03-02", "--reviewer", "binder",
				"--proposal", kept}, nil, 0)
		output = result.Stdout + result.Stderr
		s.check("a changed Dockerfile in the proposal is refused",
			result.Status == 1 &&
				strings.Contains(output, "the reviewed proposal changed since it was retained: Dockerfile"),
			lastN(output, 400))
		s.check("the Dockerfile refusal published nothing",
			mapsEqualSnapshot(snapshot(filepath.Join(driftedTree, data)), before), "")
		goplsfixture.RemoveTree(kept)
	}

	// --- same sums, changed reviewed evidence ---------------------------
	s.block("same sums: notice identity change")
	noticeTree := makeTree(filepath.Join(root, "repo-notice"))
	copyTree(dataDir, filepath.Join(noticeTree, data))
	reNotice(filepath.Join(noticeTree, data))
	result = writerCheck(fixtureRoot, noticeTree, pinDir, nil)
	s.check("the hand-edited notice record still verifies offline", result.Status == 0, lastN(result.Stderr, 400))
	before = snapshot(filepath.Join(noticeTree, data))
	result = runWriter(fixtureRoot, noticeTree, pinDir, []string{"v0.0.1"}, nil, 0)
	output = result.Stdout + result.Stderr
	s.check("a notice-identity change with unchanged sums requires renewal",
		result.Status == 1 && strings.Contains(output, "requires renewed review"), lastN(output, 400))
	s.check("the notice renewal refusal changed no committed byte",
		mapsEqualSnapshot(snapshot(filepath.Join(noticeTree, data)), before), "")
	result = runWriter(fixtureRoot, noticeTree, pinDir,
		[]string{"v0.0.1", "--review-determination", "2026-03-03", "--reviewer", "notice-reviewer"}, nil, 0)
	s.check("an explicit renewal of the notice change publishes", result.Status == 0,
		lastN(result.Stdout, 600)+lastN(result.Stderr, 400))
	document = goplsfixture.ReadPinDocument(filepath.Join(noticeTree, data))
	s.check("the renewal records the new reviewer",
		goplsfixture.AsObject(document["authentication"])["reviewer"] == "notice-reviewer", "")
	licenseBody, _ := os.ReadFile(filepath.Join(noticeTree, data, "THIRD_PARTY_LICENSES"))
	s.check("the renewal restored the source notice bytes",
		goplsfixture.SHA256Hex(licenseBody) ==
			goplsfixture.AsObject(document["files"])["THIRD_PARTY_LICENSES"], "")

	s.block("same sums: signature inventory change")
	inventoryTree = makeTree(filepath.Join(root, "repo-inventory-change"))
	copyTree(dataDir, filepath.Join(inventoryTree, data))
	reviewedInventory := addInventoryRecord(filepath.Join(inventoryTree, data))
	before = snapshot(filepath.Join(inventoryTree, data))
	result = runWriter(fixtureRoot, inventoryTree, pinDir, []string{"v0.0.1"}, nil, 0)
	output = result.Stdout + result.Stderr
	s.check("a record carrying an unreviewed signature keeps the record loadable",
		!strings.Contains(output, "partial or unrecognized"), lastN(output, 400))
	s.check("a signature inventory change with unchanged sums requires renewal",
		result.Status == 1 && strings.Contains(output, "requires renewed review"), lastN(output, 400))
	s.check("the inventory refusal changed no committed byte",
		mapsEqualSnapshot(snapshot(filepath.Join(inventoryTree, data)), before), "")
	result = runWriter(fixtureRoot, inventoryTree, pinDir,
		[]string{"v0.0.1", "--review-determination", "2026-03-04", "--reviewer", "inventory-reviewer"}, nil, 0)
	s.check("a renewal publishes over the inventory drift", result.Status == 0,
		lastN(result.Stdout, 600)+lastN(result.Stderr, 400))
	document = goplsfixture.ReadPinDocument(filepath.Join(inventoryTree, data))
	publishedInventory := goplsfixture.AsArray(goplsfixture.AsObject(document["authentication"])["known_vcs_signatures"])
	s.check("the renewal cannot adopt an inventory record the writer does not carry",
		reflect.DeepEqual(publishedInventory, reviewedInventory),
		fmt.Sprint(publishedInventory))

	s.block("same sums: policy change")
	policyTree := makeTree(filepath.Join(root, "repo-policy-change"))
	copyTree(dataDir, filepath.Join(policyTree, data))
	revisePolicy(filepath.Join(policyTree, data))
	before = snapshot(filepath.Join(policyTree, data))
	result = runWriter(fixtureRoot, policyTree, pinDir, []string{"v0.0.1"}, nil, 0)
	output = result.Stdout + result.Stderr
	s.check("a record with an unsupported policy is refused before staging",
		result.Status == 1 && strings.Contains(output, "partial or unrecognized"), lastN(output, 400))
	s.check("the policy refusal changed no committed byte",
		mapsEqualSnapshot(snapshot(filepath.Join(policyTree, data)), before), "")

	s.block("settings classifier")
	reviewed := map[string]map[string]string{}
	for arch, values := range reviewedSettings {
		copied := map[string]string{}
		for key, value := range values {
			copied[key] = value
		}
		reviewed[arch] = copied
	}
	s.check("the classifier reads the reviewed map as no possible refusal",
		settingsVerdict(reviewed) == SettingsReviewed, string(jsonMust(reviewed)))
	altered := map[string]map[string]string{}
	for arch, values := range reviewed {
		copied := map[string]string{}
		for key, value := range values {
			copied[key] = value
		}
		altered[arch] = copied
	}
	altered["amd64"]["DefaultGODEBUG"] = "unreviewed=1"
	s.check("the classifier reads one changed setting as a refusal expectation",
		settingsVerdict(altered) == SettingsDifferent, string(jsonMust(altered)))
	s.check("the classifier decides nothing from an unprobed compiler",
		settingsVerdict(nil) == SettingsUnprobed, "")
	pinnedVerdict := settingsVerdict(measuredSettings(fixtureRoot.GoRoot))
	s.check("the probe reproduces the reviewed settings for the pinned compiler",
		pinnedVerdict == SettingsReviewed, fmt.Sprintf("(%s)", pinnedVerdict))

	s.block("second compiler")
	if alternate.Root == "" {
		s.notRunFamilies["second compiler"] = true
		fmt.Printf("  NOT RUN: no usable second Go toolchain (%s), so the settings tripwire cannot be exercised with a different compiler\n", alternate.Reason)
	} else {
		alternateVersion := alternate.Version
		verdict := settingsVerdict(measuredSettings(alternate.Root))
		switch verdict {
		case SettingsReviewed:
			s.notRunFamilies["second compiler"] = true
			fmt.Printf("  NOT RUN: go%s produces the reviewed build settings, so the settings tripwire cannot refuse it\n", alternateVersion)
		case SettingsUnprobed:
			s.notRunFamilies["second compiler"] = true
			fmt.Printf("  NOT RUN: go%s at %s did not report its build settings, so the refusal expectation is undecided\n", alternateVersion, alternate.Root)
		default:
			second := makeTree(filepath.Join(root, "repo-second-go"))
			copyTree(dataDir, filepath.Join(second, data))
			goplsfixture.Must(os.WriteFile(filepath.Join(second, dockerfileRel),
				[]byte(fmt.Sprintf("ARG GO_VERSION=%s\nFROM fixture\nARG GOPLS_VERSION=v0.0.1\n", alternateVersion)), 0o644))
			before = snapshot(filepath.Join(second, data))
			result = runWriter(fixtureRoot, second, pinDir, []string{"v0.0.1"},
				map[string]string{"PATH": filepath.Join(alternate.Root, "bin") + ":" +
					goplsfixture.WriterPath(fixtureRoot.GoRoot, pinDir)}, 0)
			output = result.Stdout + result.Stderr
			s.check(fmt.Sprintf("a second real compiler (go%s) is refused by the reviewed build settings", alternateVersion),
				result.Status == 1 && strings.Contains(output, "build settings differ"), lastN(output, 600))
			s.check("the second-compiler refusal changed no committed byte",
				mapsEqualSnapshot(snapshot(filepath.Join(second, data)), before), "")
			s.check("the refusal names the settings, not a generic failure",
				strings.Contains(output, "build settings differ from the reviewed Linux target settings"),
				lastN(output, 400))
		}
	}
}

func readBytes(path string) []byte {
	body, err := os.ReadFile(path)
	if err != nil {
		panic(err)
	}
	return body
}

var _ = syscall.SIGTERM

func lastN(value string, count int) string {
	if len(value) <= count {
		return value
	}
	return value[len(value)-count:]
}
