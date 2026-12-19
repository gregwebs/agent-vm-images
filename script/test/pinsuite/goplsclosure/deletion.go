package goplsclosure

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/gregwebs/agent-vm-images/script/test/pinsuite/goplsfixture"
)

type guardResult struct {
	name   string
	passed bool
	detail string
}

// --- the deleted oracle prohibition table
//
// The prohibition table is the only exempt region: everything outside it is
// scanned like any other file, including this file's own prose. #254 deleted the
// Python reader, its stager, the frozen shell writer with its two modules and the
// test launcher, and retired the Python audit hook; these are their names, bytes
// and the machinery that only ran them.
const deletionOwner = "script/test/pinsuite/goplsclosure/deletion.go"

var deletedFiles = []string{
	"examples/layers/go-dev/gopls_closure.py",
	"script/dev/gopls-closure-update.py",
	"script/test/fixtures/gopls-closure/oracle",
	"script/test/fixtures/gopls-closure/oracle/gopls_closure.py",
	"script/test/fixtures/gopls-closure/oracle/gopls-closure-update.py",
	"script/test/fixtures/gopls-closure/oracle/upgrade-gopls.sh",
	"script/test/fixtures/gopls-closure/launcher.py",
	"script/test/fixtures/rust-toolchain/guards.py",
}

var deletedNames = []string{
	"gopls_closure",
	"gopls-closure-update.py",
	"gopls-closure/oracle",
	"gopls-closure/launcher.py",
	"guards.py",
}

var deletedModules = []string{"gopls_closure", "gopls_closure_update", "guards", "launcher"}

var deletedDefinitions = []string{
	"ClosureError", "load_closure", "render_go_mod", "parse_wrapper_go_mod",
	"parse_root_go_mod", "parse_go_sum", "render_licenses", "parse_licenses",
	"verify_module_build_info", "verify_module_licenses", "check_adoption_restriction",
	"GoEnvironment", "StageRequest", "MaintenanceEnvironment", "write_candidate",
	"_carried",
}

var deletedDigests = []string{
	"d90e43da9148daca2a0923157f7212bdd74c5f2d8d7037beb25e875353a2f0af",
	"06c94ed470ccb1d1e2111474e87584d6786afe12739decb8c207f9058cb34483",
	"7961aee3998622024a81b560452f31d9efd5974f3ae5eaffd0897af0da8227dd",
	"9ce364b2943719565fa8e6ff327bb48c1bfb4cf8b5e29d7899b31909c9251a29",
	"247e9ff4720c0f3c00a7ab6e9160a1679cb7038bb437fb63bd861cf13455b584",
}

var deletedMachinery = []string{
	"guards.install", "oracle_sources", "write_launcher", "ORACLE_WRITER_TOOLS",
	"python_stage", "PYTHON_READER", "PYTHON_STAGER", "bypass_checker",
	"mutant_module", "run_install", "recording_runner",
}

var machineryScope = []string{
	"script/test/gopls-",
	"script/test/fixtures/gopls-closure/",
	"script/test/go-example.sh",
	"script/test/example-layers.sh",
	"script/test/pinsuite/gopls",
}

const machineryLabel = "the gopls suites and fixtures"
const machineryTableStart = "// --- the deleted " + "oracle"
const machineryTableEnd = "// --- end of the deleted " + "oracle"

var deletionTable = goplsfixture.DeletionTable{
	Files:          deletedFiles,
	Names:          deletedNames,
	Modules:        deletedModules,
	Definitions:    deletedDefinitions,
	Digests:        deletedDigests,
	Machinery:      deletedMachinery,
	MachineryScope: machineryScope,
	MachineryLabel: machineryLabel,
	ExemptionOwner: deletionOwner,
	ExemptionStart: machineryTableStart,
	ExemptionEnd:   machineryTableEnd,
}

