package hindsight

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"path"
	"regexp"
	"strings"
	"syscall"
	"time"
)

// relay is the way from one project's container to its memory.
type relay struct {
	port int
	srv  *http.Server
}

// Open starts a project's relay on this PC, and returns its port. With a port, it
// is that one: the project was open already when the panel was started. project is
// the project's folder.
func (m *Memory) Open(project string, port int) (int, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if r := m.relays[project]; r != nil && (port == 0 || r.port == port) {
		return r.port, nil
	} else if r != nil {
		r.srv.Close()
		delete(m.relays, project)
	}
	l, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", port))
	if err != nil {
		return 0, err
	}
	port = l.Addr().(*net.TCPAddr).Port
	r := &relay{port, &http.Server{Handler: m.handler(project, port), ReadHeaderTimeout: 10 * time.Second}}
	go r.srv.Serve(l)
	if m.relays == nil {
		m.relays = map[string]*relay{}
	}
	m.relays[project] = r
	return port, nil
}

// Close ends a project's relay.
func (m *Memory) Close(project string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if r := m.relays[project]; r != nil {
		r.srv.Close()
		delete(m.relays, project)
	}
}

// Wake makes sure that Hindsight's server on this PC answers soon, if that is
// where a project's memory is.
func (m *Memory) Wake(project string) {
	at, _, local, err := m.server(project)
	if err != nil || !local {
		return
	}
	c, err := net.DialTimeout("tcp", strings.TrimPrefix(at, "http://"), time.Second)
	if err != nil {
		m.start()
		return
	}
	c.Close()
}

// What the plugin asks for below a project's own memory. It can't delete the
// memory, copy it, or have the server call other addresses.
var asks = map[string]*regexp.Regexp{
	http.MethodGet:   regexp.MustCompile(`^/(config|documents|operations|mental-models|sessions|pages|knowledge-base)(/[^/]+)*$`),
	http.MethodPost:  regexp.MustCompile(`^/(memories|memories/recall|reflect|import|sessions/[^/]+|pages(/folders)?|knowledge-base/(pages|folders))$`),
	http.MethodPatch: regexp.MustCompile(`^/(pages|knowledge-base)/nodes/[^/]+$`),
}

// may says whether a request is one for this memory. The path is compared as the
// server reads it.
func may(r *http.Request, bank string) bool {
	p := r.URL.Path
	if path.Clean(p) != p {
		return false
	} else if r.Method == http.MethodGet && (p == "/health" || p == "/version" || p == "/v1/version") {
		return true
	}
	rest, ok := strings.CutPrefix(p, "/v1/default/banks/"+bank)
	ask := asks[r.Method]
	if !ok || ask == nil || !ask.MatchString(rest) {
		return false
	}
	if rest == "/import" { // a memory's settings can name others to read from
		b, err := limited(r, 1<<20)
		return err == nil && !bytes.Contains(b, []byte("knowledge_banks"))
	}
	return true
}

func (m *Memory) handler(project string, port int) http.Handler {
	host, bank := fmt.Sprintf("127.0.0.1:%d", port), bank(project)
	proxy := &httputil.ReverseProxy{
		FlushInterval: -1,
		Transport:     &http.Transport{DialContext: m.dial, Proxy: http.ProxyFromEnvironment, IdleConnTimeout: 30 * time.Second},
		Rewrite: func(r *httputil.ProxyRequest) {
			to, headers, _, _ := m.server(project)
			at, err := url.Parse(to)
			if err != nil {
				at = &url.URL{} // the request fails then
			}
			r.SetURL(at)
			r.Out.Header.Del("Authorization")
			for k, v := range headers {
				r.Out.Header.Set(k, v)
			}
		},
		ErrorHandler: func(w http.ResponseWriter, _ *http.Request, _ error) {
			http.Error(w, "Hindsight's server doesn't answer", http.StatusBadGateway)
		},
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// A page in the PC's browser could ask here too, but it can't hide that.
		if r.Host != host || r.Header.Get("Origin") != "" || r.Header.Get("Sec-Fetch-Site") != "" || !may(r, bank) {
			http.Error(w, "this leads only to the project's own memory", http.StatusForbidden)
			return
		}
		proxy.ServeHTTP(w, r)
	})
}

// dial waits for Hindsight's server if that has to be started first.
func (m *Memory) dial(ctx context.Context, network, addr string) (net.Conn, error) {
	var d net.Dialer
	c, err := d.DialContext(ctx, network, addr)
	if !errors.Is(err, syscall.ECONNREFUSED) || !strings.HasPrefix(addr, "127.0.0.1:") {
		return c, err
	}
	m.start()
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second) // Claude Code gives the plugin 30
	defer cancel()
	for err != nil && ctx.Err() == nil {
		select {
		case <-ctx.Done():
		case <-time.After(300 * time.Millisecond):
			c, err = d.DialContext(ctx, network, addr)
		}
	}
	return c, err
}
