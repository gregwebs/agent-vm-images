package main

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/gregwebs/agent-vm-images/script/test/pinsuite/dshupgrade/eventlog"
	"github.com/gregwebs/agent-vm-images/script/test/pinsuite/dshupgrade/orderedjson"
)

// managerValue is one package-manager call: what it was asked, where, and the
// variables that shape a resolution's policy. The environment is filtered to the
// reviewed settings rather than recorded whole, because the pnpm_config_* a case
// drops are the point of the ambient-environment rule.
type managerValue struct {
	Args []string          `json:"args"`
	Cwd  string            `json:"cwd"`
	Env  map[string]string `json:"env"`
}

// manager is the authorized package manager: the version checks, the four seam
// modes the signal rows pause in, and the lockfile-only resolution.
//
// It records its call before it behaves, so a manager killed mid-resolution still
// has its line; and the resolution is the fixture graph edited in Python's dict
// order, because the published lockfile is that graph's bytes.
func manager(arguments []string) (int, error) {
	mode := os.Getenv("DSH_TEST_MODE")
	fakeCase := os.Getenv("AVM_FAKE_CASE")
	cwd, err := os.Getwd()
	if err != nil {
		return 0, fmt.Errorf("cannot read the working directory: %v", err)
	}
	role, err := managerRole(arguments, mode, fakeCase)
	if err != nil {
		return 0, err
	}
	if err := record(eventlog.KindPNPM, role, managerValue{Args: arguments, Cwd: cwd, Env: managerEnv()}); err != nil {
		return 0, err
	}
	switch {
	case mode == "pause-manager":
		// The row waits for this marker and then TERMs the upgrade: the marker is
		// written before the sleep, so the row never races the manager's start.
		if err := writeJSON(os.Getenv("DSH_TEST_READY"), map[string]int{"pid": os.Getpid()}); err != nil {
			return 0, err
		}
		time.Sleep(120 * time.Second)
		return 0, nil
	case fakeCase == "manager-orphan" && contains(arguments, "--version"):
		// A manager that exits normally leaving a descendant in its group. The
		// writer keeps the group (its leader is reaped and the group is not empty),
		// so a transaction-owned signal must still end it.
		descendant, err := startDetachedSleep()
		if err != nil {
			return 0, err
		}
		path := os.Getenv("DSH_TEST_DESCENDANT")
		if path == "" {
			return 0, fmt.Errorf("DSH_TEST_DESCENDANT is unset: the orphan's descendant has nowhere to be named")
		}
		handle, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
		if err != nil {
			return 0, fmt.Errorf("cannot record the descendant: %v", err)
		}
		if _, err := fmt.Fprintf(handle, "%d\n", descendant); err != nil {
			return 0, fmt.Errorf("cannot record the descendant: %v", err)
		}
		if err := handle.Close(); err != nil {
			return 0, fmt.Errorf("cannot record the descendant: %v", err)
		}
		fmt.Println("11.11.0")
		return 0, nil
	case fakeCase == "nested-ignore-hard" && contains(arguments, "--version"):
		nested, err := nestedManager()
		if err != nil {
			return 0, err
		}
		if nested {
			// The nested manager ignores TERM and blocks: the composed helper must
			// finish its own TERM-to-KILL escalation before the outer lifecycle
			// gives up, so the row can see which grace it was given.
			signal.Ignore(syscall.SIGTERM)
			if err := os.WriteFile(os.Getenv("DSH_TEST_NESTED_READY"), []byte(fmt.Sprint(os.Getpid())), 0o644); err != nil {
				return 0, fmt.Errorf("cannot write the nested marker: %v", err)
			}
			time.Sleep(120 * time.Second)
			return 0, nil
		}
	case mode == "manager-term-error":
		// A manager that fails when its group is signalled: the writer's child
		// returns an auth error while the owner is deciding, and that error must
		// not become the run's status. The marker is the row's witness that this
		// handler ran before the group was killed; the delay is the handler's own
		// work, not the suite's timer.
		signals := make(chan os.Signal, 1)
		signal.Notify(signals, syscall.SIGTERM)
		go func() {
			<-signals
			time.Sleep(100 * time.Millisecond)
			if marker := os.Getenv("DSH_TEST_TERM_MARKER"); marker != "" {
				_ = os.WriteFile(marker, []byte(fmt.Sprint(os.Getpid())), 0o644)
			}
			fmt.Fprintln(os.Stderr, "auth failure")
			os.Exit(1)
		}()
		if err := writeJSON(os.Getenv("DSH_TEST_READY"), map[string]int{"pid": os.Getpid()}); err != nil {
			return 0, err
		}
		time.Sleep(120 * time.Second)
		return 0, nil
	}
	if contains(arguments, "--version") {
		if mode == "manager12" {
			fmt.Println("12.0.0")
		} else {
			fmt.Println("11.11.0")
		}
		return 0, nil
	}
	return resolve(arguments, mode)
}

