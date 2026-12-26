// Package web serves the panel: a page and a small API, on this PC only.
package web

import (
	"context"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"net"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/abno525/abgen/internal/catalog"
	"github.com/abno525/abgen/internal/scan"
	"github.com/gorilla/websocket"
)

//go:embed assets
var assets embed.FS

type list struct {
	Scanned time.Time    `json:"scanned"`
	Note    string       `json:"note,omitempty"`
	Entries []scan.Entry `json:"entries"`
}

// Pictures gives the file with a picture of a domain's front page.
type Pictures interface {
	Get(ctx context.Context, domain string) (string, error)
}

// Parts is what the panel is made of.
type Parts struct {
	Store    *catalog.Store
	Scan     func(context.Context, []catalog.Project) scan.Result // looks at all projects
	Look     func(context.Context, catalog.Project) scan.Entry    // looks at one
	Pictures Pictures
	Boxes    Boxes
	Machines Machines
	Maker    Maker
	Deployer Deployer
	Cloud    Cloud
	Pusher   Pusher
	Notes    Notes
	Setup    Setup
	Owner    Owner
	Start    Switch                  // abgen starts when the owner logs in
	Away     func(path string) error // moves something to the desktop's trash
	Room     func(name string) error // whether a project's folder can go there
	Front    string                  // the owner's front page, which has links to projects, if there is one
	Port     int
}

type server struct {
	Parts
	upgrader websocket.Upgrader
	ports    sync.Mutex // one port is given out at a time

	mu      sync.Mutex
	last    *list
	running chan struct{} // closed when the scan that is under way ends
	made    []scan.Entry  // since that scan began: it may have missed them
	deleted []string      // since then, too: it may still have seen them
	opened  map[int]int   // the preview ports of the open projects, when last seen, and their gates
}

func Handler(parts Parts) http.Handler {
	v, port := &server{Parts: parts, opened: map[int]int{}}, parts.Port
	// Opening a terminal is a GET, so guard doesn't look at its Origin.
	v.upgrader.CheckOrigin = func(r *http.Request) bool { return ours(port, r) }
	files, _ := fs.Sub(assets, "assets")
	mux := http.NewServeMux()
	mux.Handle("GET /", http.FileServerFS(files))
	mux.HandleFunc("GET /api/projects", func(w http.ResponseWriter, r *http.Request) { v.reply(w, false) })
	mux.HandleFunc("POST /api/scan", func(w http.ResponseWriter, r *http.Request) { v.reply(w, true) })
	mux.HandleFunc("PUT /api/projects/{name}", v.save)
	mux.HandleFunc("DELETE /api/projects/{name}", v.remove)
	mux.HandleFunc("GET /api/environments", v.environments)
	mux.HandleFunc("DELETE /api/environments/{name}", v.discard)
	mux.HandleFunc("GET /api/names", v.names)
	mux.HandleFunc("POST /api/projects", v.create)
	mux.HandleFunc("POST /api/ideas", v.keep)
	mux.HandleFunc("GET /pictures/{name}", v.picture)
	mux.HandleFunc("GET /api/work", v.work)
	mux.HandleFunc("GET /api/image", func(w http.ResponseWriter, _ *http.Request) { send(w, http.StatusOK, v.Boxes.Making()) })
	mux.HandleFunc("POST /api/work/{name}", v.open)
	mux.HandleFunc("DELETE /api/work/{name}", v.stop)
	mux.HandleFunc("GET /api/work/{name}/{tab}", v.terminal)
	mux.HandleFunc("DELETE /api/work/{name}/{tab}", v.closeTab)
	mux.HandleFunc("POST /api/work/{name}/tabs", v.newTab)
	mux.HandleFunc("POST /api/work/{name}/pictures", v.paste)
	mux.HandleFunc("GET /api/machines", v.machines)
	mux.HandleFunc("DELETE /api/machines/{machine}", v.forget)
	mux.HandleFunc("GET /api/access", v.access)
	mux.HandleFunc("PUT /api/access/{name}/{machine}", v.allow)
	mux.HandleFunc("DELETE /api/access/{name}/{machine}", v.revoke)
	mux.HandleFunc("GET /api/projects/{name}", v.again)
	mux.HandleFunc("GET /api/cloudflare", v.cloud)
	mux.HandleFunc("PUT /api/cloudflare", v.connect)
	mux.HandleFunc("GET /api/deploy/{name}/plan", v.plan)
	mux.HandleFunc("GET /api/deploy/{name}", v.job)
	mux.HandleFunc("POST /api/deploy/{name}", v.deploy)
	mux.HandleFunc("DELETE /api/deploy/{name}", v.halt)
	mux.HandleFunc("PUT /api/links", v.link)
	mux.HandleFunc("DELETE /api/links", v.unlink)
	mux.HandleFunc("GET /api/notes", v.notes)
	mux.HandleFunc("PUT /api/notes", v.turn)
	mux.HandleFunc("GET /api/push/{name}", v.outgoing)
	mux.HandleFunc("POST /api/push/{name}", v.push)
	v.settings(mux)
	panel := guard(port, mux)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if p, other := previewPort(r.Host, port); p != 0 {
			if gate, open := v.isOpen(p); open {
				preview(w, r, p, gate, other)
				return
			}
		}
		if at := hosts(port); r.Method == http.MethodGet && r.URL.Path == "/" && slices.Contains(at[1:], r.Host) {
			http.Redirect(w, r, "http://"+at[0]+"/", http.StatusFound)
			return
		}
		panel.ServeHTTP(w, r)
	})
}

