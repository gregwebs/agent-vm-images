// Command webfixture is the native web server the dsh readiness cases drive, ported
// from the deleted script/test/fixtures/dsh/web.py.
//
// Each case reproduces one adversarial shape the real `dsh web` can take: early exit,
// HMR or sandbox failure, delayed startup, wrong body, wrong status, a foreign server
// that rejects the token, a hang, an ignored TERM, a same-group descendant, a survivor
// that escapes the group with the listening socket, a changed origin and a double
// redirect. It never pretends to be the shipped frontend: the probe's own invariant is
// that a response is accepted only when this invocation's token and the reviewed
// markers both match.
//
// The committed Node command (`script/test/fixtures/dsh/bin.js`) spawns this program in
// the place of `web.py`'s interpreter, so the operand it passes along is ignored: every
// flag this fixture reads is one the probe itself named.
package main

import (
	"crypto/rand"
	"encoding/base64"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// The reviewed markers a shipped frontend carries, and the page that satisfies them.
const (
	page = `<!doctype html><html><head><title>DeepSeek Harness</title></head>` +
		`<body><div id="root"></div><script>window.__DSH_BOOT__ = {}</script></body></html>`
	otherPage = `<!doctype html><html><body>other page</body></html>`
	session   = "session=fixture"
)

func main() { os.Exit(run()) }

// run is main's body, so every failure has one exit path.
func run() int {
	recordEnvironment()
	// The pid record is how a case about interruption asks whether this process is alive
	// at the moment it means to interrupt the driver. It is separate from the leak
	// pidfile, which only the escaping survivor writes: a dead pid left behind for the
	// suite's cleanup to kill would be a cleanup that can kill a recycled pid.
	if record := os.Getenv("DSH_WEB_FIXTURE_PID_RECORD"); record != "" {
		if err := os.WriteFile(record, []byte(strconv.Itoa(os.Getpid())+"\n"), 0o644); err != nil {
			return fail("cannot record this process's pid: %v", err)
		}
	}
	caseName := environment("DSH_WEB_FIXTURE_CASE", "valid")
	for _, argument := range os.Args[1:] {
		if argument == "--hold" {
			return hold()
		}
	}
	arguments := os.Args[1:]
	if contains(arguments, "--sleep") {
		time.Sleep(60 * time.Second)
		return 0
	}
	port := 0
	for index, argument := range arguments {
		if argument != "--port" || index+1 >= len(arguments) {
			continue
		}
		if value, err := strconv.Atoi(arguments[index+1]); err == nil {
			port = value
		}
	}
	switch caseName {
	case "exec-temp":
		if err := inspectExecTemp(); err != nil {
			return fail("%v", err)
		}
	case "early-exit":
		return fail("fixture: provider credentials are unavailable")
	case "hmr-error":
		return fail("Error: dsh web requires the Cordis HMR service")
	case "sandbox-error":
		return fail("Error: Cannot find module '@deepseek-ai/dsh-sandbox-local'")
	case "hang":
		block()
	case "delayed-valid":
		time.Sleep(delay())
	case "ignore-term":
		surviveTermination()
	}
	return serve(caseName, port)
}

// surviveTermination records each SIGTERM and keeps running. Recording is the point: a
// case about teardown has to see that the driver's TERM arrived and that this process was
// still running afterwards, which `signal.Ignore` alone cannot show.
func surviveTermination() {
	signals := make(chan os.Signal, 4)
	signal.Notify(signals, syscall.SIGTERM)
	go func() {
		for range signals {
			if record := os.Getenv("DSH_WEB_FIXTURE_TERM_RECORD"); record != "" {
				_ = os.WriteFile(record, []byte(strconv.Itoa(os.Getpid())+"\n"), 0o644)
			}
		}
	}()
}

// block is a process that never becomes ready and never exits on its own. A sleeping
// loop, not an empty select: the runtime treats a program whose only goroutine is blocked
// in select as a deadlock and exits, which would turn "hangs" into "exited early".
func block() {
	for {
		time.Sleep(time.Hour)
	}
}

// hold is the detached descendant: it records its pid and then keeps whatever it
// inherited open, so only the probe's port check can notice it survived.
func hold() int {
	if pidfile := os.Getenv("DSH_WEB_FIXTURE_PIDFILE"); pidfile != "" {
		if err := os.WriteFile(pidfile, []byte(strconv.Itoa(os.Getpid())), 0o644); err != nil {
			return fail("cannot record the pid: %v", err)
		}
	}
	block()
	return 0
}

// recordEnvironment writes what reached this process, not what the suite hoped would:
// the probe hands the child exactly the entries it was given as flags, so a case can
// assert that a variable in its own environment never travelled here.
func recordEnvironment() {
	destination := os.Getenv("DSH_WEB_FIXTURE_ENV_RECORD")
	if destination == "" {
		return
	}
	var body strings.Builder
	for _, entry := range os.Environ() {
		body.WriteString(entry)
		body.WriteString("\n")
	}
	if err := os.WriteFile(destination, []byte(body.String()), 0o644); err != nil {
		_ = fail("cannot record the child environment: %v", err)
	}
}

// inspectExecTemp holds the private exec directory to what the driver promised: the
// same path in every spelling, this process's own, mode 0700, outside HOME, and
// executable. It also records the path, because a case has to prove the directory the
// child actually saw is the one the driver removed.
func inspectExecTemp() error {
	for _, name := range []string{"TMP", "TEMP"} {
		if os.Getenv(name) != os.Getenv("TMPDIR") {
			return fmt.Errorf("%s is %q, not TMPDIR %q", name, os.Getenv(name), os.Getenv("TMPDIR"))
		}
	}
	directory := os.Getenv("TMPDIR")
	if directory == "" {
		return fmt.Errorf("no private TMPDIR reached the child")
	}
	if !strings.HasPrefix(directory, "/") || !strings.HasPrefix(filepath.Base(directory), "dsh-probe-") {
		return fmt.Errorf("%s is not a dsh-probe directory", directory)
	}
	info, err := os.Stat(directory)
	if err != nil {
		return fmt.Errorf("cannot stat the private TMPDIR: %w", err)
	}
	if stat, ok := info.Sys().(*syscall.Stat_t); !ok || int(stat.Uid) != os.Getuid() {
		return fmt.Errorf("%s is not owned by this user", directory)
	}
	if info.Mode().Perm() != 0o700 {
		return fmt.Errorf("%s is mode %04o, not 0700", directory, info.Mode().Perm())
	}
	if home := os.Getenv("HOME"); home == directory || strings.HasPrefix(directory, home+"/") {
		return fmt.Errorf("%s is inside HOME %s", directory, home)
	}
	executable := directory + "/exec-check"
	if err := os.WriteFile(executable, []byte("#!/bin/sh\nexit 0\n"), 0o700); err != nil {
		return fmt.Errorf("cannot write into the private TMPDIR: %w", err)
	}
	if err := exec.Command(executable).Run(); err != nil {
		return fmt.Errorf("cannot execute from the private TMPDIR: %w", err)
	}
	if record := os.Getenv("DSH_WEB_FIXTURE_TMP_RECORD"); record != "" {
		if err := os.WriteFile(record, []byte(directory), 0o644); err != nil {
			return fmt.Errorf("cannot record the private TMPDIR: %w", err)
		}
	}
	return nil
}

// serve binds the reserved port, starts the HTTP shape for this case, and holds the
// process open the way `dsh web` does. It returns a status because it never comes back
// on success -- the process lives as long as the driver does.
func serve(caseName string, port int) int {
	listener, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", port))
	if err != nil {
		return fail("cannot bind the reserved port: %v", err)
	}
	address, ok := listener.Addr().(*net.TCPAddr)
	if !ok {
		return fail("the reserved port is not a TCP address: %s", listener.Addr())
	}
	token, err := sessionToken()
	if err != nil {
		return fail("%v", err)
	}
	server := &http.Server{
		Handler: &handler{
			caseName: caseName, token: token, port: address.Port,
			ready:    os.Getenv("DSH_WEB_FIXTURE_READY_RECORD"),
			requests: os.Getenv("DSH_WEB_FIXTURE_REQUEST_RECORD"),
		},
		ReadHeaderTimeout: time.Minute,
	}
	go func() { _ = server.Serve(listener) }()
	if caseName == "descendant" {
		// A child in this process's own group: only the group teardown can clean it.
		descendant()
	}
	if caseName == "escaping-descendant" {
		if err := escape(listener); err != nil {
			return fail("%v", err)
		}
	}
	fmt.Printf("dsh web: http://127.0.0.1:%d/?token=%s\n", address.Port, token)
	block()
	return 0
}

// descendant starts one process that holds nothing: the probe's group cleanup is what
// the case is about.
func descendant() {
	command := exec.Command(self(), "--sleep")
	detach(command)
	_ = command.Start()
}

// escape starts the survivor: a new process group holding a copy of the listening
// socket. Only the port check can see it, and only its port record lets this suite
// clean up after itself.
func escape(listener net.Listener) error {
	tcp, ok := listener.(*net.TCPListener)
	if !ok {
		return fmt.Errorf("the listening socket is not a TCP listener")
	}
	inherited, err := tcp.File()
	if err != nil {
		return fmt.Errorf("cannot hand the listening socket to the survivor: %w", err)
	}
	command := exec.Command(self(), "--hold")
	command.ExtraFiles = []*os.File{inherited}
	command.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	detach(command)
	if err := command.Start(); err != nil {
		_ = inherited.Close()
		return fmt.Errorf("cannot start the survivor: %w", err)
	}
	return inherited.Close()
}

// detach sends the child's streams to the null device: the survivor's adversarial
// property is the socket it holds, and a child that also held the probe's pipes would
// only make the capture wait for its own timeout.
func detach(command *exec.Cmd) {
	devNull, err := os.OpenFile(os.DevNull, os.O_RDWR, 0)
	if err != nil {
		return
	}
	command.Stdin, command.Stdout, command.Stderr = devNull, devNull, devNull
}

// self is this program's own path, for the modes that re-enter it as a child.
func self() string {
	path, err := os.Executable()
	if err != nil {
		return os.Args[0]
	}
	return path
}

// sessionToken is the unguessable token `dsh web` advertises: URL-safe base64, at the
// length the probe's pattern requires.
func sessionToken() (string, error) {
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return "", fmt.Errorf("cannot draw the session token: %w", err)
	}
	return base64.RawURLEncoding.EncodeToString(raw), nil
}