// managerRole is the classification the manager acted on. It is decided before
// the call is recorded and before it behaves, so the line says what the persona
// understood the call to be.
func managerRole(arguments []string, mode, fakeCase string) (eventlog.Role, error) {
	switch {
	case mode == "pause-manager":
		return eventlog.RolePause, nil
	case mode == "manager-term-error":
		return eventlog.RoleTermError, nil
	case fakeCase == "manager-orphan" && contains(arguments, "--version"):
		return eventlog.RoleOrphan, nil
	case fakeCase == "nested-ignore-hard" && contains(arguments, "--version"):
		nested, err := nestedManager()
		if err != nil {
			return "", err
		}
		if nested {
			return eventlog.RoleNestedHold, nil
		}
		return eventlog.RoleVersion, nil
	case contains(arguments, "--version"):
		return eventlog.RoleVersion, nil
	case len(arguments) >= 3 && arguments[0] == "install" && arguments[1] == "--lockfile-only":
		return eventlog.RoleResolve, nil
	default:
		return "", fmt.Errorf("the manager was called with neither --version nor a lockfile-only install: %v", arguments)
	}
}

// managerEnv is the reviewed part of the manager's environment.
func managerEnv() map[string]string {
	kept := map[string]string{}
	for _, entry := range os.Environ() {
		name, value, found := strings.Cut(entry, "=")
		if !found {
			continue
		}
		if strings.HasPrefix(name, "PNPM_CONFIG_") || strings.HasPrefix(name, "XDG_") ||
			name == "HOME" || name == "TMPDIR" {
			kept[name] = value
		}
	}
	return kept
}

