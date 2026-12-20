// Command testtools is the multi-call fixture binary for the layerbuild pin
// suite. Copies and symlinks of it model docker, egress-runner, git, tee,
// dpkg, curl, tar, unzip and roc; the role is the executable's base name.
package main

import (
	"fmt"
	"hash/crc32"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
)

func main() {
	role := filepath.Base(os.Args[0])
	args := os.Args[1:]
	var status int
	switch role {
	case "docker":
		status = dockerRole(args)
	case "testtools-egress", "egress-runner":
		status = egressRole(args)
	case "git":
		status = gitRole(args)
	case "tee":
		status = teeRole(args)
	case "dpkg":
		fmt.Println("amd64")
		status = 0
	case "curl":
		status = curlRole(args)
	case "unzip":
		status = urlTraceRole("unzip", args)
	case "tar":
		status = tarRole(args)
	case "roc":
		status = rocRole(args)
	default:
		fmt.Fprintf(os.Stderr, "testtools: unknown role %q\n", role)
		status = 127
	}
	os.Exit(status)
}

func fail(format string, values ...any) int {
	fmt.Fprintf(os.Stderr, format+"\n", values...)
	return 1
}

func must(err error) {
	if err != nil {
		fmt.Fprintf(os.Stderr, "testtools: %v\n", err)
		os.Exit(1)
	}
}

func appendLine(path, line string) error {
	file, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	if _, err := file.WriteString(line); err != nil {
		_ = file.Close()
		return err
	}
	return file.Close()
}

func writeFile(path, body string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	return os.WriteFile(path, []byte(body), 0o644)
}

func executableDir() string {
	executable, err := os.Executable()
	if err != nil {
		fmt.Fprintf(os.Stderr, "testtools: cannot locate executable: %v\n", err)
		os.Exit(1)
	}
	if resolved, err := filepath.EvalSymlinks(executable); err == nil {
		executable = resolved
	}
	return filepath.Dir(executable)
}

func argAfter(flag string, args []string) string {
	previous := ""
	for _, argument := range args {
		if previous == flag {
			return argument
		}
		previous = argument
	}
	return ""
}

func lastArg(args []string) string {
	if len(args) == 0 {
		return ""
	}
	return args[len(args)-1]
}

func ident(input string) string {
	number, err := strconv.ParseUint(input, 10, 64)
	if err != nil {
		number = uint64(crc32.ChecksumIEEE([]byte(input)))
	}
	return fmt.Sprintf("sha256:%064x", number)
}

