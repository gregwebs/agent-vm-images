package goplsfixture

import (
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"
)

const proxyInfoTime = "2024-01-01T00:00:00Z"

// Hold is one withheld proxy request: when it arrived and whether it was released.
type Hold struct {
	Path     string
	reached  chan struct{}
	released chan struct{}
	once     sync.Once
}

// Wait blocks until the held request arrives, or the bound expires.
func (h *Hold) Wait(bound time.Duration) bool {
	if bound <= 0 {
		bound = 300 * time.Second
	}
	select {
	case <-h.reached:
		return true
	case <-time.After(bound):
		return false
	}
}

// Release lets the held request be served.
func (h *Hold) Release() { h.once.Do(func() { close(h.released) }) }

func (h *Hold) awaitRelease(bound time.Duration) {
	if bound <= 0 {
		bound = 300 * time.Second
	}
	select {
	case <-h.released:
	case <-time.After(bound):
	}
}

// Proxy is a loopback GOPROXY with an in-memory store, request recorder, fault
// injection and holds.
type Proxy struct {
	mu       sync.Mutex
	files    map[string][]byte
	requests []string
	faults   map[string]*[]byte
	lists    map[string][]string
	holds    map[string]*Hold
	server   *http.Server
	listener net.Listener
	port     int
}

// NewProxy starts one loopback proxy.
func NewProxy() (*Proxy, error) {
	proxy := &Proxy{
		files:  map[string][]byte{},
		faults: map[string]*[]byte{},
		lists:  map[string][]string{},
		holds:  map[string]*Hold{},
	}
	mux := http.HandlerFunc(proxy.serveHTTP)
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	proxy.listener = listener
	proxy.port = listener.Addr().(*net.TCPAddr).Port
	proxy.server = &http.Server{Handler: mux, ErrorLog: log.New(io.Discard, "", 0)}
	go func() { _ = proxy.server.Serve(listener) }()
	return proxy, nil
}

func (p *Proxy) serveHTTP(w http.ResponseWriter, r *http.Request) {
	path := r.URL.Path
	p.mu.Lock()
	p.requests = append(p.requests, path)
	hold := p.holds[path]
	if hold != nil {
		delete(p.holds, path)
	}
	fault, hasFault := p.faults[path]
	var faultBytes []byte
	faultWithheld := false
	if hasFault {
		if fault == nil {
			faultWithheld = true
		} else {
			faultBytes = *fault
		}
	}
	var raw []byte
	found := false
	if !hasFault {
		if strings.HasSuffix(path, "/@v/list") {
			module := strings.TrimPrefix(path[:len(path)-len("/@v/list")], "/")
			if versions, ok := p.lists[module]; ok {
				raw = []byte(strings.Join(versions, "\n") + "\n")
				found = true
			}
		} else if body, ok := p.files[path]; ok {
			raw = body
			found = true
		}
	}
	p.mu.Unlock()

	if hold != nil {
		close(hold.reached)
		hold.awaitRelease(300 * time.Second)
	}
	if hasFault {
		if faultWithheld {
			http.NotFound(w, r)
			return
		}
		serveBytes(w, faultBytes)
		return
	}
	if !found {
		http.NotFound(w, r)
		return
	}
	serveBytes(w, raw)
}

func serveBytes(w http.ResponseWriter, raw []byte) {
	w.Header().Set("Content-Length", fmt.Sprintf("%d", len(raw)))
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(raw)
}

// AddModule stores the .info, .mod and .zip objects for one module version.
func (p *Proxy) AddModule(path, version string, zipBytes, modBytes []byte) {
	prefix := "/" + path + "/@v/" + version
	origin := map[string]string{
		"VCS": "git", "URL": "https://example.test/" + path, "Subdir": "",
		"Ref": "refs/tags/" + version, "Hash": strings.Repeat("0", 40),
	}
	info, _ := json.Marshal(map[string]any{
		"Version": version, "Time": proxyInfoTime, "Origin": origin,
	})
	p.mu.Lock()
	defer p.mu.Unlock()
	p.files[prefix+".info"] = info
	p.files[prefix+".mod"] = modBytes
	p.files[prefix+".zip"] = zipBytes
}

// AddList stores one module's /@v/list versions.
func (p *Proxy) AddList(path string, versions []string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.lists[path] = append([]string(nil), versions...)
}

// Replace makes one module object serve the supplied bytes.
func (p *Proxy) Replace(path, version, kind string, raw []byte) {
	body := append([]byte(nil), raw...)
	p.mu.Lock()
	defer p.mu.Unlock()
	p.faults["/"+path+"/@v/"+version+"."+kind] = &body
}

// Withhold makes one module object return 404.
func (p *Proxy) Withhold(path, version, kind string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.faults["/"+path+"/@v/"+version+"."+kind] = nil
}

// ClearFault removes one injected fault.
func (p *Proxy) ClearFault(path, version, kind string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	delete(p.faults, "/"+path+"/@v/"+version+"."+kind)
}

// Hold withholds serving one module object until Release.
func (p *Proxy) Hold(path, version, kind string) *Hold {
	key := "/" + path + "/@v/" + version + "." + kind
	hold := &Hold{Path: key, reached: make(chan struct{}), released: make(chan struct{})}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.holds[key] = hold
	return hold
}

// URL is the origin a go child is pointed at.
func (p *Proxy) URL() string { return fmt.Sprintf("http://127.0.0.1:%d", p.port) }

// ClearRequests empties the request log.
func (p *Proxy) ClearRequests() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.requests = nil
}

// RequestedPaths returns a copy of the recorded paths.
func (p *Proxy) RequestedPaths() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]string(nil), p.requests...)
}

// ForbiddenRequests returns paths an ordinary build may never ask for.
func (p *Proxy) ForbiddenRequests() []string {
	forbidden := []string{}
	for _, path := range p.RequestedPaths() {
		switch {
		case strings.Contains(path, "/sumdb/") || strings.HasSuffix(path, "/@v/list") ||
			strings.HasSuffix(path, "/@latest") || strings.HasPrefix(path, "/golang.org/toolchain"):
			forbidden = append(forbidden, path)
		}
	}
	return forbidden
}

// Close shuts the proxy down.
func (p *Proxy) Close() {
	if p.server != nil {
		_ = p.server.Close()
	}
}