// resolve is the lockfile-only resolution: the fixture graph re-pinned to the
// manifest's selection, the staged workspace's overrides honoured, the mode's own
// edit applied, and the graph written as the lockfile.
func resolve(arguments []string, mode string) (int, error) {
	if len(arguments) < 3 || arguments[0] != "install" || arguments[1] != "--lockfile-only" ||
		arguments[2] != "--no-frozen-lockfile" {
		return 0, fmt.Errorf("the manager's install is not the reviewed shape: %v", arguments)
	}
	// The reviewed flags, each of which is a policy the resolution must run under.
	for _, flag := range []string{
		"--config.minimum-release-age=1440", "--config.minimum-release-age-strict=true",
		"--config.minimum-release-age-ignore-missing-time=false", "--config.trust-policy=no-downgrade",
		"--ignore-scripts", "--ignore-pnpmfile", "--pm-on-fail=error", "--config.update-notifier=false",
		"--registry=https://registry.npmjs.org/", "--package-import-method=copy", "--store-dir",
	} {
		if !contains(arguments, flag) {
			return 0, fmt.Errorf("the resolution is missing the reviewed flag %s: %v", flag, arguments)
		}
	}
	if value := os.Getenv("PNPM_CONFIG_MINIMUM_RELEASE_AGE"); value != "1440" {
		return 0, fmt.Errorf("PNPM_CONFIG_MINIMUM_RELEASE_AGE is %q, want 1440", value)
	}
	if value := os.Getenv("PNPM_CONFIG_TRUST_POLICY"); value != "no-downgrade" {
		return 0, fmt.Errorf("PNPM_CONFIG_TRUST_POLICY is %q, want no-downgrade", value)
	}
	graph, err := fixtureGraph()
	if err != nil {
		return 0, err
	}
	version, err := manifestSelection()
	if err != nil {
		return 0, err
	}
	if err := repinSelection(graph, version); err != nil {
		return 0, err
	}
	workspace, err := stagedWorkspace()
	if err != nil {
		return 0, err
	}
	// No resolution is seeded with the committed lock: the manifest and the
	// reviewed workspace are its only inputs (ADR 0003, amended by #134).
	if _, err := os.Stat("pnpm-lock.yaml"); err == nil {
		return 0, fmt.Errorf("resolution seeded with the committed lock")
	}
	_, hasOverrides := workspace.Get("overrides")
	tentative := !hasOverrides
	if tentative {
		graph.Delete("overrides")
	} else {
		overrides, _ := workspace.Get("overrides")
		graph.Set("overrides", overrides)
		overridesObject, err := orderedjson.ObjectValue(overrides, "the staged workspace's overrides")
		if err != nil {
			return 0, err
		}
		if err := honourOverrides(graph, overridesObject); err != nil {
			return 0, err
		}
	}
	family := "@deepseek-ai/cordis-plugin-timer"
	switch mode {
	case "changed-map", "final-drift", "node-modules":
		if tentative {
			// The tentative resolution selects the newer timer; the reviewed map
			// decides it, and the staged resolution below is the one that honours
			// that map.
			if err := renameInGraph(graph, family+"@1.1.4", family+"@1.1.5"); err != nil {
				return 0, err
			}
			if err := setEdge(graph, "@deepseek-ai/dsh@"+version, family, "1.1.5"); err != nil {
				return 0, err
			}
			if err := setEdge(graph, "declarations@1.0.0", family, "1.1.5"); err != nil {
				return 0, err
			}
		}
	}
	if mode == "final-drift" && !tentative {
		// The published graph's declared requirement drifts from the independent
		// requirements even though it still resolves to the reviewed instance.
		if err := setPeer(graph, "declarations@1.0.0", family, "^1.1.5"); err != nil {
			return 0, err
		}
	}
	if mode == "family-drift" && !tentative {
		// The published graph resolves a family the unchanged reviewed map pins to
		// another version: the pin is honoured or the graph is not publishable.
		if err := renameInGraph(graph, family+"@1.1.4", family+"@1.1.5"); err != nil {
			return 0, err
		}
		if err := setEdge(graph, "@deepseek-ai/dsh@"+version, family, "1.1.5"); err != nil {
			return 0, err
		}
		if err := setEdge(graph, "declarations@1.0.0", family, "1.1.5"); err != nil {
			return 0, err
		}
	}
	if mode == "conflict" {
		if err := setPeer(graph, "declarations@1.0.0", "@deepseek-ai/cordis", "4.0.3"); err != nil {
			return 0, err
		}
	}
	if mode == "repin" && tentative {
		// The tentative resolution selects a newer timer beside the 1.1.4 the
		// reviewed map pins. Both satisfy every declaration, so only the reviewed
		// value can decide: this is the legitimate no-op re-pin of an unchanged map.
		if err := copyKey(graph, "packages", family+"@1.1.4", family+"@1.1.5"); err != nil {
			return 0, err
		}
		if err := copyKey(graph, "snapshots", family+"@1.1.4", family+"@1.1.5"); err != nil {
			return 0, err
		}
		if err := setEdge(graph, "@deepseek-ai/dsh@"+version, family, "1.1.5"); err != nil {
			return 0, err
		}
	}
	if mode == "ambiguous" && tentative {
		// Two selections that satisfy every declaration while the reviewed 1.1.4 is
		// not one of them: no graph fact and no reviewed value can decide, so
		// derivation stops instead of choosing a version.
		if err := renameInGraph(graph, family+"@1.1.4", family+"@1.1.5"); err != nil {
			return 0, err
		}
		if err := copyKey(graph, "packages", family+"@1.1.5", family+"@1.1.6"); err != nil {
			return 0, err
		}
		if err := copyKey(graph, "snapshots", family+"@1.1.5", family+"@1.1.6"); err != nil {
			return 0, err
		}
		if err := replaceEdges(graph, family, "1.1.4", "1.1.5"); err != nil {
			return 0, err
		}
		if err := setEdge(graph, "@deepseek-ai/dsh@"+version, family, "1.1.6"); err != nil {
			return 0, err
		}
	}
	// What the registry did since review. It applies to every resolution, because
	// both resolve from the manifest and neither is seeded with the old lock.
	switch os.Getenv("DSH_TEST_UPSTREAM") {
	case "deprecated-retained":
		if err := setField(graph, "packages", "leaf@1.0.0", "deprecated", orderedjson.Value("fixture upstream notice")); err != nil {
			return 0, err
		}
	case "deprecated-dropped":
		if err := renameInGraph(graph, "leaf@1.0.0", "leaf@1.0.1"); err != nil {
			return 0, err
		}
		if err := setEdge(graph, "@deepseek-ai/dsh@"+version, "leaf", "1.0.1"); err != nil {
			return 0, err
		}
	}
	if !tentative {
		switch mode {
		case "integrity":
			if err := deleteNested(graph, "packages", "leaf@1.0.0", "resolution", "integrity"); err != nil {
				return 0, err
			}
		case "sandbox":
			if err := deleteInGraph(graph, "@deepseek-ai/dsh-sandbox-local@1.0.0"); err != nil {
				return 0, err
			}
			if err := deleteEdge(graph, "@deepseek-ai/dsh@"+version, "@deepseek-ai/dsh-sandbox-local"); err != nil {
				return 0, err
			}
		case "effective-peer":
			if err := setEdge(graph, "declarations@1.0.0", "@deepseek-ai/cordis", "4.0.3"); err != nil {
				return 0, err
			}
		case "orphan":
			packageEntry := orderedjson.New()
			resolution := orderedjson.New()
			resolution.Set("integrity", orderedjson.Value("sha512-AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA=="))
			packageEntry.Set("resolution", resolution)
			graphField, err := objectField(graph, "packages")
			if err != nil {
				return 0, err
			}
			graphField.Set("orphan@1.0.0", packageEntry)
		}
	}
	if err := os.WriteFile("pnpm-lock.yaml", append(orderedjson.Indent2(graph), '\n'), 0o644); err != nil {
		return 0, fmt.Errorf("cannot write the resolved lockfile: %v", err)
	}
	if mode == "node-modules" {
		// A resolution that installs a tree must be refused before the gate sees it.
		if err := os.Mkdir("node_modules", 0o755); err != nil {
			return 0, fmt.Errorf("cannot install the tree the mode asks for: %v", err)
		}
	}
	return 0, nil
}

