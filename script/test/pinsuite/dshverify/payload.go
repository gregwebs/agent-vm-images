package dshverify

// This file is the fixture payload: the physical pnpm isolated layout the gate
// resolves, ported from the deleted script/test/fixtures/dsh/install.py.
//
// The tree mirrors a real isolated install (public root symlink, opaque virtual-store
// entry, private hoist below `.pnpm/node_modules`) because the verifier's resolution
// rules -- and their refusal when a package escapes the prefix -- are what is under
// test. The packages themselves are stubs whose entry files answer the JavaScript
// probes: this fixture controls the gate's control flow and proves the
// resolution/canonicalization rules, never that the real harness works.
//
// One porting rule: a mode's patch is applied with patched(), which fails when its
// target text is gone. Python's str.replace is silent, so a fixture whose source moved
// would quietly become a healthy payload while the case still reported a refusal.

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const (
	rootPackage      = "@deepseek-ai/dsh"
	basePackage      = "@deepseek-ai/dsh-base"
	sdkPackage       = "@deepseek-ai/dsh-sdk-minimal"
	subprocessLocal  = "@deepseek-ai/dsh-subprocess-local"
	llmPiAI          = "@deepseek-ai/dsh-llm-pi-ai"
	piAI             = "@earendil-works/pi-ai"
	genaiPackage     = "@google/genai"
	sandboxPackage   = "@deepseek-ai/dsh-sandbox-local"
	cordisPackage    = "@deepseek-ai/cordis"
	upstreamVersion  = "0.1.5-rc.3"
	fixtureDSH       = "0.0.0-fixture"
	fixturePnpm      = "11.7.0"
	ptyVersion       = "1.2.0-beta.15"
	koffiVersion     = "3.3.1"
	cordisVersion    = "4.0.2"
	piAIVersion      = "0.85.1"
	genaiVersion     = "1.52.0"
	protobufjsName   = "protobufjs"
	protobufVersion  = "7.6.6"
	nodePtyPackage   = "node-pty"
	koffiPackage     = "koffi"
	subprocessParent = "@deepseek-ai/dsh-subprocess"
)

const ptySource = `'use strict';
const {spawn} = require('node:child_process');
function spawnPty(file, args, options) {
  const child = spawn(file, args, {cwd: options.cwd, env: options.env, stdio: ['ignore', 'pipe', 'pipe']});
  let onData = () => {};
  let onExit = () => {};
  child.stdout.on('data', chunk => onData(chunk.toString()));
  child.stderr.on('data', chunk => onData(chunk.toString()));
  child.on('exit', (code, signal) => onExit({exitCode: code, signal}));
  return {onData(handler) { onData = handler; }, onExit(handler) { onExit = handler; },
    kill() { try { child.kill('SIGKILL'); } catch {} }};
}
module.exports = {spawn: spawnPty};
`

const koffiSource = `export function load(name) {
  return {func() { return () => process.pid; }, unload() {}};
}
export default {load};
`

const cordisSource = `export class Service {
  constructor(ctx, name) { this.ctx = ctx; this.name = name; ctx.services[name] = this; }
}
export class Context {
  constructor() { this.services = {}; this.logger = {warn() {}}; }
  effect(run) { return run(); }
  get subprocess() { return this.services.subprocess; }
  async plugin(Plugin) {
    const instance = new Plugin(this);
    this.services[instance.name] = instance;
    return {dispose: async () => { delete this.services[instance.name]; }};
  }
}
`

const subprocessSource = `import {Service} from '@deepseek-ai/cordis';
export class SubprocessRuntime extends Service {
  constructor(ctx) { super(ctx, 'subprocess'); }
}
export default SubprocessRuntime;
`