func dockerRole(args []string) int {
	mode := os.Getenv("FAKE_DOCKER_MODE")
	if mode == "" {
		mode = "healthy"
	}
	state := os.Getenv("FAKE_DOCKER_STATE")
	if state == "" {
		return fail("FAKE_DOCKER_STATE must be set")
	}
	must(os.MkdirAll(state, 0o755))
	must(appendLine(filepath.Join(state, "argv.log"), strings.Join(args, " ")+"\n"))
	if len(args) == 0 {
		return 0
	}
	labelFile := func(reference string) string {
		return filepath.Join(state, "labels."+strings.ReplaceAll(reference, "/", "_"))
	}
	daemonPlatform := os.Getenv("FAKE_DAEMON_PLATFORM")
	if daemonPlatform == "" {
		daemonPlatform = "linux/amd64"
	}
	switch args[0] {
	case "--version":
		fmt.Println("Docker version 99.9.9, build fake")
	case "version":
		fmt.Println(daemonPlatform)
	case "context":
		fmt.Println("fake-builder")
	case "buildx":
		fmt.Print("Driver: docker\nBuildKit version: v0.0.0-fake\n")
	case "pull":
		must(writeFile(filepath.Join(state, "pulled"), argAfter("--platform", args)+" "+lastArg(args)+"\n"))
		if mode == "evidence-conflict" || mode == "durations-conflict" {
			target := "evidence.txt"
			if mode == "durations-conflict" {
				target = "durations.txt"
			}
			evid := os.Getenv("FAKE_DOCKER_EVID")
			if evid == "" {
				return fail("FAKE_DOCKER_EVID must be set for %s", mode)
			}
			conflict := filepath.Join(evid, target)
			_ = os.Remove(conflict)
			must(os.MkdirAll(conflict, 0o755))
		}
		fmt.Println("fake: pulled")
	case "build":
		must(writeFile(filepath.Join(state, "build-argv"), strings.Join(args, " ")+"\n"))
		tag := argAfter("-t", args)
		if tag == "" {
			return fail("fake docker: no -t")
		}
		if mode == "build-sleeps" {
			must(writeFile(filepath.Join(state, "build-started"), "started\n"))
			time.Sleep(time.Second)
		}
		if mode == "build-fails" {
			fmt.Fprintln(os.Stderr, "ERROR: failed to solve: fake build failure")
			return 1
		}
		platform := argAfter("--platform", args)
		if mode == "wrong-platform" {
			if platform == "linux/arm64" {
				platform = "linux/amd64"
			} else {
				platform = "linux/arm64"
			}
		}
		must(writeFile(filepath.Join(state, "tag-id."+tag), ident(tag)+"\n"))
		must(writeFile(filepath.Join(state, "tag-platform."+tag), platform+"\n"))
		if mode == "labels-missing" {
			must(writeFile(labelFile(tag), "{}\n"))
		} else if labels := os.Getenv("FAKE_IMAGE_LABELS"); labels != "" {
			if body, err := os.ReadFile(labels); err == nil {
				must(writeFile(labelFile(tag), string(body)))
			}
		}
		fmt.Println("fake: built")
	case "image":
		if len(args) < 2 {
			return 0
		}
		target := lastArg(args)
		switch args[1] {
		case "rm":
			if mode == "cleanup-fails" {
				fmt.Fprintf(os.Stderr, "Error response from daemon: cannot remove %s: permission denied\n", target)
				return 1
			}
			idPath := filepath.Join(state, "tag-id."+target)
			if _, err := os.Stat(idPath); err == nil {
				_ = os.Remove(idPath)
				_ = os.Remove(filepath.Join(state, "tag-platform."+target))
				fmt.Printf("Untagged: %s\n", target)
				return 0
			}
			fmt.Fprintf(os.Stderr, "Error response from daemon: No such image: %s\n", target)
			return 1
		case "inspect":
			idPath := filepath.Join(state, "tag-id."+target)
			if mode == "image-inspect-fails" {
				if _, err := os.Stat(idPath); err == nil {
					fmt.Println("garbage")
					return 0
				}
			}
			var id, platform string
			if body, err := os.ReadFile(idPath); err == nil {
				id = strings.TrimRight(string(body), "\r\n")
				platformBody, _ := os.ReadFile(filepath.Join(state, "tag-platform."+target))
				platform = strings.TrimRight(string(platformBody), "\r\n")
			} else if target == os.Getenv("FAKE_PARENT") && target != "" {
				id = ident("4242")
				platform = daemonPlatform
			} else {
				fmt.Fprintf(os.Stderr, "Error response from daemon: No such image: %s\n", target)
				return 1
			}
			osName, architecture := platform, platform
			if index := strings.Index(platform, "/"); index >= 0 {
				osName, architecture = platform[:index], platform[index+1:]
			}
			labels := "{}\n"
			if body, err := os.ReadFile(labelFile(target)); err == nil {
				labels = string(body)
			}
			labels = strings.TrimSpace(labels)
			fmt.Printf("[{\"Id\":\"%s\",\"RepoDigests\":[\"%s\"],\"Os\":\"%s\",\"Architecture\":\"%s\",\"Size\":12345,\"Config\":{\"Labels\":%s}}]\n",
				id, target, osName, architecture, labels)
		}
	}
	return 0
}

func egressRole(args []string) int {
	if len(args) > 0 && args[0] == "--print-owned-files" {
		mode := os.Getenv("FAKE_EGRESS_MODE")
		if mode == "owned-files-fails" {
			return fail("fake egress runner: cannot list owned files")
		}
		if mode == "owned-files-creates-cleanup-dir" {
			evid := os.Getenv("FAKE_DOCKER_EVID")
			if evid == "" {
				return fail("FAKE_DOCKER_EVID must be set for %s", mode)
			}
			conflict := filepath.Join(evid, "cleanup.txt")
			_ = os.Remove(conflict)
			must(os.MkdirAll(conflict, 0o755))
		}
		realRunner := os.Getenv("LAYERBUILD_REAL_EGRESS_RUNNER")
		if realRunner == "" {
			return fail("LAYERBUILD_REAL_EGRESS_RUNNER must be set")
		}
		command := exec.Command("bash", realRunner, "--print-owned-files")
		command.Stdout = os.Stdout
		command.Stderr = os.Stderr
		err := command.Run()
		if err == nil {
			return 0
		}
		if exit, ok := err.(*exec.ExitError); ok {
			return exit.ExitCode()
		}
		return fail("egress-owned-files: %v", err)
	}
	state := os.Getenv("FAKE_DOCKER_STATE")
	if state == "" {
		return fail("FAKE_DOCKER_STATE must be set")
	}
	if err := os.MkdirAll(state, 0o755); err != nil {
		return fail("cannot create state: %v", err)
	}
	joined := strings.Join(args, " ")
	must(appendLine(filepath.Join(state, "egress-argv.log"), joined+"\n"))
	must(appendLine(filepath.Join(state, "argv.log"), "egress-runner "+joined+"\n"))
	mode := os.Getenv("FAKE_EGRESS_MODE")
	switch mode {
	case "egress-fails":
		return 1
	case "egress-hangs":
		signals := make(chan os.Signal, 1)
		signal.Notify(signals, syscall.SIGTERM)
		go func() {
			<-signals
			_ = os.WriteFile(filepath.Join(state, "egress-finalized"), []byte("finalized\n"), 0o644)
			os.Exit(0)
		}()
		time.Sleep(60 * time.Second)
		return 0
	case "egress-ignores-term":
		signal.Ignore(syscall.SIGTERM)
		time.Sleep(60 * time.Second)
		return 0
	}
	return 0
}