// honourOverrides applies the staged overrides: one instance per pinned family.
//
// A `parent>child` override fixes the parent's own edge, and because the reviewed
// value is the family's unique selection every other consumer of it resolves to
// the same instance. A graph that still carries a second instance of a pinned
// family has not honoured the map.
func honourOverrides(graph, overrides *orderedjson.Object) error {
	for _, selector := range overrides.Keys() {
		pinnedValue, _ := overrides.Get(selector)
		pinned, isString := pinnedValue.(string)
		if !isString {
			return fmt.Errorf("the override for %s is %s, not a version", selector, orderedjson.Kind(pinnedValue))
		}
		family := selector
		if at := strings.LastIndex(selector, ">"); at >= 0 {
			family = selector[at+1:]
		}
		packages, err := objectField(graph, "packages")
		if err != nil {
			return err
		}
		var instances []string
		for _, key := range packages.Keys() {
			if name, _ := familyKey(key); name == family {
				instances = append(instances, key)
			}
		}
		if len(instances) == 0 {
			continue
		}
		honoured := false
		for _, key := range instances {
			if _, version := familyKey(key); version == pinned {
				honoured = true
			}
		}
		if !honoured {
			for _, field := range []string{"packages", "snapshots"} {
				entries, err := objectField(graph, field)
				if err != nil {
					return err
				}
				first := ""
				for _, key := range entries.Keys() {
					if name, _ := familyKey(key); name == family {
						first = key
						break
					}
				}
				if first == "" {
					return fmt.Errorf("the %s field has no instance of %s to re-pin", field, family)
				}
				if err := entries.Rename(first, family+"@"+pinned); err != nil {
					return err
				}
			}
		}
		for _, field := range []string{"packages", "snapshots"} {
			entries, err := objectField(graph, field)
			if err != nil {
				return err
			}
			for _, key := range entries.Keys() {
				name, version := familyKey(key)
				if name == family && version != pinned {
					entries.Delete(key)
				}
			}
		}
		snapshots, err := objectField(graph, "snapshots")
		if err != nil {
			return err
		}
		for _, key := range snapshots.Keys() {
			value, _ := snapshots.Get(key)
			snapshot, err := orderedjson.ObjectValue(value, "snapshot "+key)
			if err != nil {
				return err
			}
			for _, section := range []string{"dependencies", "optionalDependencies"} {
				edgesValue, hasSection := snapshot.Get(section)
				if !hasSection || edgesValue == nil {
					continue
				}
				edges, err := orderedjson.ObjectValue(edgesValue, "snapshot "+key+"."+section)
				if err != nil {
					return err
				}
				edge, hasEdge := edges.Get(family)
				if !hasEdge {
					continue
				}
				current, isString := edge.(string)
				if !isString {
					return fmt.Errorf("snapshot %s.%s.%s is %s, not a version", key, section, family, orderedjson.Kind(edge))
				}
				if !strings.HasPrefix(current, pinned+"(") {
					edges.Set(family, orderedjson.Value(pinned))
				}
			}
		}
	}
	return nil
}