const subprocessLocalSource = `import {spawn} from 'node:child_process';
import {SubprocessRuntime} from '@deepseek-ai/dsh-subprocess';
export class LocalSubprocessRuntime extends SubprocessRuntime {
  spawn(spec) {
    const child = spawn(spec.argv[0], spec.argv.slice(1),
      {cwd: spec.cwd, env: {...process.env, ...(spec.env || {})}, stdio: ['ignore', 'pipe', 'pipe']});
    let out = '';
    let err = '';
    child.stdout.on('data', chunk => { out += chunk.toString(); });
    child.stderr.on('data', chunk => { err += chunk.toString(); });
    const done = new Promise((resolve, reject) => {
      child.on('error', reject);
      child.on('exit', (code, signal) => resolve({exitCode: code, signal}));
    });
    return {
      collected: {
        stdout: {readFrom: () => ({text: out, nextOffset: out.length, lossy: false})},
        stderr: {readFrom: () => ({text: err, nextOffset: err.length, lossy: false})},
      },
      done,
      terminate() { try { child.kill('SIGKILL'); } catch {} },
      async waitForExit() { await done; return true; },
    };
  }
}
export default LocalSubprocessRuntime;
`

const genaiSource = `export class GoogleGenAI {
  constructor(options) { this.options = options; }
}
`

const protobufSource = `'use strict';
class Field {
  constructor(name, id, type) { this.name = name; this.id = id; this.type = type; }
}
class Type {
  constructor(name) { this.name = name; this.fields = []; }
  add(field) { this.fields.push(field); return this; }
  encode(value) { const json = JSON.stringify(value); return {finish: () => Buffer.from(json)}; }
  decode(buffer) { return JSON.parse(buffer.toString()); }
}
module.exports = {Type, Field};
`

// member is one JSON object member. Order carries meaning for `exports`: Node
// evaluates conditional exports in the order the members appear, so a `default` that
// sorted before `node` or `import` would shadow the entry point the probe loads.
type member struct {
	Key   string
	Value any
}

// ordered is a JSON object written in the order its members were named.
type ordered []member

func (o ordered) MarshalJSON() ([]byte, error) {
	var buffer bytes.Buffer
	buffer.WriteByte('{')
	for index, entry := range o {
		if index > 0 {
			buffer.WriteByte(',')
		}
		key, err := json.Marshal(entry.Key)
		if err != nil {
			return nil, err
		}
		value, err := json.Marshal(entry.Value)
		if err != nil {
			return nil, err
		}
		buffer.Write(key)
		buffer.WriteByte(':')
		buffer.Write(value)
	}
	buffer.WriteByte('}')
	return buffer.Bytes(), nil
}

// payloadPackage is one stub package: its manifest fields and its files.
type payloadPackage struct {
	Name             string
	Version          string
	Files            map[string]string
	Type             string
	Main             string
	Exports          any
	Bin              map[string]string
	Dependencies     map[string]string
	PeerDependencies map[string]string
}

// manifest is the subset of package.json the fixture writes, in the order the ported
// fixture wrote it.
type manifest struct {
	Name             string            `json:"name"`
	Version          string            `json:"version"`
	Type             string            `json:"type,omitempty"`
	Main             string            `json:"main,omitempty"`
	Exports          any               `json:"exports,omitempty"`
	Bin              map[string]string `json:"bin,omitempty"`
	Dependencies     map[string]string `json:"dependencies,omitempty"`
	PeerDependencies map[string]string `json:"peerDependencies,omitempty"`
}

// patched applies one mode's edit and fails when the text it names is gone.
func patched(t *testing.T, source, old, replacement string) string {
	t.Helper()
	if !strings.Contains(source, old) {
		t.Fatalf("the fixture's own source no longer carries %q, so this mode would be the healthy payload", old)
	}
	return strings.ReplaceAll(source, old, replacement)
}

