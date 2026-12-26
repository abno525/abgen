package main

import (
	"context"
	"errors"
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
func newPanel(t *testing.T) *panel { return panelAt(t, t.TempDir()) }

func panelAt(t *testing.T, home string) *panel {
	t.Helper()
	bin := t.TempDir()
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
	program(t, "podman", "echo '"+ps+"'\n")
}

// program puts a script in the place of a program. The one before may be running
// right now, and Linux doesn't let anybody write into that.
func program(t *testing.T, name, script string) {
	t.Helper()
	at := filepath.Join(os.Getenv("PATH"), name)
	if err := errors.Join(os.WriteFile(at+".new", []byte("#!/bin/sh\n"+script), 0o755), os.Rename(at+".new", at)); err != nil {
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
	hangs := "case $1 in stop) while [ ! -e " + goOn + " ]; do /bin/sleep 0.02; done;; *) echo '[]';; esac\n"
	program(t, "podman", hangs)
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

	os.Remove(goOn)
	program(t, "git", "while [ ! -e "+goOn+" ]; do /bin/sleep 0.02; done; exit 1\n")
	go p.ask("POST", "/api/projects", `{"name":"slow","idea":"x","template":"blank"}`)
	until("nothing is created", p.maker.Busy)
	change(`{"projects":"~/Code","domain":"example.org"}`, "being created")
	os.WriteFile(goOn, nil, 0o600)
	until("it is created for ever", func() bool { return !p.maker.Busy() })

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
	home := t.TempDir()
	file := home + "/.config/abgen/settings.toml"
	write(t, file, "links = 'abc'\ncatalog = '~/list'\n")
	p := panelAt(t, home)
	if code, got := p.ask("PUT", "/api/settings", `{"projects":"~/Projects","domain":"example.org"}`); code != 200 {
		t.Fatalf("%d %s", code, got)
	}
	if _, got := p.ask("GET", "/api/cloudflare", ""); !strings.Contains(got, `"front":"example.org"`) {
		t.Errorf("the front page: %s", got)
	}
	is := func(what string, want settings.Settings) {
		t.Helper()
		if s, _, err := settings.Read(file, home); err != nil || s != want {
			t.Errorf("%s: %+v %v", what, s, err)
		}
	}
	is("the page doesn't know these, and must not lose them", settings.Settings{Projects: home + "/Projects", Domain: "example.org", Links: "abc", Catalog: home + "/list"})
	// The owner writes in the file while abgen runs.
	write(t, file, "domain = 'example.com'\nlinks = 'def'\n")
	if code, got := p.ask("PUT", "/api/settings", `{"projects":"~/Code","domain":"example.org"}`); code != 200 {
		t.Fatalf("%d %s", code, got)
	}
	is("only the folder was changed on the page", settings.Settings{Projects: home + "/Code", Domain: "example.com", Links: "def"})
	write(t, file, "projects = '~/Hand'\n")
	if code, got := p.ask("PUT", "/api/settings", `{"projects":"~/Code","domain":"example.net"}`); code != 200 {
		t.Fatalf("%d %s", code, got)
	}
	is("only the domain was changed on the page", settings.Settings{Projects: home + "/Hand", Domain: "example.net"})
	const wrong = "domian = 'example.com'\n"
	write(t, file, wrong)
	if code, got := p.ask("PUT", "/api/settings", `{"projects":"~/Code","domain":""}`); code != 409 || !strings.Contains(got, "domian") {
		t.Errorf("a mistake in the file: %d %s", code, got)
	}
	if b, _ := os.ReadFile(file); string(b) != wrong {
		t.Errorf("what the owner wrote is gone: %s", b)
	}
}

// With -root, the panel can show a folder that the file can't have. abgen
// wouldn't start with that any more.
func TestOddRoot(t *testing.T) {
	p := newPanel(t)
	s := p.set
	s.Projects = p.home + "/.hidden"
	p.mu.Lock()
	err := p.build(s)
	p.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	if code, got := p.ask("PUT", "/api/settings", `{"projects":"~/.hidden","domain":""}`); code != 409 || !strings.Contains(got, "hidden") {
		t.Errorf("%d %s", code, got)
	}
	if _, first, err := settings.Read(p.file(), p.home); !first || err != nil {
		t.Errorf("it was saved: %v", err)
	}
}

func write(t *testing.T, file, text string) {
	t.Helper()
	if err := errors.Join(os.MkdirAll(filepath.Dir(file), 0o755), os.WriteFile(file, []byte(text), 0o600)); err != nil {
		t.Fatal(err)
	}
}

// Projects of the same name in two folders have nothing to do with each other.
func TestFolders(t *testing.T) {
	p := newPanel(t)
	to := func(folder, own string) {
		t.Helper()
		if code, got := p.ask("PUT", "/api/settings", `{"projects":"`+folder+`","domain":""}`); code != 200 {
			t.Fatalf("%s: %d %s", folder, code, got)
		}
		if want := filepath.Join(p.data, own); p.own != want || p.boxes.Data != want || p.boxes.Catalog != want+"/catalog" || p.machines.File != want+"/ssh.json" {
			t.Errorf("%s: %s, want %s", folder, p.own, want)
		}
	}
	idea := func(name string) {
		t.Helper()
		if code, got := p.ask("POST", "/api/ideas", `{"name":"`+name+`","idea":"x","template":"page"}`); code != 200 && code != 201 {
			t.Fatalf("%d %s", code, got)
		}
	}
	list := func(want string) {
		t.Helper()
		all, _ := p.store.List()
		got := ""
		for _, c := range all {
			got += c.Name + " "
		}
		if got != want {
			t.Errorf("the list has %q, want %q", got, want)
		}
	}
	idea("first") // before there is a folder at all
	to("~/Code", ".")
	list("first ")
	os.MkdirAll(p.home+"/Code/iss", 0o755)
	os.MkdirAll(p.data+"/homes/iss", 0o755)
	was := p.store
	if code, _ := p.ask("PUT", "/api/settings", `{"projects":"~/Code","domain":"example.org"}`); code != 200 || p.store != was {
		t.Error("two stores for one list")
	}
	to("~/Other", "folders/2")
	list("")
	idea("second")
	to("~/Code", ".")
	list("first ")
	to("~/Third", "folders/3")
	to("~/Other", "folders/2")
	list("second ")
	to("~/Code", ".")
	os.Rename(p.home+"/Code", p.home+"/Work")
	to("~/Work", ".") // it was renamed
	list("first ")
	os.Symlink(p.home+"/Work", p.home+"/W")
	to("~/W", ".")
	to("~/Work", ".")
	os.Remove(p.home + "/W")
	os.Rename(p.home+"/Work", p.home+"/unplugged")
	to("~/New", "folders/4") // nothing of it is there
	os.Rename(p.home+"/unplugged", p.home+"/Work")
	to("~/Work", ".")
	list("first ")

	// The same after a restart, also when the file was changed by hand.
	write(t, p.file(), "projects = '~/Other'\n")
	if q := panelAt(t, p.home); q.own != p.data+"/folders/2" {
		t.Errorf("after a restart: %s", q.own)
	}
	if own, err := p.place(p.home+"/Fifth", false); err != nil || own != p.data+"/folders/5" {
		t.Errorf("%s %v", own, err)
	}
	if b, _ := os.ReadFile(p.data + "/places.json"); strings.Contains(string(b), "Fifth") {
		t.Error("just looking changed something")
	}
	write(t, p.data+"/places.json", "{broken")
	if _, err := p.place(p.home+"/Work", true); err == nil || !strings.Contains(err.Error(), "places.json") {
		t.Errorf("a broken file looks like an empty one: %v", err)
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