// familyKey is (family, version) of an archive or snapshot key, ignoring its peer
// context: `@deepseek-ai/cordis@4.0.2(x@1.0.0)` is the 4.0.2 instance of that
// family.
func familyKey(key string) (string, string) {
	if at := strings.Index(key, "("); at >= 0 {
		key = key[:at]
	}
	at := strings.LastIndex(key, "@")
	if at <= 0 {
		return key, ""
	}
	return key[:at], key[at+1:]
}

// fixtureGraph reads the graph the case staged.
func fixtureGraph() (*orderedjson.Object, error) {
	path := os.Getenv("DSH_TEST_GRAPH")
	if path == "" {
		return nil, fmt.Errorf("DSH_TEST_GRAPH is unset")
	}
	body, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("cannot read the fixture graph: %v", err)
	}
	value, err := orderedjson.Decode(body)
	if err != nil {
		return nil, fmt.Errorf("the fixture graph is not JSON: %v", err)
	}
	return orderedjson.ObjectValue(value, "the fixture graph")
}

// manifestSelection is the dsh version the staged manifest asks for.
func manifestSelection() (string, error) {
	body, err := os.ReadFile("package.json")
	if err != nil {
		return "", fmt.Errorf("cannot read the staged manifest: %v", err)
	}
	var manifest struct {
		Dependencies map[string]any `json:"dependencies"`
	}
	if err := json.Unmarshal(body, &manifest); err != nil {
		return "", fmt.Errorf("the staged manifest is not JSON: %v", err)
	}
	selection, found := manifest.Dependencies["@deepseek-ai/dsh"]
	if !found {
		return "", fmt.Errorf("the staged manifest does not depend on @deepseek-ai/dsh")
	}
	version, isString := selection.(string)
	if !isString {
		return "", fmt.Errorf("the staged manifest's selection is %T, not a version", selection)
	}
	return version, nil
}

