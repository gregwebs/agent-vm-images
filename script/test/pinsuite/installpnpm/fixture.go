// Package installpnpm is the black-box suite for the base image's pnpm
// bootstrap, ported from the deleted script/test/install-pnpm.py (#211).
//
// Every case stages a copy of images/pnpm, builds an archive of members the
// reviewed pin authenticates, and drives images/install-pnpm.sh through its
// pnpm-bootstrap --fixture-archive ABSOLUTE_PATH seam. No case imports a
// production package: the helper is the composed recipe-contract binary the
// build would mount.
package installpnpm

import (
	"archive/tar"
	"bytes"
	"encoding/json"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"

	"github.com/gregwebs/agent-vm-images/script/test/pinsuite/harness"
)

// pinDocument is the reviewed pin shape. Map order does not matter to the
// reader, but a struct keeps the seven fields from drifting.
type pinDocument struct {
	Version        string `json:"version"`
	URL            string `json:"url"`
	Integrity      string `json:"integrity"`
	SHA512         string `json:"sha512"`
	BundleSHA256   string `json:"bundleSha256"`
	UpstreamTag    string `json:"upstreamTag"`
	UpstreamCommit string `json:"upstreamCommit"`
}

// contractDirectory builds the native composed helper once and returns its
// private composed directory. The private copy is taken under the publication
// lock, like every other suite that executes the helper.
func contractDirectory(r harness.Reporter) string {
	r.Helper()
	root := harness.Repository(r)
	destination := harness.PrivateContext(r, "installpnpm")
	command := exec.Command("bash", filepath.Join(root, "script", "build", "recipe-contract.sh"),
		"--native", "--copy-to", destination)
	command.Dir = root
	var stdout, stderr bytes.Buffer
	command.Stdout, command.Stderr = &stdout, &stderr
	if err := command.Run(); err != nil {
		r.Fatalf("cannot build the native recipe-contract helper: %v\n%s\n%s",
			err, stdout.String(), stderr.String())
	}
	lines := strings.Split(strings.TrimRight(stdout.String(), "\n"), "\n")
	path := strings.TrimSpace(lines[len(lines)-1])
	if !filepath.IsAbs(path) {
		r.Fatalf("the helper build printed %q, which is not an absolute directory", path)
	}
	return path
}

// readPin reads a pin document from path.
func readPin(r harness.Reporter, path string) pinDocument {
	r.Helper()
	var pin pinDocument
	if err := json.Unmarshal(harness.ReadFile(r, path), &pin); err != nil {
		r.Fatalf("cannot decode %s: %v", path, err)
	}
	return pin
}

// writePin writes a pin document with the field set the bootstrap validates.
func writePin(r harness.Reporter, path string, pin pinDocument) {
	r.Helper()
	body, err := json.Marshal(pin)
	if err != nil {
		r.Fatalf("cannot encode %s: %v", path, err)
	}
	harness.WriteFile(r, path, body)
}

// archiveMembers renders the fixture archive for one case. The member names are
// sorted so a case's bytes do not depend on map iteration.
func archiveMembers(r harness.Reporter, files map[string][]byte, caseName string) []byte {
	r.Helper()
	names := make([]string, 0, len(files))
	for name := range files {
		names = append(names, name)
	}
	sort.Strings(names)
	members := make([]harness.Member, 0, len(names)+1)
	for _, name := range names {
		members = append(members, harness.Member{Name: name, Body: files[name], Mode: 0o644})
	}
	if caseName == "unsafe-link" {
		members = append(members, harness.Member{
			Name: "package/link", Typeflag: tar.TypeSymlink, Linkname: "/tmp",
		})
	}
	return harness.TarGz(r, members)
}