// reply sends the list, scanning first if asked to or if there is none yet.
// Whoever asks during a scan waits for that one.
func (v *server) reply(w http.ResponseWriter, again bool) {
	v.mu.Lock()
	if v.running == nil && (again || v.last == nil) {
		done := make(chan struct{})
		v.running, v.made, v.deleted = done, nil, nil
		go func() { // not tied to the request: a closed tab must not cut it short
			l := v.look()
			v.mu.Lock()
			for _, name := range v.deleted {
				l.drop(name)
			}
			for _, e := range v.made {
				l.put(e)
			}
			v.last, v.running = l, nil
			v.mu.Unlock()
			close(done)
		}()
	}
	wait := v.running
	if wait != nil && (again || v.last == nil) {
		v.mu.Unlock()
		<-wait
		v.mu.Lock()
	}
	defer v.mu.Unlock()
	v.join()
	send(w, http.StatusOK, v.last)
}

func (v *server) look() *list {
	projects, err := v.Store.List()
	if err != nil { // without the catalog every folder would look new
		return &list{Scanned: time.Now(), Note: "The catalog can't be read: " + err.Error()}
	}
	r := v.Scan(context.Background(), projects)
	return &list{Entries: r.Entries, Note: r.Note, Scanned: time.Now()}
}

// join puts the catalog as it is now beside what the last scan saw: files can
// change by hand, or on the page while a scan is under way.
func (v *server) join() {
	projects, err := v.Store.List()
	if err != nil {
		return
	}
	now := map[string]catalog.Project{}
	for _, p := range projects {
		now[p.Name] = p
	}
	v.last.Entries = slices.DeleteFunc(v.last.Entries, func(e scan.Entry) bool { // an idea that went on under another name
		_, ok := now[e.Project.Name]
		return !ok && !e.State.Exists
	})
	for i := range v.last.Entries {
		e := &v.last.Entries[i]
		p, ok := now[e.Project.Name]
		if !ok {
			p.Name = e.Project.Name
		}
		if p.Status != "live" || p.Domain != e.Project.Domain {
			e.State.Site = nil // not asked for this address
		}
		e.Project, e.New = p, !ok
		e.Issues = scan.Issues(p, e.State, time.Now())
	}
}

var errChanged = errors.New("this was changed in the meantime, in its file or in another tab. Close this and open it again")