func gitRole(args []string) int {
	mode := os.Getenv("FAKE_GIT_MODE")
	if len(args) > 0 {
		if mode == "no-commit" {
			switch args[0] {
			case "rev-parse":
				fmt.Fprintln(os.Stderr, "shim: rev-parse refused")
				return 1
			case "status":
				return 0
			}
		}
		if mode == "no-status" && args[0] == "status" {
			fmt.Fprintln(os.Stderr, "shim: status refused")
			return 1
		}
	}
	realGit := os.Getenv("LAYERBUILD_REAL_GIT")
	if realGit == "" {
		return fail("LAYERBUILD_REAL_GIT must be set")
	}
	if err := syscall.Exec(realGit, append([]string{realGit}, args...), os.Environ()); err != nil {
		return fail("cannot exec real git: %v", err)
	}
	return 127
}

func matchesCleanupLog(path string) bool {
	base := filepath.Base(path)
	return strings.HasPrefix(base, "cleanup-") && strings.HasSuffix(base, ".log")
}

func teeRole(args []string) int {
	appendMode := false
	var files []string
	for _, argument := range args {
		if argument == "-a" {
			appendMode = true
			continue
		}
		if strings.HasPrefix(argument, "-") {
			continue
		}
		files = append(files, argument)
	}
	mode := os.Getenv("FAKE_TEE_MODE")
	last := ""
	if len(files) > 0 {
		last = files[len(files)-1]
	}
	if mode == "gate" && last != "" && matchesCleanupLog(last) {
		if err := os.WriteFile(last+".gate-entered", nil, 0o644); err != nil {
			return fail("cannot announce the gate: %v", err)
		}
		release := os.Getenv("SELFTEST_CLEANUP_GATE_RELEASE")
		if release == "" {
			return fail("SELFTEST_CLEANUP_GATE_RELEASE must be set")
		}
		for {
			if _, err := os.Stat(release); err == nil {
				break
			}
			time.Sleep(50 * time.Millisecond)
		}
	}
	writers := []io.Writer{os.Stdout}
	var handles []*os.File
	for _, path := range files {
		flags := os.O_CREATE | os.O_WRONLY
		if appendMode {
			flags |= os.O_APPEND
		} else {
			flags |= os.O_TRUNC
		}
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			return fail("cannot create %s: %v", path, err)
		}
		handle, err := os.OpenFile(path, flags, 0o644)
		if err != nil {
			return fail("cannot open %s: %v", path, err)
		}
		handles = append(handles, handle)
		writers = append(writers, handle)
	}
	_, copyErr := io.Copy(io.MultiWriter(writers...), os.Stdin)
	for _, handle := range handles {
		_ = handle.Close()
	}
	if copyErr != nil {
		return 1
	}
	if mode == "lost-cleanup" && last != "" && matchesCleanupLog(last) {
		return 1
	}
	return 0
}

func urlTraceRole(role string, args []string) int {
	trace := os.Getenv("INSTALLER_TRACE")
	if trace != "" {
		must(appendLine(trace, role+" "+strings.Join(args, " ")+"\n"))
	}
	return 0
}

func curlRole(args []string) int {
	exeDir := executableDir()
	if _, err := os.Stat(filepath.Join(exeDir, "data", "archive.tar.gz")); err == nil {
		target := ""
		for index := 0; index < len(args); index++ {
			if args[index] == "-o" && index+1 < len(args) {
				target = args[index+1]
				index++
			}
		}
		if target == "" {
			return fail("archive curl: no -o target")
		}
		body, err := os.ReadFile(filepath.Join(exeDir, "data", "archive.tar.gz"))
		if err != nil {
			return fail("archive curl: %v", err)
		}
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			return fail("archive curl: %v", err)
		}
		if err := os.WriteFile(target, body, 0o644); err != nil {
			return fail("archive curl: %v", err)
		}
		return 0
	}
	trace := os.Getenv("INSTALLER_TRACE")
	if trace != "" {
		must(appendLine(trace, "curl "+strings.Join(args, " ")+"\n"))
	}
	target := ""
	for index := 0; index < len(args); index++ {
		if args[index] == "-o" && index+1 < len(args) {
			target = args[index+1]
			index++
		}
	}
	if os.Getenv("FAKE_CURL_MODE") == "404" {
		fmt.Fprintln(os.Stderr, "curl: (22) The requested URL returned error: 404")
		return 22
	}
	if target != "" {
		must(writeFile(target, "not the pinned bytes"))
	}
	return 0
}

