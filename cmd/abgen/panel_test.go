package main

import (
	"context"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/abno525/abgen/internal/deploy"
	"github.com/abno525/abgen/internal/settings"
)

// newPanel is one on a PC where only podman is, and nothing is open.
func newPanel(t *testing.T) *panel {
	t.Helper()
	home, bin := t.TempDir(), t.TempDir()
	t.Setenv("PATH", bin)
	t.Setenv("XDG_RUNTIME_DIR", "")
	podman(t, "[]")
	p := &panel{home: home, keys: home + "/.config/abgen", data: home + "/.local/share/abgen", trash: home + "/trash", port: 7490}
	s, first, err := settings.Read(p.file(), home)
	if err != nil {
		t.Fatal(err)
	}
	ctx, stop := context.WithCancel(context.Background())
	if err := p.start(ctx, s, first); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { stop(); p.end() })
	return p
}

func podman(t *testing.T, ps string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(os.Getenv("PATH"), "podman"), []byte("#!/bin/sh\necho '"+ps+"'\n"), 0o755); err != nil {
		t.Fatal(err)
	}
}

func (p *panel) ask(method, path, body string) (int, string) {
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	r.Host = "abgen.localhost:7490"
	r.Header.Set("Origin", "http://abgen.localhost:7490")
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("X-Abgen", "1")
	w := httptest.NewRecorder()
	p.ServeHTTP(w, r)
	return w.Code, strings.TrimSpace(w.Body.String())
}

func TestChangeSettings(t *testing.T) {
	p := newPanel(t)
	is := func(want string) {
		t.Helper()
		if code, got := p.ask("GET", "/api/settings", ""); code != 200 || got != want {
			t.Errorf("%d %s, want %s", code, got, want)
		}
	}
	is(`{"projects":"~/Projects","domain":"","first":true}`)
	if _, err := os.Stat(p.home + "/Projects"); err == nil {
		t.Error("the folder is made before the owner saw where")
	}
	if code, got := p.ask("GET", "/api/projects", ""); code != 200 || !strings.Contains(got, `"entries":[]`) {
		t.Errorf("a new panel: %d %s", code, got)
	}
	if code, got := p.ask("PUT", "/api/settings", `{"projects":"~/Projects","domain":""}`); code != 200 {
		t.Fatalf("%d %s", code, got)
	}
	is(`{"projects":"~/Projects","domain":""}`)

	os.MkdirAll(p.home+"/Code/iss", 0o755)
	if code, got := p.ask("PUT", "/api/settings", `{"projects":"~/Code","domain":"https://Example.org"}`); code != 200 {
		t.Fatalf("%d %s", code, got)
	}
	is(`{"projects":"~/Code","domain":"example.org"}`)
	if p.boxes.Root != p.home+"/Code" || p.deployer.Root != p.home+"/Code" || p.machines.Root != p.home+"/Code" {
		t.Error("projects would be opened in the old folder")
	}
	if _, got := p.ask("GET", "/api/cloudflare", ""); !strings.Contains(got, `"front":""`) {
		t.Errorf("a domain alone is no front page: %s", got)
	}
	if _, got := p.ask("GET", "/api/projects", ""); !strings.Contains(got, `"name":"iss"`) {
		t.Errorf("the other folder counts at once: %s", got)
	}
	if s, first, err := settings.Read(p.file(), p.home); err != nil || first || s != (settings.Settings{Projects: p.home + "/Code", Domain: "example.org"}) {
		t.Errorf("after a restart: %+v %v %v", s, first, err)
	}

	for body, words := range map[string]string{
		`{"projects":"~","domain":""}`:                   "only for projects",
		`{"projects":"~/Code","domain":"x"}`:             "isn't a domain",
		`{"projects":"/proc/nowhere/x","domain":""}`:     "can't be made",
		`{"projects":"~/Code","domain":"","links":"no"}`: "unknown field",
	} {
		if code, got := p.ask("PUT", "/api/settings", body); code < 400 || !strings.Contains(got, words) {
			t.Errorf("%s: %d %s", body, code, got)
		}
	}
	is(`{"projects":"~/Code","domain":"example.org"}`)
	boxes := p.boxes
	podman(t, `[{"Image":"x","Labels":{"abgen":"iss","abgen.port":"7500"}}]`)
	if code, got := p.ask("PUT", "/api/settings", `{"projects":"~/Projects","domain":""}`); code != 409 || !strings.Contains(got, "iss is open") {
		t.Errorf("an open project works in its folder: %d %s", code, got)
	}
	if code, got := p.ask("PUT", "/api/settings", `{"projects":"~/Code","domain":""}`); code != 200 {
		t.Errorf("the domain can change: %d %s", code, got)
	}
	is(`{"projects":"~/Code","domain":""}`)
	if p.boxes != boxes {
		t.Error("open projects have nothing to do with the domain")
	}
}