// handler is one case's response shape. `dsh web` prints one token URL and serves the
// frontend only to a client that proves it followed that URL, so the shapes below are
// the ways a real startup can be wrong while still answering.
type handler struct {
	caseName string
	token    string
	port     int
	// ready is where a served frontend page is recorded: readiness is what the drivers'
	// teardown cases have to establish before they interrupt anything.
	ready string
	// requests is where each request this server answered is recorded, one line per
	// request. It is what makes "nothing but the readiness exchange reached this server"
	// measurable instead of argued: this program serves no git route, so a git client
	// that got here would appear as its own request URI -- `info/refs?service=git-upload-pack`
	// -- and a case that read only the frontend's response would never see it.
	requests string
}

// record appends one answered request to the request record. The line is written before
// the reply because a survivor's teardown kills this process without a goodbye: a record
// written afterwards would be missing exactly the requests a failing case asks about.
func (h *handler) record(request *http.Request) {
	if h.requests == "" {
		return
	}
	file, err := os.OpenFile(h.requests, os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o644)
	if err != nil {
		return
	}
	defer func() { _ = file.Close() }()
	// The value is this run's fixture token, and the driver redacts it from a child's
	// published output; the record keeps the shape of the request without the value.
	uri := strings.ReplaceAll(request.URL.RequestURI(), h.token, "<token>")
	_, _ = file.WriteString(request.Method + " " + uri + "\n")
}