func (v *server) save(w http.ResponseWriter, r *http.Request) {
	type fields struct{ Purpose, Status, Kind, Domain, GitHub string }
	var in struct {
		fields
		Was fields // what the page showed
	}
	if !read(w, r, &in) {
		return
	}
	v.mu.Lock()
	scanned := v.last != nil
	v.mu.Unlock()
	if !scanned {
		v.reply(discard{}, false)
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	name := r.PathValue("name")
	at := func() int {
		return slices.IndexFunc(v.last.Entries, func(e scan.Entry) bool { return e.Project.Name == name })
	}
	if at() < 0 {
		fail(w, http.StatusNotFound, "there is no such project")
		return
	}
	now, err := v.Store.Edit(name, func(p *catalog.Project) error {
		if in.Was != (fields{p.Purpose, p.Status, p.Kind, p.Domain, p.GitHub}) {
			return errChanged
		}
		p.Purpose, p.Status, p.Kind, p.Domain, p.GitHub = strings.TrimSpace(in.Purpose), in.Status, in.Kind, strings.TrimSpace(in.Domain), in.GitHub
		return nil
	})
	if err == nil && now.GitHub != in.Was.GitHub {
		if err := v.Boxes.Repos(name); err != nil { // what is taken away is taken away all the same
			log.Printf("%s: its git doesn't know yet which repos it may read: %v", name, err)
		}
	}
	switch {
	case errors.Is(err, errChanged):
		fail(w, http.StatusConflict, err.Error())
	case err != nil:
		fail(w, http.StatusBadRequest, err.Error())
	default:
		v.join() // it may take entries out
		send(w, http.StatusOK, v.last.Entries[at()])
	}
}

func (v *server) picture(w http.ResponseWriter, r *http.Request) {
	domain := ""
	v.mu.Lock()
	if v.last != nil {
		v.join()
		for _, e := range v.last.Entries {
			if e.Project.Name == r.PathValue("name") && e.State.Site != nil && e.State.Site.Page {
				domain = e.Project.Domain
			}
		}
	}
	v.mu.Unlock()
	if domain == "" {
		fail(w, http.StatusNotFound, "there is no page to show")
		return
	}
	file, err := v.Pictures.Get(r.Context(), domain)
	if err != nil {
		fail(w, http.StatusBadGateway, err.Error())
		return
	}
	http.ServeFile(w, r, file)
}

// discard is a ResponseWriter for a scan nobody reads the answer of.
type discard struct{}

func (discard) Header() http.Header         { return http.Header{} }
func (discard) Write(b []byte) (int, error) { return len(b), nil }
func (discard) WriteHeader(int)             {}

func send(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(v)
}

func fail(w http.ResponseWriter, status int, msg string) {
	send(w, status, map[string]string{"error": msg})
}

// hosts are the panel's names. The first one is where the page is: previews have
// names below it, so that for the browser they are part of the same site and
// logins work in them. They still are other origins, which guard refuses.
func hosts(port int) []string {
	return []string{fmt.Sprintf("abgen.localhost:%d", port), fmt.Sprintf("127.0.0.1:%d", port), fmt.Sprintf("localhost:%d", port)}
}

// ours: the request comes from the panel's own page.
func ours(port int, r *http.Request) bool {
	origin, plain := strings.CutPrefix(r.Header.Get("Origin"), "http://")
	return plain && slices.Contains(hosts(port), origin)
}

// csp is what a page may load. Only the terminal's page may have inline styles,
// because xterm.js needs them. It is shown in a frame by the panel, and so are
// the previews, which come from a host name of their own.
func csp(path string, port int) string {
	style, frames := "'self'", fmt.Sprintf("frame-src 'self' http://*.abgen.localhost:%d; frame-ancestors 'none'", port)
	if path == "/terminal.html" {
		style, frames = "'self' 'unsafe-inline'", "frame-ancestors 'self'"
	}
	return "default-src 'self'; img-src 'self' data:; style-src " + style + "; form-action 'none'; base-uri 'none'; " + frames
}

// guard keeps other websites out. Listening on 127.0.0.1 doesn't stop a page
// open in the browser from sending requests here, or a name that points to
// 127.0.0.1 from reading the answers. So every request needs the panel's own
// Host, and a change also needs the panel's own Origin and a header that no
// other site can send without permission, which is never given.
func guard(port int, h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hd := w.Header()
		hd.Set("Cache-Control", "no-store")
		hd.Set("Content-Security-Policy", csp(r.URL.Path, port))
		hd.Set("X-Content-Type-Options", "nosniff")
		hd.Set("Referrer-Policy", "no-referrer")
		if !slices.Contains(hosts(port), r.Host) {
			fail(w, http.StatusForbidden, "wrong host")
			return
		}
		// The browser says who asks. Other sites, previews included, may link to
		// the panel but not load anything from it.
		if from := r.Header.Get("Sec-Fetch-Site"); r.URL.Path != "/" && from != "" && from != "same-origin" && from != "none" {
			fail(w, http.StatusForbidden, "refused: this didn't come from the panel")
			return
		}
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			if !ours(port, r) || r.Header.Get("X-Abgen") != "1" || !strings.HasPrefix(r.Header.Get("Content-Type"), "application/json") {
				fail(w, http.StatusForbidden, "refused: this didn't come from the panel")
				return
			}
		}
		h.ServeHTTP(w, r)
	})
}

// Serve listens on addr, which must be on 127.0.0.1, until it fails.
func Serve(l net.Listener, h http.Handler) error {
	if host, _, _ := net.SplitHostPort(l.Addr().String()); host != "127.0.0.1" {
		return fmt.Errorf("refusing to listen on %s: only 127.0.0.1", l.Addr())
	}
	srv := &http.Server{Handler: h, ReadHeaderTimeout: 10 * time.Second}
	return srv.Serve(l)
}
