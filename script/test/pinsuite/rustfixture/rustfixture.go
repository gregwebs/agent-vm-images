// Package rustfixture builds the signed synthetic Rust distribution the Rust
// maintenance suite drives the writer over. It is stdlib plus the pinsuite
// harness primitives; the Python fixture stays for the other Rust suite until
// that suite is ported.
package rustfixture

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"archive/tar"

	"github.com/gregwebs/agent-vm-images/script/test/pinsuite/harness"
)

const (
	Channel       = "9.9.9"
	Date          = "2026-01-02"
	RustupVersion = "1.28.2"
	RustVersion   = Channel + " (000000000 2026-01-01)"
)

var (
	Hosts    = map[string]string{"amd64": "x86_64-unknown-linux-gnu", "arm64": "aarch64-unknown-linux-gnu"}
	Musl     = map[string]string{"amd64": "x86_64-unknown-linux-musl", "arm64": "aarch64-unknown-linux-musl"}
	Windows  = map[string]string{"amd64": "x86_64-pc-windows-gnu", "arm64": "aarch64-pc-windows-gnu"}
	Machines = map[string]int{"amd64": 62, "arm64": 183}
	Stems    = map[string]string{
		"cargo": "cargo", "clippy-preview": "clippy", "rust-std": "rust-std",
		"rustc": "rustc", "rustfmt-preview": "rustfmt",
	}
	Executables = map[string][]string{
		"cargo":           {"bin/cargo"},
		"clippy-preview":  {"bin/cargo-clippy", "bin/clippy-driver"},
		"rustc":           {"bin/rustc"},
		"rustfmt-preview": {"bin/cargo-fmt", "bin/rustfmt"},
	}
	components         = []string{"rustc", "rust-std", "cargo", "rust-docs"}
	extraExtensions    = []string{"rust-src"}
	referencedPackages = []string{"cargo", "clippy-preview", "rust", "rust-docs", "rust-mingw", "rust-src", "rust-std", "rustc", "rustfmt-preview"}
	architectures      = []string{"amd64", "arm64"}
)

type Dist struct {
	Root        string
	Files       map[string][]byte
	Key         string
	Fingerprint string
	Gnupg       string
	Home        string
}