// markReady records that the frontend page was served. The record cannot prove the client
// read it, and does not need to: what a teardown case must rule out is a signal that
// landed before any readiness at all.
func (h *handler) markReady() {
	if h.ready == "" {
		return
	}
	_ = os.WriteFile(h.ready, []byte(strconv.Itoa(h.port)+"\n"), 0o644)
}

func (h *handler) ServeHTTP(writer http.ResponseWriter, request *http.Request) {
	requestURI := request.URL.RequestURI()
	h.record(request)
	tokenURI := "/?token=" + h.token
	switch h.caseName {
	case "wrong-body":
		reply(writer, 200, otherPage)
	case "wrong-status":
		reply(writer, 500, "internal error")
	case "bare-200":
		// A foreign server that answers the bare page and rejects our token.
		if requestURI == "/" {
			reply(writer, 200, page)
			return
		}
		reply(writer, 404, "no such session")
	case "changed-origin":
		other := h.port + 1
		if h.port >= 65535 {
			other = h.port - 1
		}
		replyWith(writer, 303, "Location", fmt.Sprintf("http://127.0.0.1:%d/?token=%s", other, h.token))
	case "double-redirect":
		switch requestURI {
		case tokenURI:
			replyWith(writer, 303, "Location", "/")
		case "/":
			replyWith(writer, 302, "Location", "/final")
		default:
			reply(writer, 200, page)
		}
	default:
		// Every other row only starts this process: the shape it serves is the valid one.
		h.frontend(writer, request, requestURI, tokenURI)
	}
}