// repinSelection rewrites the importer and the dsh package and snapshot keys to
// the manifest's selection.
func repinSelection(graph *orderedjson.Object, version string) error {
	importers, err := objectField(graph, "importers")
	if err != nil {
		return err
	}
	dotValue, found := importers.Get(".")
	if !found {
		return fmt.Errorf("the fixture graph has no `.` importer")
	}
	dot, err := orderedjson.ObjectValue(dotValue, "the `.` importer")
	if err != nil {
		return err
	}
	dependencies, err := objectField(dot, "dependencies")
	if err != nil {
		return err
	}
	selectionValue, found := dependencies.Get("@deepseek-ai/dsh")
	if !found {
		return fmt.Errorf("the `.` importer does not depend on @deepseek-ai/dsh")
	}
	selection, err := orderedjson.ObjectValue(selectionValue, "the importer's dsh entry")
	if err != nil {
		return err
	}
	specifierValue, _ := selection.Get("specifier")
	old, isString := specifierValue.(string)
	if !isString {
		return fmt.Errorf("the importer's dsh specifier is %s, not a version", orderedjson.Kind(specifierValue))
	}
	updated := orderedjson.New()
	updated.Set("specifier", orderedjson.Value(version))
	updated.Set("version", orderedjson.Value(version))
	dependencies.Set("@deepseek-ai/dsh", updated)
	return renameInGraph(graph, "@deepseek-ai/dsh@"+old, "@deepseek-ai/dsh@"+version)
}

// stagedWorkspace is the reviewed workspace map, read through the composed
// helper's own parser: the grammar has one owner, and the fixture asks it.
func stagedWorkspace() (*orderedjson.Object, error) {
	context := os.Getenv("AGENT_VM_CONTRACT_DIR")
	if context == "" {
		return nil, fmt.Errorf("AGENT_VM_CONTRACT_DIR is unset: the staged workspace has no parser to read it")
	}
	output, err := exec.Command(filepath.Join(context, "recipe-contract"), "pnpm-yaml", "pnpm-workspace.yaml").Output()
	if err != nil {
		return nil, fmt.Errorf("cannot read the staged workspace: %v", err)
	}
	value, err := orderedjson.Decode(output)
	if err != nil {
		return nil, fmt.Errorf("the staged workspace is not JSON: %v", err)
	}
	return orderedjson.ObjectValue(value, "the staged workspace")
}

// objectField is one member that must be an object.
func objectField(object *orderedjson.Object, key string) (*orderedjson.Object, error) {
	value, found := object.Get(key)
	if !found {
		return nil, fmt.Errorf("the fixture graph has no %q member", key)
	}
	return orderedjson.ObjectValue(value, "the graph's "+key)
}

// renameInGraph is `graph[field][to] = graph[field].pop(from)` for the two keyed
// fields, in order. A key that is not there is a fixture defect: the graph the
// case staged has a shape every mode relies on.
func renameInGraph(graph *orderedjson.Object, from, to string) error {
	for _, field := range []string{"packages", "snapshots"} {
		entries, err := objectField(graph, field)
		if err != nil {
			return err
		}
		if err := entries.Rename(from, to); err != nil {
			return fmt.Errorf("%s: %v", field, err)
		}
	}
	return nil
}