// TestWhileBusy: a project that is being opened isn't in podman's list yet, and
// one that is being deployed may not be open at all.
func TestWhileBusy(t *testing.T) {
	p := newPanel(t)
	goOn := filepath.Join(p.home, "go")
	hangs := "#!/bin/sh\ncase $1 in stop) while [ ! -e " + goOn + " ]; do /bin/sleep 0.02; done;; *) echo '[]';; esac\n"
	os.WriteFile(filepath.Join(os.Getenv("PATH"), "podman"), []byte(hangs), 0o755)
	change := func(body, words string) {
		t.Helper()
		code, got := p.ask("PUT", "/api/settings", body)
		if words == "" && code != 200 || words != "" && (code != 409 || !strings.Contains(got, words)) {
			t.Errorf("%s: %d %s", body, code, got)
		}
	}
	until := func(what string, f func() bool) {
		t.Helper()
		for range 500 {
			if f() {
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
		t.Fatal(what)
	}
	go p.boxes.Stop(context.Background(), "iss")
	until("it doesn't stop", p.boxes.Busy)
	change(`{"projects":"~/Code","domain":""}`, "being opened or stopped")
	change(`{"projects":"~/Projects","domain":"example.org"}`, "") // that is nothing to them
	os.WriteFile(goOn, nil, 0o600)
	until("it stops for ever", func() bool { return !p.boxes.Busy() })

	wait := make(chan struct{})
	slow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { <-wait; w.WriteHeader(500) }))
	defer slow.Close()
	p.cloud.Base = slow.URL
	os.WriteFile(filepath.Join(p.keys, "cloudflare-token"), []byte("x"), 0o600)
	os.MkdirAll(p.home+"/Projects/iss", 0o755)
	os.WriteFile(p.home+"/Projects/iss/wrangler.jsonc", []byte("{}"), 0o600)
	p.deployer.Start(context.Background(), "iss", deploy.Order{})
	change(`{"projects":"~/Code","domain":"example.org"}`, "iss is being deployed")
	close(wait)
	until("it is deployed for ever", func() bool { return p.deployer.Busy() == "" })
	change(`{"projects":"~/Code","domain":"example.org"}`, "")
}

func TestKeepsTheRest(t *testing.T) {
	p := newPanel(t)
	p.mu.Lock()
	p.set.Links, p.set.Catalog = "abc", p.home+"/list"
	p.mu.Unlock()
	if code, got := p.ask("PUT", "/api/settings", `{"projects":"~/Projects","domain":"example.org"}`); code != 200 {
		t.Fatalf("%d %s", code, got)
	}
	if _, got := p.ask("GET", "/api/cloudflare", ""); !strings.Contains(got, `"front":"example.org"`) {
		t.Errorf("the front page: %s", got)
	}
	if s, _, _ := settings.Read(p.file(), p.home); s.Links != "abc" || s.Catalog != p.home+"/list" || s.Domain != "example.org" {
		t.Errorf("the page doesn't know these, and must not lose them: %+v", s)
	}
}

func TestAnswers(t *testing.T) {
	p := newPanel(t)
	s := httptest.NewServer(p)
	defer s.Close()
	port, _ := strconv.Atoi(s.URL[strings.LastIndex(s.URL, ":")+1:])
	p.port = port
	p.mu.Lock()
	err := p.build(p.set) // it answers only under its own address
	p.mu.Unlock()
	if err != nil || !p.answers() {
		t.Errorf("it runs: %v", err)
	}
	other := httptest.NewServer(http.NotFoundHandler())
	defer other.Close()
	port, _ = strconv.Atoi(other.URL[strings.LastIndex(other.URL, ":")+1:])
	if (&panel{port: port}).answers() || (&panel{port: 1}).answers() {
		t.Error("that isn't a panel")
	}
}

// TestNothingOfTheOwner: what others get says nothing about the PC on
// which it was made.
func TestNothingOfTheOwner(t *testing.T) {
	personal := regexp.MustCompile(`/home/[a-z]|\b[0-9a-f]{32}\b`)
	for _, dir := range []string{"cmd", "internal", "templates", "image"} {
		err := filepath.WalkDir("../../"+dir, func(path string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() || strings.HasSuffix(path, "_test.go") || strings.Contains(path, "/standin/") || strings.HasSuffix(path, "package-lock.json") {
				return err
			}
			b, err := os.ReadFile(path)
			if at := personal.FindIndex(b); at != nil {
				t.Errorf("%s: %q", path, b[max(0, at[0]-40):min(len(b), at[1]+20)])
			}
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
	}
}
