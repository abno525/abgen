package web

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/abno525/abgen/internal/catalog"
	"github.com/abno525/abgen/internal/scan"
)

// What the page sends: the new values, and what it showed before.
const (
	values = `"purpose":"Practice","status":"live","kind":"site","domain":"a.example.org"`
	good   = `{` + values + `,"was":{"status":"active","kind":"tool"}}`
	again  = `{` + values + `,"was":{` + values + `}}`
	first  = `{` + values + `,"was":{}}`
)

func setupList(t *testing.T) (http.Handler, *catalog.Store, string) {
	t.Helper()
	dir := t.TempDir()
	s, err := catalog.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Save(catalog.Project{Name: "sums+", Status: "active", Kind: "tool", Worker: "sums2000", Port: 4301}); err != nil {
		t.Fatal(err)
	}
	return Handler(Parts{Store: s, Port: 7490, Scan: func(_ context.Context, ps []catalog.Project) scan.Result {
		out := []scan.Entry{{Project: catalog.Project{Name: "fresh"}, New: true, State: scan.State{Exists: true}}}
		for _, p := range ps {
			out = append(out, scan.Entry{Project: p, State: scan.State{Exists: true}})
		}
		return scan.Result{Entries: out, Note: "a note"}
	}, Pictures: noPictures{}}), s, dir
}

type noPictures struct{}

func (noPictures) Get(context.Context, string) (string, error) { return "", errors.New("none") }

type onePicture string // the file

func (f onePicture) Get(_ context.Context, domain string) (string, error) {
	if domain != "a.example.org" {
		return "", errors.New("asked for " + domain)
	}
	return string(f), nil
}

func listOf(t *testing.T, h http.Handler) (l struct {
	Note    string
	Entries []scan.Entry
}) {
	t.Helper()
	if err := json.Unmarshal(ask(h, "GET", "/api/projects", "", nil).Body.Bytes(), &l); err != nil {
		t.Fatal(err)
	}
	return l
}

// ask sends a request the way the page does; change can spoil it.
func ask(h http.Handler, method, path, body string, change func(*http.Request)) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	r.Host = "127.0.0.1:7490"
	r.Header.Set("Origin", "http://127.0.0.1:7490")
	r.Header.Set("X-Abgen", "1")
	r.Header.Set("Content-Type", "application/json")
	if change != nil {
		change(r)
	}
	ctx, cancel := context.WithCancel(r.Context()) // as with a real page, which can be closed
	defer cancel()
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r.WithContext(ctx))
	return w
}