func sha256Hex(raw []byte) string {
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

func elfHeader(machine int) []byte {
	header := []byte{0x7f, 'E', 'L', 'F', 2, 1, 1}
	header = append(header, make([]byte, 9)...)
	header = append(header, 2, 0)
	header = append(header, byte(machine), byte(machine>>8), 0, 0, 0, 0)
	return header
}

func selection(arch string) [][2]string {
	host, musl := Hosts[arch], Musl[arch]
	return [][2]string{
		{"cargo", host}, {"clippy-preview", host}, {"rust-std", host},
		{"rust-std", musl}, {"rustc", host}, {"rustfmt-preview", host},
	}
}

func archiveName(arch, pkg, target string) string {
	return Stems[pkg] + "-" + Channel + "-" + target + ".tar.xz"
}

func componentName(pkg, target string) string {
	if pkg == "rust-std" {
		return "rust-std-" + target
	}
	return pkg
}

func payloadDirectives(arch, pkg, target string, nonce []byte) ([][2][]byte, []string) {
	if pkg == "rust-std" {
		rel := "lib/rustlib/" + target + "/lib/libstd-00000000.rlib"
		rel2 := "lib/rustlib/" + target + "/lib/libcore-00000000.rlib"
		return [][2][]byte{
			{[]byte(rel), []byte("rlib-fixture")},
			{[]byte(rel2), []byte("core")},
		}, []string{"file:" + rel, "file:" + rel2}
	}
	var payload [][2][]byte
	var directives []string
	for _, rel := range Executables[pkg] {
		payload = append(payload, [2][]byte{[]byte(rel), elfHeader(Machines[arch])})
		directives = append(directives, "file:"+rel)
	}
	lib := "lib/lib" + Stems[pkg] + "-00000000.so"
	body := append([]byte("shared"), nonce...)
	payload = append(payload, [2][]byte{[]byte(lib), body})
	directives = append(directives, "file:"+lib)
	return payload, directives
}

func buildArchive(r harness.Reporter, arch, pkg, target string, nonce []byte) []byte {
	prefix := strings.TrimSuffix(archiveName(arch, pkg, target), ".tar.xz")
	component := componentName(pkg, target)
	payload, directives := payloadDirectives(arch, pkg, target, nonce)
	members := []harness.Member{
		{Name: prefix, Typeflag: tar.TypeDir, Mode: 0o755},
		{Name: prefix + "/rust-installer-version", Body: []byte("3\n"), Mode: 0o644},
		{Name: prefix + "/components", Body: []byte(component + "\n"), Mode: 0o644},
		{Name: prefix + "/" + component + "/manifest.in", Body: []byte(strings.Join(directives, "\n") + "\n"), Mode: 0o644},
	}
	for _, entry := range payload {
		mode := int64(0o644)
		if strings.HasPrefix(string(entry[0]), "bin/") {
			mode = 0o755
		}
		members = append(members, harness.Member{
			Name: prefix + "/" + component + "/" + string(entry[0]),
			Body: entry[1], Mode: mode,
		})
	}
	return harness.TarXZ(r, members)
}

func manifestText(hashes map[[3]string][2]string) string {
	var lines []string
	add := func(line string) { lines = append(lines, line) }
	add("manifest-version = \"2\"")
	add("date = \"" + Date + "\"")
	add("")
	add("[profiles]")
	add("minimal = [\"rustc\", \"cargo\", \"rust-std\", \"rust-mingw\"]")
	add("")
	add("[renames.clippy]")
	add("to = \"clippy-preview\"")
	add("")
	add("[renames.rustfmt]")
	add("to = \"rustfmt-preview\"")
	add("")
	for _, pkg := range referencedPackages {
		add("[pkg." + pkg + "]")
		add("version = \"" + RustVersion + "\"")
		add("")
	}
	for _, arch := range architectures {
		host := Hosts[arch]
		hashesEntry := hashes[[3]string{arch, "rust", host}]
		gz, xz := hashesEntry[0], hashesEntry[1]
		add("[pkg.rust.target." + host + "]")
		add("available = true")
		add("url = \"https://static.rust-lang.org/dist/" + Date + "/rust-" + Channel + "-" + host + ".tar.gz\"")
		add("hash = \"" + gz + "\"")
		add("xz_url = \"https://static.rust-lang.org/dist/" + Date + "/rust-" + Channel + "-" + host + ".tar.xz\"")
		add("xz_hash = \"" + xz + "\"")
		add("")
		for _, component := range components {
			add("[[pkg.rust.target." + host + ".components]]")
			add("pkg = \"" + component + "\"")
			add("target = \"" + host + "\"")
			add("")
		}
		for _, extension := range extraExtensions {
			add("[[pkg.rust.target." + host + ".extensions]]")
			add("pkg = \"" + extension + "\"")
			add("target = \"*\"")
			add("")
		}
		for _, extension := range [][2]string{{"rust-std", Musl[arch]}, {"clippy-preview", host}, {"rustfmt-preview", host}, {"rust-mingw", Windows[arch]}} {
			add("[[pkg.rust.target." + host + ".extensions]]")
			add("pkg = \"" + extension[0] + "\"")
			add("target = \"" + extension[1] + "\"")
			add("")
		}
	}
	for _, pair := range [][2]interface{}{{"rust-docs", Hosts}, {"rust-mingw", Windows}} {
		pkg := pair[0].(string)
		hosts := pair[1].(map[string]string)
		for _, arch := range architectures {
			add("[pkg." + pkg + ".target." + hosts[arch] + "]")
			add("available = false")
			add("")
		}
	}
	add("[pkg.rust-src.target.\"*\"]")
	add("available = false")
	add("")
	for _, arch := range architectures {
		for _, sel := range selection(arch) {
			pkg, target := sel[0], sel[1]
			hashesEntry := hashes[[3]string{arch, pkg, target}]
			gz, xz := hashesEntry[0], hashesEntry[1]
			add("[pkg." + pkg + ".target." + target + "]")
			add("available = true")
			add("url = \"https://static.rust-lang.org/dist/" + Date + "/" + Stems[pkg] + "-" + Channel + "-" + target + ".tar.gz\"")
			add("hash = \"" + gz + "\"")
			add("xz_url = \"https://static.rust-lang.org/dist/" + Date + "/" + Stems[pkg] + "-" + Channel + "-" + target + ".tar.xz\"")
			add("xz_hash = \"" + xz + "\"")
			add("")
		}
	}
	return strings.Join(lines, "\n") + "\n"
}

func urlOfArchive(pkg, target string) string {
	return "https://static.rust-lang.org/dist/" + Date + "/" + Stems[pkg] + "-" + Channel + "-" + target + ".tar.xz"
}

func signBytes(r harness.Reporter, signer *harness.Signer, payload []byte, directory, name string) []byte {
	r.Helper()
	if err := os.MkdirAll(directory, 0o755); err != nil {
		r.Fatalf("cannot create %s: %v", directory, err)
	}
	path := filepath.Join(directory, name)
	if err := os.WriteFile(path, payload, 0o644); err != nil {
		r.Fatalf("cannot write %s: %v", path, err)
	}
	signer.SignDetached(r, path)
	signature, err := os.ReadFile(path + ".sig")
	if err != nil {
		r.Fatalf("cannot read the signature for %s: %v", path, err)
	}
	_ = os.Remove(path + ".sig")
	return signature
}

func generate(r harness.Reporter, dist *Dist, signer *harness.Signer, destination string, nonce []byte) *Dist {
	r.Helper()
	hashes := map[[3]string][2]string{}
	for _, arch := range architectures {
		for _, sel := range selection(arch) {
			pkg, target := sel[0], sel[1]
			raw := buildArchive(r, arch, pkg, target, nonce)
			url := "https://static.rust-lang.org/dist/" + Date + "/" + Stems[pkg] + "-" + Channel + "-" + target + ".tar.xz"
			dist.Files[url] = raw
			gz := sha256Hex(append(append([]byte{}, raw...), []byte(".gz")...))
			xz := sha256Hex(raw)
			hashes[[3]string{arch, pkg, target}] = [2]string{gz, xz}
		}
		host := Hosts[arch]
		rustRaw := append([]byte("rust-payload"), nonce...)
		dist.Files["https://static.rust-lang.org/dist/"+Date+"/rust-"+Channel+"-"+host+".tar.xz"] = rustRaw
		gz := sha256Hex(append(append([]byte{}, rustRaw...), []byte(".gz")...))
		xz := sha256Hex(rustRaw)
		hashes[[3]string{arch, "rust", host}] = [2]string{gz, xz}
	}
	manifest := []byte(manifestText(hashes))
	upstream := filepath.Join(destination, "upstream")
	manifestPath := filepath.Join(upstream, "channel-rust-"+Channel+".toml")
	harness.WriteFile(r, manifestPath, manifest)
	dist.Files["https://static.rust-lang.org/dist/channel-rust-"+Channel+".toml"] = manifest
	dist.Files["https://static.rust-lang.org/dist/channel-rust-"+Channel+".toml.sha256"] = []byte(sha256Hex(manifest) + "  channel-rust-" + Channel + ".toml\n")
	dist.Files["https://static.rust-lang.org/dist/channel-rust-"+Channel+".toml.asc"] = signBytes(r, signer, manifest, upstream, "manifest.toml")
	for _, arch := range architectures {
		bootstrap := append(elfHeader(Machines[arch]), []byte("bootstrap")...)
		url := "https://static.rust-lang.org/rustup/archive/" + RustupVersion + "/" + Hosts[arch] + "/rustup-init"
		dist.Files[url] = bootstrap
		dist.Files[url+".sha256"] = []byte(sha256Hex(bootstrap) + " *./rustup-init\n")
		for _, sel := range selection(arch) {
			pkg, target := sel[0], sel[1]
			archive := dist.Files[urlOfArchive(pkg, target)]
			signature := signBytes(r, signer, archive, upstream, arch+"-"+pkg+"-"+target+".tar.xz")
			dist.Files[urlOfArchive(pkg, target)+".asc"] = signature
		}
	}
	return dist
}

// Build generates a signed fixture distribution under root and writes its public key there.
func Build(r harness.Reporter, root string) *Dist {
	r.Helper()
	if err := os.MkdirAll(root, 0o755); err != nil {
		r.Fatalf("cannot create %s: %v", root, err)
	}
	keyDir := harness.TempDir(r, "rfk.")
	home := filepath.Join(keyDir, "home")
	if err := os.MkdirAll(home, 0o755); err != nil {
		r.Fatalf("cannot create %s: %v", home, err)
	}
	signerHome := filepath.Join(keyDir, "gnupg")
	signer := harness.NewSigner(r, signerHome)
	keyPath := filepath.Join(root, "fixture-key.asc")
	if err := os.WriteFile(keyPath, []byte(signer.Export(r)), 0o644); err != nil {
		r.Fatalf("cannot write %s: %v", keyPath, err)
	}
	dist := &Dist{
		Root: root, Files: map[string][]byte{}, Key: keyPath,
		Fingerprint: signer.Fingerprint, Gnupg: signerHome, Home: home,
	}
	return generate(r, dist, signer, root, nil)
}

// Respawn builds a later upstream build of the same channel under the same key.
func Respawn(r harness.Reporter, source *Dist, destination, nonce string) *Dist {
	r.Helper()
	if err := os.MkdirAll(destination, 0o755); err != nil {
		r.Fatalf("cannot create %s: %v", destination, err)
	}
	home := filepath.Join(destination, "home")
	if err := os.MkdirAll(home, 0o755); err != nil {
		r.Fatalf("cannot create %s: %v", home, err)
	}
	signer := &harness.Signer{Home: source.Gnupg, Fingerprint: source.Fingerprint}
	dist := &Dist{
		Root: destination, Files: map[string][]byte{}, Key: source.Key,
		Fingerprint: source.Fingerprint, Gnupg: source.Gnupg, Home: home,
	}
	generate(r, dist, signer, destination, []byte(nonce))
	for _, arch := range architectures {
		url := "https://static.rust-lang.org/rustup/archive/" + RustupVersion + "/" + Hosts[arch] + "/rustup-init"
		dist.Files[url] = source.Files[url]
		dist.Files[url+".sha256"] = source.Files[url+".sha256"]
	}
	return dist
}

type savedDist struct {
	Key         string            `json:"key"`
	Fingerprint string            `json:"fingerprint"`
	Gnupg       string            `json:"gnupg"`
	Home        string            `json:"home"`
	Files       map[string]string `json:"files"`
}

func Save(r harness.Reporter, destination string, dist *Dist) {
	r.Helper()
	files := map[string]string{}
	for url, raw := range dist.Files {
		files[url] = base64.StdEncoding.EncodeToString(raw)
	}
	body, err := json.Marshal(savedDist{
		Key: dist.Key, Fingerprint: dist.Fingerprint, Gnupg: dist.Gnupg, Home: dist.Home, Files: files,
	})
	if err != nil {
		r.Fatalf("cannot encode dist.json: %v", err)
	}
	if err := os.WriteFile(filepath.Join(destination, "dist.json"), body, 0o644); err != nil {
		r.Fatalf("cannot write dist.json: %v", err)
	}
}

func Load(r harness.Reporter, destination string) *Dist {
	r.Helper()
	raw, err := os.ReadFile(filepath.Join(destination, "dist.json"))
	if err != nil {
		r.Fatalf("cannot read dist.json: %v", err)
	}
	var stored savedDist
	if err := json.Unmarshal(raw, &stored); err != nil {
		r.Fatalf("cannot decode dist.json: %v", err)
	}
	files := map[string][]byte{}
	urls := make([]string, 0, len(stored.Files))
	for url := range stored.Files {
		urls = append(urls, url)
	}
	sort.Strings(urls)
	for _, url := range urls {
		decoded, err := base64.StdEncoding.DecodeString(stored.Files[url])
		if err != nil {
			r.Fatalf("cannot decode fixture %s: %v", url, err)
		}
		files[url] = decoded
	}
	return &Dist{Root: destination, Files: files, Key: stored.Key, Fingerprint: stored.Fingerprint, Gnupg: stored.Gnupg, Home: stored.Home}
}

var _ = fmt.Sprint