// frontend is the shipped shape: the token URL redirects to the app once, and the app
// is served only to the client that followed it.
func (h *handler) frontend(writer http.ResponseWriter, request *http.Request, requestURI, tokenURI string) {
	switch requestURI {
	case tokenURI:
		replyWith(writer, 303, "Location", "/", "Set-Cookie", session+"; Path=/")
	case "/":
		if strings.Contains(request.Header.Get("Cookie"), session) {
			reply(writer, 200, page)
			h.markReady()
			return
		}
		replyWith(writer, 303, "Location", tokenURI)
	default:
		reply(writer, 404, "not found")
	}
}

// reply answers with one body, the way the ported fixture did: a length and a closed
// connection, so a client that reads to EOF is reading this response.
func reply(writer http.ResponseWriter, status int, body string) {
	writer.Header().Set("Content-Length", strconv.Itoa(len(body)))
	writer.Header().Set("Connection", "close")
	writer.WriteHeader(status)
	if body != "" {
		_, _ = writer.Write([]byte(body))
	}
}

// replyWith answers with headers and no body: the redirect shapes.
func replyWith(writer http.ResponseWriter, status int, headers ...string) {
	for index := 0; index+1 < len(headers); index += 2 {
		writer.Header().Add(headers[index], headers[index+1])
	}
	reply(writer, status, "")
}

// environment reads one fixture input, defaulting when it is absent.
func environment(name, fallback string) string {
	if value, ok := os.LookupEnv(name); ok {
		return value
	}
	return fallback
}

// delay is the startup delay this case asked for.
func delay() time.Duration {
	seconds, err := strconv.ParseFloat(environment("DSH_WEB_FIXTURE_DELAY", "0.3"), 64)
	if err != nil {
		return 0
	}
	return time.Duration(seconds * float64(time.Second))
}

// contains reports whether one argument is present.
func contains(arguments []string, want string) bool {
	for _, argument := range arguments {
		if argument == want {
			return true
		}
	}
	return false
}

// fail reports one fixture failure and returns the status to exit with.
func fail(format string, arguments ...any) int {
	fmt.Fprintf(os.Stderr, "fixture: "+format+"\n", arguments...)
	return 1
}