func TestGuard(t *testing.T) {
	h, _, _ := setupList(t)
	header := func(k, v string) func(*http.Request) {
		return func(r *http.Request) {
			if r.Header.Del(k); v != "" {
				r.Header.Set(k, v)
			}
		}
	}
	host := func(v string) func(*http.Request) { return func(r *http.Request) { r.Host = v } }
	put := "/api/projects/sums%2B"
	for _, c := range []struct {
		what, method, path string
		change             func(*http.Request)
		want               int
	}{
		{"page", "GET", "/", host("abgen.localhost:7490"), 200},
		{"page as localhost", "GET", "/", host("localhost:7490"), 302},
		{"page, foreign host", "GET", "/", host("evil.example"), 403},
		{"page, other port", "GET", "/", host("127.0.0.1:4301"), 403},
		{"list", "GET", "/api/projects", nil, 200},
		{"list, foreign host", "GET", "/api/projects", host("evil.example:7490"), 403},
		{"save", "PUT", put, nil, 200},
		{"save, no origin", "PUT", put, header("Origin", ""), 403},
		{"save, foreign origin", "PUT", put, header("Origin", "https://evil.example"), 403},
		{"save, from a preview", "PUT", put, header("Origin", "http://127.0.0.1:4301"), 403},
		{"save, https origin", "PUT", put, header("Origin", "https://127.0.0.1:7490"), 403},
		{"save, no marker", "PUT", put, header("X-Abgen", ""), 403},
		{"save, as a form", "PUT", put, header("Content-Type", "text/plain"), 403},
		{"scan, foreign origin", "POST", "/api/scan", header("Origin", "null"), 403},
		{"scan", "POST", "/api/scan", nil, 200},
		{"list, from the page", "GET", "/api/projects", header("Sec-Fetch-Site", "same-origin"), 200},
		{"list, from another site", "GET", "/api/projects", header("Sec-Fetch-Site", "cross-site"), 403},
		{"list, from a preview", "GET", "/api/projects", header("Sec-Fetch-Site", "same-site"), 403},
		{"create, no marker", "POST", "/api/projects", header("X-Abgen", ""), 403},
		{"create, from a preview", "POST", "/api/projects", header("Origin", "http://p7501.abgen.localhost:7490"), 403},
		{"keep, foreign origin", "POST", "/api/ideas", header("Origin", "https://evil.example"), 403},
		{"names, from another site", "GET", "/api/names?idea=x", header("Sec-Fetch-Site", "cross-site"), 403},
		{"picture, from a preview", "GET", "/pictures/sums%2B", header("Sec-Fetch-Site", "same-site"), 403},
		{"page, by a link from another site", "GET", "/", func(r *http.Request) { r.Host = "abgen.localhost:7490"; r.Header.Set("Sec-Fetch-Site", "cross-site") }, 200},
	} {
		if w := ask(h, c.method, c.path, good, c.change); w.Code != c.want {
			t.Errorf("%s: %d %s, want %d", c.what, w.Code, strings.TrimSpace(w.Body.String()), c.want)
		}
	}
	csp := ask(h, "GET", "/", "", host("abgen.localhost:7490")).Header().Get("Content-Security-Policy")
	if !strings.Contains(csp, "default-src 'self'") || strings.Contains(csp, "unsafe") || !strings.Contains(csp, "frame-ancestors 'none'") {
		t.Errorf("CSP %q", csp)
	}
}