// payloadSpecs is the package set for one mode. Every negative the gate must reject is
// a package the real layout can plausibly ship with one thing wrong.
func payloadSpecs(t *testing.T, version, mode string) map[string]*payloadPackage {
	t.Helper()
	packages := map[string]*payloadPackage{
		cordisPackage: {
			Name: cordisPackage, Version: cordisVersion,
			Files: map[string]string{"lib/index.js": cordisSource},
			Type:  "module", Main: "lib/index.js",
		},
		subprocessParent: {
			Name: subprocessParent, Version: upstreamVersion,
			Files:        map[string]string{"lib/index.js": subprocessSource},
			Type:         "module",
			Exports:      ordered{{".", ordered{{"default", "./lib/index.js"}}}},
			Dependencies: map[string]string{cordisPackage: cordisVersion},
		},
		subprocessLocal: {
			Name: subprocessLocal, Version: upstreamVersion,
			Files: map[string]string{"lib/index.js": subprocessLocalSource},
			Type:  "module",
			Exports: ordered{{".", ordered{
				{"types", "./lib/types/index.d.ts"},
				{"default", "./lib/index.js"},
			}}},
			Dependencies: map[string]string{
				nodePtyPackage: ptyVersion, koffiPackage: koffiVersion, subprocessParent: upstreamVersion,
			},
			PeerDependencies: map[string]string{cordisPackage: cordisVersion},
		},
		nodePtyPackage: {
			Name: nodePtyPackage, Version: ptyVersion,
			Files: map[string]string{"lib/index.js": ptySource},
			Main:  "./lib/index.js",
		},
		koffiPackage: {
			Name: koffiPackage, Version: koffiVersion,
			Files: map[string]string{"index.js": koffiSource},
			Type:  "module",
			Exports: ordered{{".", ordered{
				{"import", "./index.js"},
				{"require", "./index.cjs"},
			}}},
		},
		sandboxPackage: {
			Name: sandboxPackage, Version: upstreamVersion,
			Files: map[string]string{"lib/index.js": "export const profile = 'fixture';\n"},
			Type:  "module", Main: "lib/index.js",
		},
		piAI: {
			Name: piAI, Version: piAIVersion,
			Files: map[string]string{"dist/index.js": "export const provider = 'fixture-pi-ai';\n"},
			Type:  "module",
			Exports: ordered{{".", ordered{
				{"types", "./dist/index.d.ts"},
				{"import", "./dist/index.js"},
			}}},
			Dependencies: map[string]string{genaiPackage: "^1.52.0"},
		},
		llmPiAI: {
			Name: llmPiAI, Version: upstreamVersion,
			Files:        map[string]string{"lib/index.js": "export default {};\n"},
			Type:         "module",
			Exports:      ordered{{".", ordered{{"default", "./lib/index.js"}}}},
			Dependencies: map[string]string{piAI: "^0.85.1"},
		},
		genaiPackage: {
			Name: genaiPackage, Version: genaiVersion,
			Files: map[string]string{
				"dist/node/index.mjs": genaiSource,
				"dist/index.mjs":      "export const browser = true;\n",
				"dist/web/index.mjs":  "export const web = true;\n",
			},
			Type: "module",
			Exports: ordered{{".", ordered{
				{"browser", ordered{{"import", "./dist/web/index.mjs"}}},
				{"node", ordered{
					{"types", "./dist/node/node.d.ts"},
					{"import", "./dist/node/index.mjs"},
				}},
				{"types", "./dist/genai.d.ts"},
				{"import", "./dist/index.mjs"},
				{"default", "./dist/index.mjs"},
			}}},
			Dependencies: map[string]string{protobufjsName: "^7.6.6"},
		},
		protobufjsName: {
			Name: protobufjsName, Version: protobufVersion,
			Files: map[string]string{"index.js": protobufSource},
			Main:  "index.js",
		},
		basePackage: {
			Name: basePackage, Version: upstreamVersion,
			Files: map[string]string{"lib/index.js": "export const base = true;\n"},
			Type:  "module",
			Exports: ordered{{".", ordered{
				{"default", "./lib/index.js"},
			}}},
			Dependencies: map[string]string{
				sandboxPackage: upstreamVersion, llmPiAI: upstreamVersion, subprocessLocal: upstreamVersion,
			},
			PeerDependencies: map[string]string{cordisPackage: cordisVersion},
		},
		sdkPackage: {
			Name: sdkPackage, Version: upstreamVersion,
			Files:        map[string]string{"lib/index.js": "export const sdk = true;\n"},
			Type:         "module",
			Exports:      ordered{{".", ordered{{"default", "./lib/index.js"}}}},
			Dependencies: map[string]string{sandboxPackage: upstreamVersion, subprocessLocal: upstreamVersion},
			PeerDependencies: map[string]string{
				cordisPackage: cordisVersion,
			},
		},
	}
	switch mode {
	case "healthy", "bin-wrong", "private-pnpm", "escaping-sandbox", "missing-sandbox", "missing-node-pty",
		"missing-koffi", "missing-pi-ai", "genai-missing", "genai-wrong-export", "pty-no-marker",
		"pty-exit-nonzero", "koffi-wrong-pid", "protobuf-bad-roundtrip", "subprocess-empty-output",
		"subprocess-nonzero", "subprocess-wrong-cordis":
	default:
		t.Fatalf("unknown payload mode %q", mode)
	}
	if mode == "missing-sandbox" {
		delete(packages, sandboxPackage)
	}
	if mode == "missing-node-pty" {
		delete(packages, nodePtyPackage)
	}
	if mode == "missing-koffi" {
		delete(packages, koffiPackage)
	}
	if mode == "missing-pi-ai" {
		delete(packages, piAI)
	}
	if mode == "genai-missing" {
		delete(packages, genaiPackage)
	}
	if mode == "genai-wrong-export" {
		packages[genaiPackage].Files["dist/node/index.mjs"] = "export class NotGenai {}\n"
	}
	if mode == "pty-no-marker" {
		packages[nodePtyPackage].Files["lib/index.js"] = patched(t, ptySource,
			"child.stdout.on('data', chunk => onData(chunk.toString()));", "")
	}
	if mode == "pty-exit-nonzero" {
		packages[nodePtyPackage].Files["lib/index.js"] = patched(t, ptySource,
			"onExit({exitCode: code, signal})", "onExit({exitCode: 3, signal})")
	}
	if mode == "koffi-wrong-pid" {
		packages[koffiPackage].Files["index.js"] = patched(t, koffiSource,
			"return () => process.pid;", "return () => process.pid + 1;")
	}
	if mode == "protobuf-bad-roundtrip" {
		packages[protobufjsName].Files["index.js"] = patched(t, protobufSource,
			"return JSON.parse(buffer.toString());", "return {message: 'fixture'};")
	}
	if mode == "subprocess-empty-output" {
		packages[subprocessLocal].Files["lib/index.js"] = patched(t, subprocessLocalSource,
			"child.stdout.on('data', chunk => { out += chunk.toString(); });", "")
	}
	if mode == "subprocess-nonzero" {
		packages[subprocessLocal].Files["lib/index.js"] = patched(t, subprocessLocalSource,
			"resolve({exitCode: code, signal})", "resolve({exitCode: 1, signal: null})")
	}
	if mode == "subprocess-wrong-cordis" {
		// A local subprocess runtime built on a lookalike class instead of the reviewed
		// Cordis service: the probe requires the real base class.
		packages[subprocessLocal].Files["lib/index.js"] = patched(t, subprocessLocalSource,
			"import {SubprocessRuntime} from '@deepseek-ai/dsh-subprocess';",
			`class SubprocessRuntime { constructor(ctx) { this.ctx = ctx; this.name = "subprocess"; ctx.services.subprocess = this; } }`)
	}
	return packages
}

