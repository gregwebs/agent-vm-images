package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/gregwebs/agent-vm-images/script/test/pinsuite/dshupgrade/eventlog"
	"github.com/gregwebs/agent-vm-images/script/test/pinsuite/dshupgrade/orderedjson"
)

// npm answers the two queries the upgrade makes of the registry, and refuses
// everything else. Its replies are the bytes the committed fixtures were read
// from: compact JSON in Python's member order, because the product's own
// selection is derived from them.
func npm(arguments []string) (int, error) {
	role, classified := npmRole(arguments)
	if !classified {
		// A call outside the two documented queries has no npm role to be recorded
		// under, so it is a violation and nothing else: an unclassified `npm` event
		// would be an event the grammar cannot say the meaning of.
		return 0, fmt.Errorf("dsh npm must be one of the two documented queries, got %v", arguments)
	}
	if err := record(eventlog.KindNPM, role, arguments); err != nil {
		return 0, err
	}
	if len(arguments) == 0 || arguments[0] != "view" {
		return 0, fmt.Errorf("dsh npm must be view-only, got %v", arguments)
	}
	if registry := os.Getenv("npm_config_registry"); registry != "https://registry.npmjs.org/" {
		return 0, fmt.Errorf("npm_config_registry is %q, want the reviewed registry", registry)
	}
	manifest, err := os.ReadFile("package.json")
	if err != nil {
		return 0, fmt.Errorf("the metadata query runs in a directory with no package.json: %v", err)
	}
	var parsed map[string]any
	if err := json.Unmarshal(manifest, &parsed); err != nil {
		return 0, fmt.Errorf("the metadata query's package.json is not JSON: %v", err)
	}
	if len(parsed) != 1 || parsed["private"] != true {
		return 0, fmt.Errorf("the metadata query's package.json is %s, want {\"private\": true}", strings.TrimSpace(string(manifest)))
	}
	for _, variable := range []string{"npm_config_userconfig", "npm_config_globalconfig"} {
		path := os.Getenv(variable)
		if path == "" {
			return 0, fmt.Errorf("%s is unset: the fixture requires an empty configuration file", variable)
		}
		body, err := os.ReadFile(path)
		if err != nil {
			return 0, fmt.Errorf("cannot read %s: %v", path, err)
		}
		if len(body) != 0 {
			return 0, fmt.Errorf("%s is not empty: %q", path, body)
		}
	}
	if os.Getenv("DSH_TEST_MODE") == "metadata-failure" {
		fmt.Fprintln(os.Stderr, "fixture registry unavailable")
		return 1, nil
	}
	// Every role is named: this module's closed enums are switched over
	// exhaustively, and the roles npm does not answer say so rather than falling
	// into a default a new role could join silently.
	switch role {
	case eventlog.RoleDistTags:
		reply := orderedjson.New()
		tags := orderedjson.New()
		tags.Set("latest", orderedjson.Value("0.1.5-rc.2"))
		tags.Set("next", orderedjson.Value("0.1.5-rc.1"))
		reply.Set("dist-tags", tags)
		reply.Set("versions", []orderedjson.Value{orderedjson.Value("0.1.5-rc.1"), orderedjson.Value("0.1.5-rc.2")})
		// Long past the cooldown cutoff, so the resolver selects the `latest` tag.
		times := orderedjson.New()
		times.Set("0.1.5-rc.1", orderedjson.Value("2020-01-01T00:00:00.000Z"))
		times.Set("0.1.5-rc.2", orderedjson.Value("2020-01-02T00:00:00.000Z"))
		reply.Set("time", times)
		fmt.Println(string(orderedjson.Compact(reply)))
	case eventlog.RoleMetadata:
		selection := arguments[1]
		at := strings.LastIndex(selection, "@")
		if at <= 0 {
			return 0, fmt.Errorf("the metadata query does not name a version: %q", selection)
		}
		reply := orderedjson.New()
		reply.Set("version", orderedjson.Value(selection[at+1:]))
		distribution := orderedjson.New()
		distribution.Set("integrity", orderedjson.Value("sha512-fixture"))
		reply.Set("dist", distribution)
		reply.Set("peerDependencies", orderedjson.New())
		fmt.Println(string(orderedjson.Compact(reply)))
	case eventlog.RoleVersion, eventlog.RoleResolve, eventlog.RolePause, eventlog.RoleOrphan,
		eventlog.RoleNestedHold, eventlog.RoleTermError, eventlog.RoleLSFiles,
		eventlog.RoleStatus, eventlog.RoleRevParse, eventlog.RoleUnhandled:
		return 0, fmt.Errorf("the npm query's role %q is not one npm answers", role)
	}
	return 0, nil
}