// setEdge writes one snapshot's dependency edge.
func setEdge(graph *orderedjson.Object, snapshotKey, family, version string) error {
	snapshots, err := objectField(graph, "snapshots")
	if err != nil {
		return err
	}
	value, found := snapshots.Get(snapshotKey)
	if !found {
		return fmt.Errorf("the fixture graph has no snapshot %q", snapshotKey)
	}
	snapshot, err := orderedjson.ObjectValue(value, "snapshot "+snapshotKey)
	if err != nil {
		return err
	}
	dependenciesValue, found := snapshot.Get("dependencies")
	if !found {
		return fmt.Errorf("snapshot %q has no dependencies", snapshotKey)
	}
	dependencies, err := orderedjson.ObjectValue(dependenciesValue, "snapshot "+snapshotKey+".dependencies")
	if err != nil {
		return err
	}
	dependencies.Set(family, orderedjson.Value(version))
	return nil
}

// setPeer writes one package's peer requirement.
func setPeer(graph *orderedjson.Object, packageKey, family, requirement string) error {
	packages, err := objectField(graph, "packages")
	if err != nil {
		return err
	}
	value, found := packages.Get(packageKey)
	if !found {
		return fmt.Errorf("the fixture graph has no package %q", packageKey)
	}
	entry, err := orderedjson.ObjectValue(value, "package "+packageKey)
	if err != nil {
		return err
	}
	peersValue, found := entry.Get("peerDependencies")
	if !found {
		return fmt.Errorf("package %q has no peerDependencies", packageKey)
	}
	peers, err := orderedjson.ObjectValue(peersValue, "package "+packageKey+".peerDependencies")
	if err != nil {
		return err
	}
	peers.Set(family, orderedjson.Value(requirement))
	return nil
}

// setField writes one member of one package.
func setField(graph *orderedjson.Object, field, key, member string, value orderedjson.Value) error {
	entries, err := objectField(graph, field)
	if err != nil {
		return err
	}
	entryValue, found := entries.Get(key)
	if !found {
		return fmt.Errorf("the fixture graph has no %s entry %q", field, key)
	}
	entry, err := orderedjson.ObjectValue(entryValue, field+" "+key)
	if err != nil {
		return err
	}
	entry.Set(member, value)
	return nil
}

// copyKey is `graph[field][to] = graph[field][from]`, keeping the source.
func copyKey(graph *orderedjson.Object, field, from, to string) error {
	entries, err := objectField(graph, field)
	if err != nil {
		return err
	}
	value, found := entries.Get(from)
	if !found {
		return fmt.Errorf("the fixture graph has no %s entry %q", field, from)
	}
	entries.Set(to, value)
	return nil
}

// deleteInGraph removes one key from both keyed fields, as the sandbox fault does.
func deleteInGraph(graph *orderedjson.Object, key string) error {
	for _, field := range []string{"packages", "snapshots"} {
		entries, err := objectField(graph, field)
		if err != nil {
			return err
		}
		if !entries.Delete(key) {
			return fmt.Errorf("the fixture graph has no %s entry %q to remove", field, key)
		}
	}
	return nil
}

// deleteNested removes one member of one package, as the integrity fault does.
func deleteNested(graph *orderedjson.Object, field, key string, path ...string) error {
	entries, err := objectField(graph, field)
	if err != nil {
		return err
	}
	value, found := entries.Get(key)
	if !found {
		return fmt.Errorf("the fixture graph has no %s entry %q", field, key)
	}
	current, err := orderedjson.ObjectValue(value, field+" "+key)
	if err != nil {
		return err
	}
	for _, member := range path[:len(path)-1] {
		next, found := current.Get(member)
		if !found {
			return fmt.Errorf("%s %s has no %q member", field, key, member)
		}
		current, err = orderedjson.ObjectValue(next, field+" "+key+"."+member)
		if err != nil {
			return err
		}
	}
	if !current.Delete(path[len(path)-1]) {
		return fmt.Errorf("%s %s.%s does not have %q to remove", field, key, strings.Join(path[:len(path)-1], "."), path[len(path)-1])
	}
	return nil
}