func TestEdit(t *testing.T) {
	h, s, dir := setupList(t)
	if w := ask(h, "PUT", "/api/projects/sums%2B", good, nil); w.Code != 200 {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	ps, _ := s.List()
	want := catalog.Project{Name: "sums+", Purpose: "Practice", Status: "live", Kind: "site", Domain: "a.example.org", Worker: "sums2000", Port: 4301}
	if len(ps) != 1 || ps[0] != want {
		t.Fatalf("got %+v", ps)
	}
	list := listOf(t, h)
	if list.Note != "a note" || len(list.Entries) != 2 || list.Entries[1].Project != want || len(list.Entries[1].Issues) != 1 {
		t.Errorf("the list wasn't updated: %+v", list.Entries)
	}
	for what, c := range map[string]struct {
		path, body string
		want       int
	}{
		"new folder":     {"fresh", first, 200},
		"no such folder": {"nothing", first, 404},
		"other folder":   {"..%2Fx", first, 404},
		"bad status":     {"sums%2B", strings.Replace(again, "live", "done", 1), 400},
		"port":           {"sums%2B", `{"status":"live","kind":"site","port":1}`, 400},
		"not JSON":       {"sums%2B", `x`, 400},
	} {
		if w := ask(h, "PUT", "/api/projects/"+c.path, c.body, nil); w.Code != c.want {
			t.Errorf("%s: %d %s, want %d", what, w.Code, w.Body, c.want)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, "fresh.toml")); err != nil {
		t.Error("the new folder has no catalog file")
	}
	if files, _ := os.ReadDir(dir); len(files) != 2 {
		t.Errorf("files: %v", files)
	}
}

func TestHandEditsAreKept(t *testing.T) {
	h, _, dir := setupList(t)
	listOf(t, h) // the page shows sums+ as it was
	file := filepath.Join(dir, "sums+.toml")
	byHand := "purpose = \"By hand\"\nstatus = \"paused\"\nkind = \"tool\"\nport = 5000\n"
	os.WriteFile(file, []byte(byHand), 0o644)
	if w := ask(h, "PUT", "/api/projects/sums%2B", good, nil); w.Code != 409 {
		t.Errorf("%d %s, want 409", w.Code, w.Body)
	}
	if b, _ := os.ReadFile(file); string(b) != byHand {
		t.Errorf("overwritten: %s", b)
	}
	if e := listOf(t, h).Entries[1]; e.Project.Purpose != "By hand" || e.Project.Port != 5000 {
		t.Errorf("the page doesn't show the edit: %+v", e.Project)
	}
	if w := ask(h, "PUT", "/api/projects/sums%2B", `{`+values+`,"was":{"purpose":"By hand","status":"paused","kind":"tool"}}`, nil); w.Code != 200 {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	if b, _ := os.ReadFile(file); !strings.Contains(string(b), "port = 5000") {
		t.Errorf("the port is gone: %s", b)
	}
}

func TestNewAddressForgetsTheOldAnswer(t *testing.T) {
	s, _ := catalog.Open(t.TempDir())
	s.Save(catalog.Project{Name: "sums+", Status: "live", Kind: "site", Domain: "typo.example.org"})
	h := Handler(Parts{Store: s, Port: 7490, Scan: func(_ context.Context, ps []catalog.Project) scan.Result {
		return scan.Result{Entries: []scan.Entry{{Project: ps[0], State: scan.State{
			Exists: true, Git: scan.Git{Repo: true, Remotes: 1, LastCommit: time.Now()}, Site: &scan.Site{Err: "no such host"}}}}}
	}, Pictures: noPictures{}})
	if e := listOf(t, h).Entries[0]; len(e.Issues) != 1 || e.Issues[0].Kind != "down" {
		t.Fatalf("got %+v, want the site down", e.Issues)
	}
	body := `{` + values + `,"was":{"status":"live","kind":"site","domain":"typo.example.org"}}`
	if w := ask(h, "PUT", "/api/projects/sums%2B", body, nil); w.Code != 200 {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	if e := listOf(t, h).Entries[0]; e.State.Site != nil || len(e.Issues) != 0 {
		t.Errorf("still judged by the old address: %+v", e)
	}
}

func TestSaveDuringScan(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, _ := catalog.Open(t.TempDir())
		s.Save(catalog.Project{Name: "sums+", Status: "active", Kind: "tool"})
		var release chan struct{}
		h := Handler(Parts{Store: s, Port: 7490, Scan: func(_ context.Context, ps []catalog.Project) scan.Result {
			if release != nil {
				<-release
			}
			return scan.Result{Entries: []scan.Entry{{Project: ps[0], State: scan.State{Exists: true}}}}
		}, Pictures: noPictures{}})
		listOf(t, h)
		release = make(chan struct{})
		var wg sync.WaitGroup
		wg.Go(func() { ask(h, "POST", "/api/scan", "{}", nil) })
		synctest.Wait()
		if w := ask(h, "PUT", "/api/projects/sums%2B", good, nil); w.Code != 200 {
			t.Errorf("%d %s", w.Code, w.Body)
		}
		close(release)
		wg.Wait()
		if e := listOf(t, h).Entries[0]; e.Project.Status != "live" || len(e.Issues) != 1 {
			t.Errorf("the scan put the old values back: %+v", e)
		}
	})
}

func TestScansAreShared(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, _ := catalog.Open(t.TempDir())
		var scans atomic.Int32
		release := make(chan struct{})
		h := Handler(Parts{Store: s, Port: 7490, Scan: func(context.Context, []catalog.Project) scan.Result {
			scans.Add(1)
			<-release
			return scan.Result{}
		}, Pictures: noPictures{}})
		var wg sync.WaitGroup
		for range 2 {
			wg.Go(func() { ask(h, "POST", "/api/scan", "{}", nil) })
			wg.Go(func() { ask(h, "GET", "/api/projects", "", nil) })
		}
		synctest.Wait() // all four are waiting now
		if n := scans.Load(); n != 1 {
			t.Errorf("%d scans at once", n)
		}
		close(release)
		wg.Wait()
		ask(h, "GET", "/api/projects", "", nil)
		if n := scans.Load(); n != 1 {
			t.Errorf("%d scans, though the list was there", n)
		}
		ask(h, "POST", "/api/scan", "{}", nil)
		if n := scans.Load(); n != 2 {
			t.Errorf("asked to check again, %d scans", n)
		}
	})
}