// npmRole is the classification the query is answered under. A query that is
// neither of the two shapes is recorded without a role and refused: the fixture
// must not guess what an unrecognised call meant.
func npmRole(arguments []string) (eventlog.Role, bool) {
	if len(arguments) == 6 && arguments[0] == "view" && arguments[2] == "dist-tags" &&
		arguments[3] == "versions" && arguments[4] == "time" && arguments[5] == "--json" {
		return eventlog.RoleDistTags, true
	}
	if len(arguments) == 6 && arguments[0] == "view" && arguments[2] == "version" &&
		arguments[3] == "dist" && arguments[4] == "peerDependencies" && arguments[5] == "--json" {
		return eventlog.RoleMetadata, true
	}
	return "", false
}

// goTool is the consumer harness's compiler, and only its version. The fixture
// context is not a Go toolchain, so a build is a violation rather than something
// this persona fakes: the admission floor is the adapter invocation, and a case
// that needed a compile would have to say so.
func goTool(arguments []string) (int, error) {
	if err := record(eventlog.KindGo, eventlog.RoleVersion, arguments); err != nil {
		return 0, err
	}
	if len(arguments) != 2 || arguments[0] != "version" {
		return 0, fmt.Errorf("the fixture harness must not build: %v", arguments)
	}
	fmt.Printf("%s: go1.27.3\n", arguments[1])
	return 0, nil
}

// gitTool is the one tracked-path question the proposal rule asks, plus the two
// shapes the product calls for an unrelated reason.
//
// The rule under test is where a relative pathspec resolves: git resolves it
// against `-C`, not against the caller's working directory, so a spelling that
// names the tracked project from one directory names a different file from
// another. The fixture answers exactly that question.
func gitTool(arguments []string) (int, error) {
	if err := record(eventlog.KindGit, gitRole(arguments), arguments); err != nil {
		return 0, err
	}
	for _, argument := range arguments {
		switch argument {
		case "ls-files":
			return gitListed(arguments)
		case "status":
			return 0, nil
		case "rev-parse":
			fmt.Println(strings.Repeat("f", 40))
			return 0, nil
		}
	}
	// Python's fixture exits 1 for a shape it does not know, and the product
	// treats that as "not a repository"; the role says which shape it was.
	return 1, nil
}

func gitRole(arguments []string) eventlog.Role {
	for _, argument := range arguments {
		switch argument {
		case "ls-files":
			return eventlog.RoleLSFiles
		case "status":
			return eventlog.RoleStatus
		case "rev-parse":
			return eventlog.RoleRevParse
		}
	}
	return eventlog.RoleUnhandled
}

func gitListed(arguments []string) (int, error) {
	root, err := os.Getwd()
	if err != nil {
		return 0, fmt.Errorf("cannot read the working directory: %v", err)
	}
	for index, argument := range arguments {
		if argument == "-C" && index+1 < len(arguments) {
			root = arguments[index+1]
		}
	}
	tracked := filepath.Join(root, "images", "tools", "dsh")
	path := arguments[len(arguments)-1]
	if !filepath.IsAbs(path) {
		path = filepath.Join(root, path)
	}
	path, err = filepath.Abs(path)
	if err != nil {
		return 0, fmt.Errorf("cannot resolve %q: %v", arguments[len(arguments)-1], err)
	}
	if path == tracked || strings.HasPrefix(path, tracked+string(filepath.Separator)) {
		return 0, nil
	}
	return 1, nil
}

// copyTool logs the pair it copied and then copies it. The publication is Go and
// never runs this; the product's staging does.
func copyTool(arguments []string) (int, error) {
	source := ""
	if len(arguments) >= 2 {
		source = arguments[len(arguments)-2]
	}
	if err := record(eventlog.KindCP, "", []string{source, lastArgument(arguments)}); err != nil {
		return 0, err
	}
	if err := execReplacing("/bin/cp", append([]string{"/bin/cp"}, arguments...)); err != nil {
		return 0, err
	}
	return 0, nil
}

func lastArgument(arguments []string) string {
	if len(arguments) == 0 {
		return ""
	}
	return arguments[len(arguments)-1]
}

// removeTool records the invocation and then replaces itself with the real rm.
//
// It used to record nothing, on the argument that the product's scratch removal is its
// own -- and that made a fixture-mediated `rm` before a refusal invisible, which is a
// false green over the refusal rather than the #288 host-tool exception.
func removeTool(arguments []string) (int, error) {
	if err := record(eventlog.KindRM, "", arguments); err != nil {
		return 0, err
	}
	if err := execReplacing("/bin/rm", append([]string{"/bin/rm"}, arguments...)); err != nil {
		return 0, err
	}
	return 0, nil
}