// deleteEdge removes one snapshot dependency edge.
func deleteEdge(graph *orderedjson.Object, snapshotKey, family string) error {
	snapshots, err := objectField(graph, "snapshots")
	if err != nil {
		return err
	}
	value, found := snapshots.Get(snapshotKey)
	if !found {
		return fmt.Errorf("the fixture graph has no snapshot %q", snapshotKey)
	}
	snapshot, err := orderedjson.ObjectValue(value, "snapshot "+snapshotKey)
	if err != nil {
		return err
	}
	dependenciesValue, found := snapshot.Get("dependencies")
	if !found {
		return fmt.Errorf("snapshot %q has no dependencies", snapshotKey)
	}
	dependencies, err := orderedjson.ObjectValue(dependenciesValue, "snapshot "+snapshotKey+".dependencies")
	if err != nil {
		return err
	}
	if !dependencies.Delete(family) {
		return fmt.Errorf("snapshot %q does not depend on %q", snapshotKey, family)
	}
	return nil
}

// replaceEdges rewrites every snapshot's edge on one family from one version to
// another, leaving an edge that already names something else alone.
func replaceEdges(graph *orderedjson.Object, family, from, to string) error {
	snapshots, err := objectField(graph, "snapshots")
	if err != nil {
		return err
	}
	for _, key := range snapshots.Keys() {
		value, _ := snapshots.Get(key)
		snapshot, err := orderedjson.ObjectValue(value, "snapshot "+key)
		if err != nil {
			return err
		}
		edgesValue, found := snapshot.Get("dependencies")
		if !found || edgesValue == nil {
			continue
		}
		edges, err := orderedjson.ObjectValue(edgesValue, "snapshot "+key+".dependencies")
		if err != nil {
			return err
		}
		edge, found := edges.Get(family)
		if !found {
			continue
		}
		if current, isString := edge.(string); isString && current == from {
			edges.Set(family, orderedjson.Value(to))
		}
	}
	return nil
}

// nestedManager reports whether this manager was started by the composed helper
// rather than by the writer. `recipe-contract dsh-prepare-lock` runs its manager
// in a group of its own, so a signal has to reach it through that helper's
// escalation.
func nestedManager() (bool, error) {
	output, err := exec.Command("/bin/ps", "-p", fmt.Sprint(os.Getppid()), "-o", "comm=").Output()
	if err != nil {
		// A process that has already gone has no name; that is not a fixture
		// failure, it is "not the nested case".
		return false, nil
	}
	return strings.Contains(string(output), "recipe-contract"), nil
}

// startDetachedSleep starts a child in this manager's own process group, with no
// stdio, and returns its pid. It stays in the group on purpose: the case's
// subject is that a transaction-owned signal ends the group, not only its leader.
func startDetachedSleep() (int, error) {
	null, err := os.OpenFile(os.DevNull, os.O_RDWR, 0)
	if err != nil {
		return 0, fmt.Errorf("cannot open %s: %v", os.DevNull, err)
	}
	defer func() { _ = null.Close() }()
	command := exec.Command("/bin/sleep", "300")
	command.Stdin, command.Stdout, command.Stderr = null, null, null
	if err := command.Start(); err != nil {
		return 0, fmt.Errorf("cannot start the descendant: %v", err)
	}
	return command.Process.Pid, nil
}

// writeJSON writes one small JSON fixture file.
func writeJSON(path string, value any) error {
	if path == "" {
		return fmt.Errorf("a seam marker was asked for without a path")
	}
	body, err := json.Marshal(value)
	if err != nil {
		return err
	}
	if err := os.WriteFile(path, body, 0o644); err != nil {
		return fmt.Errorf("cannot write %s: %v", path, err)
	}
	return nil
}

// contains reports whether a whole argv element equals one of the values. It is
// element equality, never a substring search: `--store-dir=/x` is not `--store-dir`.
func contains(arguments []string, value string) bool {
	for _, argument := range arguments {
		if argument == value {
			return true
		}
	}
	return false
}