func TestServeRefusesOtherAddresses(t *testing.T) {
	for _, a := range []string{"0.0.0.0:0", ":0", "[::]:0", "[::1]:0"} {
		l, err := net.Listen("tcp", a)
		if err != nil {
			continue // no IPv6 here
		}
		defer l.Close()
		if err := Serve(l, http.NotFoundHandler()); err == nil || !strings.Contains(err.Error(), "127.0.0.1") {
			t.Errorf("%s: %v", a, err)
		}
	}
}

// TestLicenses: the notices of everything that is in the program are in it too.
func TestLicenses(t *testing.T) {
	all, err := assets.ReadFile("assets/licenses.txt")
	if err != nil {
		t.Fatal(err)
	}
	if gpl, err := os.ReadFile("../../LICENSE"); err != nil || !strings.HasSuffix(string(all), string(gpl)) {
		t.Errorf("abgen's own license isn't there: %v", err)
	}
	mod, err := os.ReadFile("../../go.mod")
	if err != nil {
		t.Fatal(err)
	}
	found := regexp.MustCompile(`(?m)([a-z]+\.[a-z]+/\S+) v\d`).FindAllStringSubmatch(string(mod), -1)
	if len(found) < 4 {
		t.Fatalf("go.mod isn't understood: %q", found)
	}
	for _, m := range append(found, []string{"", "xterm.js"}) {
		if !strings.Contains(string(all), m[1]) {
			t.Errorf("%s is missing", m[1])
		}
	}
}

func TestPictures(t *testing.T) {
	s, _ := catalog.Open(t.TempDir())
	for name, p := range map[string]catalog.Project{
		"shown":  {Status: "live", Kind: "site", Domain: "a.example.org"},
		"login":  {Status: "live", Kind: "site", Domain: "b.example.org"},
		"paused": {Status: "paused", Kind: "site", Domain: "a.example.org"},
	} {
		p.Name = name
		if err := s.Save(p); err != nil {
			t.Fatal(err)
		}
	}
	file := filepath.Join(t.TempDir(), "x.png")
	os.WriteFile(file, []byte("\x89PNG\r\n\x1a\n"), 0o600)
	h := Handler(Parts{Store: s, Port: 7490, Scan: func(_ context.Context, ps []catalog.Project) (r scan.Result) {
		for _, p := range ps {
			r.Entries = append(r.Entries, scan.Entry{Project: p, State: scan.State{Exists: true, Site: &scan.Site{Up: true, Page: p.Name != "login"}}})
		}
		return r
	}, Pictures: onePicture(file)})
	if w := ask(h, "GET", "/pictures/shown", "", nil); w.Code != 404 {
		t.Errorf("before the first scan: %d", w.Code)
	}
	listOf(t, h)
	for name, want := range map[string]int{"shown": 200, "login": 404, "paused": 404, "nothing": 404} {
		w := ask(h, "GET", "/pictures/"+name, "", nil)
		if w.Code != want || want == 200 && w.Header().Get("Content-Type") != "image/png" {
			t.Errorf("%s: %d %s, want %d", name, w.Code, w.Header().Get("Content-Type"), want)
		}
	}
}

// TestScriptsShareNames: the page's scripts share one space for names. If two of
// them declare the same one, the browser drops the whole second file.
func TestScriptsShareNames(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("needs node")
	}
	page, err := assets.ReadFile("assets/index.html")
	if err != nil {
		t.Fatal(err)
	}
	var all []byte
	files := regexp.MustCompile(`<script src="(\w+\.js)"`).FindAllSubmatch(page, -1)
	for _, f := range files {
		b, err := assets.ReadFile("assets/" + string(f[1]))
		if err != nil {
			t.Fatal(err)
		}
		all = append(all, b...)
	}
	// Of two functions with one name, the browser silently takes the later one.
	seen := map[string]bool{}
	for _, f := range regexp.MustCompile(`(?m)^(?:async )?function (\w+)`).FindAllSubmatch(all, -1) {
		if seen[string(f[1])] {
			t.Errorf("there are two functions %s", f[1])
		}
		seen[string(f[1])] = true
	}
	file := filepath.Join(t.TempDir(), "all.js")
	if err := os.WriteFile(file, all, 0o600); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command(node, "--check", file).CombinedOutput(); err != nil || len(files) < 5 {
		t.Errorf("%d files: %s", len(files), out)
	}
}
