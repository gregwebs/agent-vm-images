package goplsfixture

import (
	"os"
	"path/filepath"
	"sort"
)

// GoExecutables is the executable allowlist a real Go child needs: the pinned go,
// every one of its tools and (for a Go test process) this test binary. The Python
// suites also added their interpreter; the Go suites add the suite binary
// themselves where they build an inventory.
func GoExecutables(goRoot string) []string {
	allowed := map[string]bool{}
	add := func(path string) {
		if resolved, err := filepath.EvalSymlinks(path); err == nil {
			allowed[resolved] = true
		} else {
			allowed[path] = true
		}
	}
	add(filepath.Join(goRoot, "bin", "go"))
	toolRoot := filepath.Join(goRoot, "pkg", "tool")
	_ = filepath.WalkDir(toolRoot, func(path string, entry os.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if entry.IsDir() {
			return nil
		}
		info, infoErr := entry.Info()
		if infoErr == nil && info.Mode()&0o111 != 0 {
			add(path)
		}
		return nil
	})
	keys := make([]string, 0, len(allowed))
	for key := range allowed {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}