// writePayloadPackage writes one package's manifest and files, creating directories.
func writePayloadPackage(t *testing.T, directory string, spec *payloadPackage) {
	t.Helper()
	if err := os.MkdirAll(directory, 0o755); err != nil {
		t.Fatalf("cannot create %s: %v", directory, err)
	}
	document, err := json.MarshalIndent(manifest{
		Name: spec.Name, Version: spec.Version, Type: spec.Type, Main: spec.Main,
		Exports: spec.Exports, Bin: spec.Bin,
		Dependencies: spec.Dependencies, PeerDependencies: spec.PeerDependencies,
	}, "", "  ")
	if err != nil {
		t.Fatalf("cannot encode the manifest of %s: %v", spec.Name, err)
	}
	writePayloadFile(t, filepath.Join(directory, "package.json"), string(document)+"\n", 0o644)
	for relative, content := range spec.Files {
		writePayloadFile(t, filepath.Join(directory, filepath.FromSlash(relative)), content, 0o644)
	}
}

func writePayloadFile(t *testing.T, path, content string, mode os.FileMode) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("cannot create the directory of %s: %v", path, err)
	}
	if err := os.WriteFile(path, []byte(content), mode); err != nil {
		t.Fatalf("cannot write %s: %v", path, err)
	}
}