func reintroductionControls(root string) []guardResult {
	base := [][2]string{{"README.md", "# fixture\n"}, {"script/test/ok.py", "import os\n"}}
	results := []guardResult{}
	control := func(name string, plant [][2]string, rule string, table *goplsfixture.DeletionTable) {
		use := deletionTable
		if table != nil {
			use = *table
		}
		findings := goplsfixture.Scan(append(append([][2]string{}, base...), plant...), use)
		strs := make([]string, 0, len(findings))
		matched := false
		for _, finding := range findings {
			formatted := finding.String()
			strs = append(strs, formatted)
			if strings.Contains(formatted, rule) {
				matched = true
			}
		}
		results = append(results, guardResult{name, matched, fmt.Sprintf("(%v)", strs)})
	}
	clean := goplsfixture.Scan(base, deletionTable)
	results = append(results, guardResult{"the clean control tree has no finding", len(clean) == 0,
		fmt.Sprintf("(%v)", clean)})
	control("C1 a tracked copy of the deleted reader is reported", [][2]string{
		{"examples/layers/go-dev/gopls_closure.py", "the reader\n"}},
		"examples/layers/go-dev/gopls_closure.py is not in the tracked listing", nil)
	control("C2 a doc line naming the reader is reported", [][2]string{
		{"docs/x.md", "the reader `gopls_closure.py`\n"}},
		"no tracked file names 'gopls_closure'", nil)
	control("C3 an aliased import of the reader is reported", [][2]string{
		{"a.py", "import gopls_closure as model\n"}},
		"no tracked Python file imports 'gopls_closure'", nil)
	control("C4 a parenthesised from-import binds the hook name", [][2]string{
		{"a.py", "from x import (\n    guards,\n)\n"}},
		"no tracked Python file imports 'guards'", nil)
	control("C5 an aliased import of the launcher is reported", [][2]string{
		{"a.py", "import launcher as l\n"}},
		"no tracked Python file imports 'launcher'", nil)
	control("C6 a path assembled for spec_from_file_location is reported", [][2]string{
		{"a.py", "importlib.util.spec_from_file_location('m', 'script/dev/gopls-closure-update.py')\n"}},
		"no tracked file names 'gopls-closure-update.py'", nil)
	control("C7 a Dockerfile mount naming the reader is reported", [][2]string{
		{"Dockerfile", "RUN --mount=type=bind,source=gopls_closure.py,target=/tmp/r.py python3 /tmp/r.py\n"}},
		"no tracked file names 'gopls_closure'", nil)
	digest := goplsfixture.SHA256Hex([]byte("synthetic bytes\n"))
	table := deletionTable
	table.Digests = append(append([]string{}, deletionTable.Digests...), digest)
	control("C8 a byte copy of a deleted file is reported",
		[][2]string{{"script/test/fixtures/x/reader.py", "synthetic bytes\n"}},
		"no tracked file is a byte copy of a deleted file", &table)
	control("C9 a renamed copy that keeps the deleted API is reported", [][2]string{
		{"b.py", "def load_closure(directory):\n    ...\n"}},
		"no tracked Python file defines 'load_closure'", nil)
	ownerPath := filepath.Join(root, deletionOwner)
	ownerBody, err := os.ReadFile(ownerPath)
	goplsfixture.Must(err)
	planted := string(ownerBody) + "// see gopls_closure\n"
	control("C10 this file is exempt only inside its table region", [][2]string{
		{deletionOwner, planted}},
		"no tracked file names 'gopls_closure'", nil)
	control("C11 an unparseable tracked Python file is red", [][2]string{
		{"c.py", "def broken(:\n"}},
		"every tracked Python file parses, so the import scan covers it", nil)
	control("C12 the retired hook machinery in a fixture is reported", [][2]string{
		{"script/test/fixtures/gopls-closure/x.py", "guards.install([])\n"}},
		"the gopls suites and fixtures do not name 'guards.install'", nil)
	return results
}

// --- end of the deleted oracle