func shellGlob(pattern, text string) bool {
	// Byte-level match with * matching any bytes including '/', and ? one byte,
	// matching the shell's case glob and GNU tar --exclude.
	memo := make(map[[2]int]bool)
	known := make(map[[2]int]bool)
	var match func(pi, ti int) bool
	match = func(pi, ti int) bool {
		key := [2]int{pi, ti}
		if known[key] {
			return memo[key]
		}
		var result bool
		switch {
		case pi == len(pattern):
			result = ti == len(text)
		case pattern[pi] == '*':
			result = match(pi+1, ti) || (ti < len(text) && match(pi, ti+1))
		case pattern[pi] == '?':
			result = ti < len(text) && match(pi+1, ti+1)
		default:
			result = ti < len(text) && pattern[pi] == text[ti] && match(pi+1, ti+1)
		}
		known[key] = true
		memo[key] = result
		return result
	}
	return match(0, 0)
}

func tarRole(args []string) int {
	exeDir := executableDir()
	if _, err := os.Stat(filepath.Join(exeDir, "data", "listing")); err != nil {
		return urlTraceRole("tar", args)
	}
	dataDir := filepath.Join(exeDir, "data")
	tracePath := filepath.Join(dataDir, "trace")
	must(appendLine(tracePath, "tar "+strings.Join(args, " ")+"\n"))
	padded := " " + strings.Join(args, " ") + " "
	if strings.Contains(padded, " -x") {
		must(appendLine(tracePath, "extract\n"))
		fmt.Fprintln(os.Stderr, "tar model: extraction reached in a refusal control")
		return 1
	}
	pattern := ""
	for _, option := range strings.Fields(os.Getenv("TAR_OPTIONS")) {
		if strings.HasPrefix(option, "--exclude=") {
			pattern = strings.TrimPrefix(option, "--exclude=")
		} else {
			must(appendLine(tracePath, "unmodelled TAR_OPTIONS token: "+option+"\n"))
		}
	}
	body, err := os.ReadFile(filepath.Join(dataDir, "listing"))
	if err != nil {
		return fail("tar model: %v", err)
	}
	for _, line := range strings.Split(string(body), "\n") {
		if line == "" {
			continue
		}
		if pattern != "" {
			last := line
			if index := strings.LastIndexByte(line, ' '); index >= 0 {
				last = line[index+1:]
			}
			if shellGlob(pattern, last) {
				continue
			}
		}
		fmt.Println(line)
	}
	return 0
}

func rocRole(args []string) int {
	executable, err := os.Executable()
	if err != nil {
		return fail("roc shim: cannot locate executable: %v", err)
	}
	if resolved, resolveErr := filepath.EvalSymlinks(executable); resolveErr == nil {
		executable = resolved
	}
	vroot := filepath.Dir(filepath.Dir(filepath.Dir(executable)))
	trace := filepath.Join(vroot, "trace")
	line := "roc"
	for _, argument := range args {
		line += " " + argument
	}
	must(appendLine(trace, line+"\n"))
	mode := os.Getenv("FAKE_ROC_MODE")
	if mode == "" {
		mode = "healthy"
	}
	first := ""
	if len(args) > 0 {
		first = args[0]
	}
	switch first {
	case "version":
		if mode == "version" {
			fmt.Println("Roc compiler version 0.0.0-impostor")
		} else {
			fmt.Printf("Roc compiler version %s\n", os.Getenv("ROC_VERSION"))
		}
	case "fmt":
		if mode == "fmt" {
			fmt.Fprintln(os.Stderr, "FORMAT PROBLEM")
			return 1
		}
	case "check":
		if mode == "check" {
			fmt.Fprintln(os.Stderr, "TYPE PROBLEM")
			return 1
		}
	case "test":
		count := 1
		if mode == "test-count" {
			count = 0
		}
		fmt.Printf("All (%d) tests passed\n", count)
	case "experimental-lsp":
		_, _ = io.Copy(io.Discard, os.Stdin)
		golden, err := os.ReadFile(filepath.Join(vroot, "bundle", "data", "smoke", "lsp-initialize.json"))
		if err != nil {
			return fail("roc shim: %v", err)
		}
		size := len(golden) - 1
		if size < 0 {
			size = 0
		}
		fmt.Printf("Content-Length: %d\r\n\r\n", size)
		_, _ = os.Stdout.Write(golden[:size])
		if mode == "lsp-short" {
			return 0
		}
		reply := `{"jsonrpc":"2.0","id":2,"result":null}`
		fmt.Printf("Content-Length: %d\r\n\r\n%s", len(reply), reply)
	}
	return 0
}