// dockerValue is the docker call's record: the command and the client
// configuration directory the caller's environment named.
type dockerValue struct {
	Args   []string `json:"args"`
	Config *string  `json:"config"`
}

// dockerTool hands over to the consumers' self-test's fake docker client, with
// this process's identity: the same pid, the same group, the same parent. The
// client configuration directory is recorded because #139's subject is that the
// gate sees the caller's, not one derived from a redirected HOME.
func dockerTool(arguments []string) (int, error) {
	interpreter, err := requireVariable("DSH_TEST_PYTHON")
	if err != nil {
		return 0, err
	}
	var config *string
	if value, named := os.LookupEnv("DOCKER_CONFIG"); named {
		config = &value
	}
	if err := record(eventlog.KindDocker, "", dockerValue{Args: arguments, Config: config}); err != nil {
		return 0, err
	}
	argv := []string{interpreter, filepath.Join(repository(), consumersSelfTest), "--fake-docker"}
	if err := execReplacing(interpreter, append(argv, arguments...)); err != nil {
		return 0, err
	}
	return 0, nil
}

// pythonTool hands over to the same self-test's fake python, which itself execs
// the real interpreter for anything but the layout oracle and the watchdog.
// Every python3 child is an event: the ordering row counts them.
func pythonTool(arguments []string) (int, error) {
	interpreter, err := requireVariable("DSH_TEST_PYTHON")
	if err != nil {
		return 0, err
	}
	if err := record(eventlog.KindPython3, "", arguments); err != nil {
		return 0, err
	}
	argv := []string{interpreter, filepath.Join(repository(), consumersSelfTest), "--fake-python"}
	if err := execReplacing(interpreter, append(argv, arguments...)); err != nil {
		return 0, err
	}
	return 0, nil
}

// avmPin records the publication invocation and then becomes the fixture writer.
// The locator finds this name on PATH, so the record is the only evidence that
// the policy handed the publication to the writer at all.
func avmPin(arguments []string) (int, error) {
	writer, err := requireVariable("DSH_TEST_AVM_PIN")
	if err != nil {
		return 0, err
	}
	if err := record(eventlog.KindAVMPin, "", []string{strings.Join(arguments, " ")}); err != nil {
		return 0, err
	}
	if err := execReplacing(writer, append([]string{writer}, arguments...)); err != nil {
		return 0, err
	}
	return 0, nil
}

// bashTool records the call and becomes the host's bash with argv unchanged, so `$0`,
// `$@` and the PATH-derived `$BASH` are what the bare link gave (#333). A failed exec
// is the shell's 126 and not a violation: under confinement the onward exec is denied
// on a host whose bash is not the interpreter, and that run's evidence is the event
// written above, which a violation would fail before any claim is read.
//
// It cannot be a `#!` script: the kernel has already replaced argv[0] by the time such a
// script runs, so a script shim hands the host shell a different argv and a claim that
// compares full argv would be checking a different program.
func bashTool(arguments []string) (int, error) {
	shell, err := requireVariable("DSH_TEST_BASH")
	if err != nil {
		return 0, err
	}
	if err := record(eventlog.KindBash, "", arguments); err != nil {
		return 0, err
	}
	err = syscall.Exec(shell, os.Args, os.Environ())
	fmt.Fprintf(os.Stderr, "upgrade-tools: bash: cannot exec %s: %v\n", shell, err)
	return 126, nil
}

// recipeBuild records the adapter invocation and then runs the real adapter. It
// is how the suite observes the recipe-contract build a moved refusal would pay
// for: the fixture's go refuses to compile, so the adapter call itself is the
// floor.
func recipeBuild(arguments []string) (int, error) {
	if len(arguments) == 0 {
		return 0, fmt.Errorf("the recipe-build wrapper was given no program to run")
	}
	// The event is the caller's arguments, not the wrapper's: the wrapper is handed the
	// real script first (that is how it knows what to run), and the record is what the
	// caller asked for, which is what the Python wrapper logged as "$*".
	caller := arguments[1:]
	if err := record(eventlog.KindRecipeBuild, "", []string{strings.Join(caller, " ")}); err != nil {
		return 0, err
	}
	argv := []string{"/bin/bash"}
	if err := execReplacing("/bin/bash", append(argv, arguments...)); err != nil {
		return 0, err
	}
	return 0, nil
}
