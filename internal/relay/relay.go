// Package relay is the only way from a project's container to the PC: a port for
// each open project, where the panel passes on a few things and nothing else.
package relay

import (
	"fmt"
	"net"
	"net/http"
	"sync"
	"time"
)

// Relays are those of the open projects. The zero value is ready for use.
type Relays struct {
	mu   sync.Mutex
	open map[string]*relay
}

type relay struct {
	port int
	srv  *http.Server
}

// Open starts a project's relay on this PC, and returns its port. With a port, it
// is that one: the project was open already when the panel was started.
func (r *Relays) Open(project string, port int, h http.Handler) (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if o := r.open[project]; o != nil && (port == 0 || o.port == port) {
		return o.port, nil
	}
	r.close(project)
	l, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", port))
	if err != nil {
		return 0, err
	}
	port = l.Addr().(*net.TCPAddr).Port
	o := &relay{port, &http.Server{Handler: guard(port, h), ReadHeaderTimeout: 10 * time.Second}}
	go o.srv.Serve(l)
	if r.open == nil {
		r.open = map[string]*relay{}
	}
	r.open[project] = o
	return port, nil
}

// Port is that of a project's relay, or 0.
func (r *Relays) Port(project string) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	if o := r.open[project]; o != nil {
		return o.port
	}
	return 0
}

// Close ends a project's relay.
func (r *Relays) Close(project string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.close(project)
}

func (r *Relays) close(project string) {
	if o := r.open[project]; o != nil {
		o.srv.Close()
		delete(r.open, project)
	}
}

// guard keeps out the pages in the PC's browser. They could ask here too, but
// they can't hide that they are pages.
func guard(port int, h http.Handler) http.Handler {
	host := fmt.Sprintf("127.0.0.1:%d", port)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Host != host || r.Header.Get("Origin") != "" || r.Header.Get("Sec-Fetch-Site") != "" {
			http.Error(w, "this is only for the project's container", http.StatusForbidden)
			return
		}
		h.ServeHTTP(w, r)
	})
}
