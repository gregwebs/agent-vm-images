// Command npmstub is the upgrades fixture's fake npm. An invocation it does not
// model appends one line to STUB_VIOLATIONS and exits non-zero.
package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/gregwebs/agent-vm-images/script/test/pinsuite/orderedjson"
)

func appendFile(envName, line string) {
	path := os.Getenv(envName)
	if path == "" {
		return
	}
	handle, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o644)
	if err != nil {
		fmt.Fprintln(os.Stderr, err.Error())
		os.Exit(1)
	}
	defer func() { _ = handle.Close() }()
	_, _ = handle.WriteString(line + "\n")
}

func violate(message string) {
	appendFile("STUB_VIOLATIONS", message)
	fmt.Fprintln(os.Stderr, message)
	os.Exit(1)
}

func npm404(display string) {
	fmt.Fprintln(os.Stderr, "npm error code E404")
	fmt.Fprintln(os.Stderr, "npm error 404 Not Found - GET https://registry.npmjs.org/"+display+" - Not found")
	fmt.Fprintln(os.Stderr, "npm error 404  '"+display+"@*' is not in this registry.")
	os.Exit(1)
}

func readRegistry() (orderedjson.Value, error) {
	raw, err := os.ReadFile(os.Getenv("STUB_REGISTRY"))
	if err != nil {
		return nil, err
	}
	return orderedjson.Decode(raw)
}

func packageObject(value orderedjson.Value, pkg string) orderedjson.Value {
	root, err := orderedjson.ObjectValue(value, "registry")
	if err != nil {
		violate("stub npm: registry is not an object: " + err.Error())
	}
	packagesValue, ok := root.Get("packages")
	if !ok {
		npm404(pkg)
	}
	packages, err := orderedjson.ObjectValue(packagesValue, "packages")
	if err != nil {
		violate("stub npm: packages is not an object: " + err.Error())
	}
	pkgValue, ok := packages.Get(pkg)
	if !ok {
		npm404(pkg)
	}
	return pkgValue
}

func view(args []string) int {
	if os.Getenv("STUB_VIEW_FAIL") == "1" {
		fmt.Fprintln(os.Stderr, "npm error network request to the registry failed")
		return 1
	}
	if len(args) >= 5 && args[1] == "dist-tags" && args[2] == "versions" && args[3] == "time" && args[4] == "--json" {
		pkg := args[0]
		value, err := readRegistry()
		if err != nil {
			violate("stub npm: " + err.Error())
		}
		pkgObj, err := orderedjson.ObjectValue(packageObject(value, pkg), "package")
		if err != nil {
			violate("stub npm: package is not an object: " + err.Error())
		}
		out := orderedjson.New()
		for _, key := range []string{"dist-tags", "versions", "time"} {
			if member, ok := pkgObj.Get(key); ok {
				out.Set(key, member)
			} else {
				out.Set(key, nil)
			}
		}
		fmt.Println(string(orderedjson.Compact(out)))
		return 0
	}
	if len(args) >= 2 && args[1] == "dist.integrity" {
		spec := args[0]
		index := strings.LastIndex(spec, "@")
		if index < 0 {
			npm404(spec)
		}
		pkg, ver := spec[:index], spec[index+1:]
		value, err := readRegistry()
		if err != nil {
			violate("stub npm: " + err.Error())
		}
		pkgObj, err := orderedjson.ObjectValue(packageObject(value, pkg), "package")
		if err != nil {
			violate("stub npm: package is not an object: " + err.Error())
		}
		found := false
		if versionsValue, ok := pkgObj.Get("versions"); ok {
			switch typed := versionsValue.(type) {
			case []orderedjson.Value:
				for _, entry := range typed {
					if text, ok := entry.(string); ok && text == ver {
						found = true
					}
				}
			case string:
				found = strings.Contains(typed, ver)
			}
		}
		if !found {
			npm404(pkg + "@" + ver)
		}
		if integrityValue, ok := pkgObj.Get("integrity"); ok {
			if integrityObj, err := orderedjson.ObjectValue(integrityValue, "integrity"); err == nil {
				if digest, ok := integrityObj.Get(ver); ok {
					if text, ok := digest.(string); ok {
						fmt.Println(text)
					}
				}
			}
		}
		return 0
	}
	violate("stub npm: unhandled view form: " + strings.Join(args, " "))
	return 1
}

func install() int {
	seed := os.Getenv("STUB_SEED_LOCK")
	lock := "package-lock.json"
	if seed != "" {
		if _, err := os.Stat(lock); os.IsNotExist(err) {
			body, err := os.ReadFile(seed)
			if err != nil {
				violate("stub npm: cannot read the seed lock: " + err.Error())
			}
			if err := os.WriteFile("package-lock.json", body, 0o644); err != nil {
				violate("stub npm: " + err.Error())
			}
		}
	}
	if _, err := os.Stat(lock); err != nil {
		fmt.Fprintln(os.Stderr, "stub npm: no package-lock.json to update")
		return 4
	}
	filter := os.Getenv("STUB_INSTALL_JQ")
	if filter == "" {
		filter = "."
	}
	if filter != "." {
		violate("stub npm: unhandled install filter: " + filter)
	}
	return 0
}

func main() {
	name := filepath.Base(os.Args[0])
	if name != "npm" {
		violate("stub npm: unexpected tool: " + name)
	}
	args := os.Args[1:]
	appendFile("STUB_LOG", strings.Join(args, " "))
	if len(args) == 0 {
		violate("stub npm: unhandled invocation: ")
	}
	switch args[0] {
	case "view":
		os.Exit(view(args[1:]))
	case "install":
		os.Exit(install())
	default:
		violate("stub npm: unhandled invocation: " + strings.Join(args, " "))
	}
}