// writePayload builds the fixture prefix. binBody is the committed Node fixture
// command: it is the authorized command target and the process seam, so it stays
// JavaScript and this suite only installs it.
func writePayload(t *testing.T, prefix, version, mode, pnpmVersion, binBody string) {
	t.Helper()
	if err := os.RemoveAll(prefix); err != nil {
		t.Fatalf("cannot clear the fixture prefix: %v", err)
	}
	nodes := filepath.Join(prefix, "node_modules")
	hoist := filepath.Join(nodes, ".pnpm", "node_modules")
	if err := os.MkdirAll(hoist, 0o755); err != nil {
		t.Fatalf("cannot create the fixture hoist: %v", err)
	}
	packages := payloadSpecs(t, version, mode)
	for name, spec := range packages {
		writePayloadPackage(t, filepath.Join(hoist, filepath.FromSlash(name)), spec)
	}
	identifier := "@deepseek-ai+dsh@" + version
	root := filepath.Join(nodes, ".pnpm", identifier, "node_modules", filepath.FromSlash(rootPackage))
	bin := map[string]string{"dsh": "lib/bin.js"}
	files := map[string]string{"lib/bin.js": binBody}
	if mode == "bin-wrong" {
		bin = map[string]string{"dsh": "lib/cli.js"}
		files["lib/cli.js"] = "#!/usr/bin/env node\n"
	}
	writePayloadPackage(t, root, &payloadPackage{
		Name: rootPackage, Version: version, Files: files,
		Bin:          bin,
		Dependencies: map[string]string{basePackage: upstreamVersion, sdkPackage: upstreamVersion},
	})
	for _, executable := range []string{"lib/bin.js", "lib/cli.js"} {
		path := filepath.Join(root, filepath.FromSlash(executable))
		if _, err := os.Stat(path); err != nil {
			continue
		}
		if err := os.Chmod(path, 0o755); err != nil {
			t.Fatalf("cannot make %s executable: %v", path, err)
		}
	}
	if err := os.MkdirAll(filepath.Join(nodes, "@deepseek-ai"), 0o755); err != nil {
		t.Fatalf("cannot create the fixture scope directory: %v", err)
	}
	if err := os.Symlink(filepath.Join("..", ".pnpm", identifier, "node_modules", filepath.FromSlash(rootPackage)),
		filepath.Join(nodes, "@deepseek-ai", "dsh")); err != nil {
		t.Fatalf("cannot link the public root: %v", err)
	}
	if mode == "private-pnpm" {
		writePayloadPackage(t, filepath.Join(nodes, "pnpm"), &payloadPackage{
			Name: "pnpm", Version: pnpmVersion, Files: map[string]string{"index.js": ""},
		})
	}
	if mode == "escaping-sandbox" {
		outside := filepath.Join(filepath.Dir(prefix), "sandbox-escape")
		target := filepath.Join(outside, "dsh-sandbox-local")
		if err := os.RemoveAll(filepath.Join(hoist, filepath.FromSlash(sandboxPackage))); err != nil {
			t.Fatalf("cannot remove the sandbox stub: %v", err)
		}
		writePayloadPackage(t, target, packages[sandboxPackage])
		if err := os.MkdirAll(outside, 0o755); err != nil {
			t.Fatalf("cannot create the escape directory: %v", err)
		}
		if err := os.Symlink(target, filepath.Join(hoist, filepath.FromSlash(sandboxPackage))); err != nil {
			t.Fatalf("cannot link the escaping sandbox: %v", err)
		}
	}
	writePayloadFile(t, filepath.Join(nodes, ".modules.yaml"), "hoistPattern:\n  - '*'\n", 0o644)
	layer, err := json.MarshalIndent(struct {
		Name           string            `json:"name"`
		Private        bool              `json:"private"`
		PackageManager string            `json:"packageManager"`
		Dependencies   map[string]string `json:"dependencies"`
	}{"agent-vm-dsh-layer", true, "pnpm@" + pnpmVersion, map[string]string{rootPackage: version}}, "", "  ")
	if err != nil {
		t.Fatalf("cannot encode the layer manifest: %v", err)
	}
	writePayloadFile(t, filepath.Join(prefix, "package.json"), string(layer)+"\n", 0o644)
	writePayloadFile(t, filepath.Join(prefix, "pnpm-workspace.yaml"), "packages: [.]\n", 0o644)
	writePayloadFile(t, filepath.Join(prefix, "pnpm-lock.yaml"), "lockfileVersion: '9.0'\n", 0o644)
	// The base identity is the three input files' digests; a fixture that wrote the
	// record from its own idea of the inputs would stop proving the reader.
	digests := ""
	for _, name := range []string{"package.json", "pnpm-lock.yaml", "pnpm-workspace.yaml"} {
		body, err := os.ReadFile(filepath.Join(prefix, name))
		if err != nil {
			t.Fatalf("cannot read the fixture input %s: %v", name, err)
		}
		sum := sha256.Sum256(body)
		digests += fmt.Sprintf("%s  %s\n", hex.EncodeToString(sum[:]), name)
	}
	writePayloadFile(t, filepath.Join(prefix, "pnpm-inputs.sha256"), digests, 0o644)
	// Modes are the payload's, not the umask's: a tree written under 0077 would fail
	// the access audit for a reason no case is about.
	err = filepath.WalkDir(prefix, func(path string, entry os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.Type()&os.ModeSymlink != 0 {
			return nil
		}
		if entry.IsDir() {
			return os.Chmod(path, 0o755)
		}
		if entry.Name() == "bin.js" || entry.Name() == "cli.js" {
			return os.Chmod(path, 0o755)
		}
		return os.Chmod(path, 0o644)
	})
	if err != nil {
		t.Fatalf("cannot set the fixture payload modes: %v", err)
	}
}

// mutatePackageManager points a staged layer manifest at a disagreeing packageManager,
// as the deleted script/test/dsh-verify-mutate-manager.py did: the image layer asserts
// packageManager equals the base pin, so the disagreement has to fail the real gate
// rather than a rewritten copy of it.
func mutatePackageManager(t *testing.T, path string) {
	t.Helper()
	body, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("cannot read %s: %v", path, err)
	}
	var document map[string]any
	if err := json.Unmarshal(body, &document); err != nil {
		t.Fatalf("the staged layer manifest is not JSON: %v", err)
	}
	document["packageManager"] = "pnpm@11.6.0"
	mutated, err := json.MarshalIndent(document, "", "  ")
	if err != nil {
		t.Fatalf("cannot encode the mutated layer manifest: %v", err)
	}
	if err := os.WriteFile(path, append(mutated, '\n'), 0o644); err != nil {
		t.Fatalf("cannot write %s: %v", path, err)
	}
}
