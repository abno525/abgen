package web

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/abno525/abgen/internal/catalog"
	"github.com/abno525/abgen/internal/create"
	"github.com/abno525/abgen/internal/scan"
	"github.com/abno525/abgen/templates"
)

// fakeMaker only writes to the catalog.
type fakeMaker struct {
	store *catalog.Store
	asked create.Order
	note  string
	err   error
}

func (f *fakeMaker) Check(_ context.Context, o create.Order) create.Answer {
	f.asked = o
	return create.Answer{Name: "iss", Note: "iss.example.org is free."}
}
func (f *fakeMaker) Create(ctx context.Context, o create.Order) (catalog.Project, string, error) {
	f.asked = o
	if f.err != nil {
		return catalog.Project{}, "", f.err
	}
	if ctx.Done() != nil {
		return catalog.Project{}, "", errors.New("a closed tab would cut this short")
	}
	if o.From != "" {
		f.store.Drop(o.From)
	}
	p := catalog.Project{Name: o.Name, Purpose: o.Idea, Status: "active", Kind: "site"}
	return p, f.note, f.store.Save(p)
}
func (f *fakeMaker) Keep(o create.Order) (catalog.Project, error) {
	f.asked = o
	p := catalog.Project{Name: o.Name, Purpose: o.Idea, Status: "idea", Kind: "site"}
	return p, errors.Join(f.err, f.store.Save(p))
}

type making struct {
	http.Handler
	maker    *fakeMaker
	boxes    *fakeBoxes
	machines fakeMachines
	scans    chan struct{} // if set, a scan waits for it
	begun    chan struct{}
}

func setupMaking(t *testing.T) *making {
	t.Helper()
	s, err := catalog.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	s.Save(catalog.Project{Name: "zoo", Status: "idea", Kind: "tool"})
	m := &making{maker: &fakeMaker{store: s}, boxes: &fakeBoxes{open: map[string]int{}}, begun: make(chan struct{}, 9)}
	look := func(_ context.Context, p catalog.Project) scan.Entry {
		return scan.Entry{Project: p, State: scan.State{Exists: p.Status != "idea"}}
	}
	m.Handler = Handler(Parts{Store: s, Port: 7490, Boxes: m.boxes, Machines: &m.machines, Maker: m.maker, Look: look, Scan: func(ctx context.Context, ps []catalog.Project) (r scan.Result) {
		m.begun <- struct{}{}
		if m.scans != nil {
			<-m.scans
		}
		for _, p := range ps {
			r.Entries = append(r.Entries, look(ctx, p))
		}
		return r
	}})
	return m
}

func namesOf(t *testing.T, h http.Handler) string {
	t.Helper()
	var out []string
	for _, e := range listOf(t, h).Entries {
		out = append(out, e.Project.Name+" "+e.Project.Status)
	}
	return strings.Join(out, ", ")
}

func TestNames(t *testing.T) {
	m := setupMaking(t)
	w := ask(m, "GET", "/api/names?idea=ISS+%26+more&name=x&template=worker&from=zoo&github=1", "", nil)
	if want := (create.Order{Idea: "ISS & more", Name: "x", Template: "worker", From: "zoo", GitHub: true}); w.Code != 200 || m.maker.asked != want {
		t.Errorf("%d %+v", w.Code, m.maker.asked)
	}
	if s := strings.TrimSpace(w.Body.String()); s != `{"name":"iss","note":"iss.example.org is free."}` {
		t.Error(s)
	}
}

func TestCreate(t *testing.T) {
	m := setupMaking(t)
	m.maker.note = "Only here."
	if s := namesOf(t, m); s != "zoo idea" {
		t.Fatal(s)
	}
	w := ask(m, "POST", "/api/projects", `{"name":"iss","idea":"Tonight's passes","template":"worker","from":"zoo","github":true}`, func(r *http.Request) {
		ctx, cancel := context.WithCancel(r.Context())
		t.Cleanup(cancel)
		*r = *r.WithContext(ctx)
	})
	var got struct {
		Entry scan.Entry
		Note  string
	}
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil || w.Code != 200 || got.Note != "Only here." || got.Entry.Project.Name != "iss" || !got.Entry.State.Exists || got.Entry.New {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	if len(m.boxes.began) != 1 || !strings.HasPrefix(m.boxes.began[0], "iss: ") || !strings.Contains(m.boxes.began[0], "Tonight's passes") || !strings.Contains(m.boxes.began[0], "Worker template") {
		t.Errorf("began: %q", m.boxes.began)
	}
	if s := namesOf(t, m); s != "iss active" { // the idea lives on in it
		t.Error(s)
	}
	if w := ask(m, "POST", "/api/work/iss", "", nil); w.Code != 200 {
		t.Errorf("can't be opened: %d %s", w.Code, w.Body)
	}
	// Without an idea, Claude waits for the first word.
	ask(m, "POST", "/api/projects", `{"name":"bare","idea":" ","template":"blank"}`, nil)
	if len(m.boxes.began) != 2 || m.boxes.began[1] != "bare: " {
		t.Errorf("began: %q", m.boxes.began)
	}
}

func TestCreateRefused(t *testing.T) {
	m := setupMaking(t)
	m.maker.err = create.Taken("There is already a folder iss.")
	w := ask(m, "POST", "/api/projects", `{"name":"iss","template":"worker"}`, nil)
	if w.Code != 409 || !strings.Contains(w.Body.String(), "already a folder") || len(m.boxes.began) != 0 {
		t.Errorf("%d %s %q", w.Code, w.Body, m.boxes.began)
	}
	m.maker.err = errors.New("the disk is full")
	if w := ask(m, "POST", "/api/projects", `{"name":"iss","template":"worker"}`, nil); w.Code != 500 || !strings.Contains(w.Body.String(), "disk is full") {
		t.Errorf("%d %s", w.Code, w.Body)
	}
	for _, bad := range []string{`{`, `{"nme":"x"}`} {
		if w := ask(m, "POST", "/api/projects", bad, nil); w.Code != 400 {
			t.Errorf("%s: %d", bad, w.Code)
		}
	}
	if s := namesOf(t, m); s != "zoo idea" {
		t.Error(s)
	}
}

// The project is there, so what goes wrong afterwards must not hide it.
func TestCreateWithoutHome(t *testing.T) {
	m := setupMaking(t)
	m.maker.note, m.boxes.err = "One.", errors.New("no space")
	w := ask(m, "POST", "/api/projects", `{"name":"iss","template":"worker"}`, nil)
	if w.Code != 200 || !strings.Contains(w.Body.String(), "One. ") || !strings.Contains(w.Body.String(), "no space") {
		t.Errorf("%d %s", w.Code, w.Body)
	}
}

func TestCreateDuringScan(t *testing.T) {
	m := setupMaking(t)
	namesOf(t, m)
	<-m.begun
	m.scans = make(chan struct{})
	done := make(chan struct{})
	go func() { ask(m, "POST", "/api/scan", "", nil); close(done) }()
	<-m.begun
	if w := ask(m, "POST", "/api/projects", `{"name":"iss","template":"worker","from":"zoo"}`, nil); w.Code != 200 {
		t.Fatal(w.Body)
	}
	close(m.scans)
	<-done
	if s := namesOf(t, m); s != "iss active" {
		t.Errorf("after the scan: %s", s)
	}
}

// An idea that went on under another name disappears from the list. Saving
// another project at that moment must still answer with the right one.
func TestSaveAfterDrop(t *testing.T) {
	m := setupMaking(t)
	m.maker.store.Save(catalog.Project{Name: "zeta", Status: "active", Kind: "site"})
	namesOf(t, m)
	m.maker.store.Drop("zoo")
	w := ask(m, "PUT", "/api/projects/zeta", `{"purpose":"New","status":"active","kind":"site","domain":"","was":{"status":"active","kind":"site"}}`, nil)
	var got scan.Entry
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil || w.Code != 200 || got.Project.Name != "zeta" || got.Project.Purpose != "New" {
		t.Errorf("%d %s", w.Code, w.Body)
	}
}

func TestKeepIdea(t *testing.T) {
	m := setupMaking(t)
	namesOf(t, m)
	w := ask(m, "POST", "/api/ideas", `{"name":"iss","idea":"Passes"}`, nil)
	if w.Code != 200 || m.maker.asked.Idea != "Passes" {
		t.Errorf("%d %s", w.Code, w.Body)
	}
	if s := namesOf(t, m); s != "iss idea, zoo idea" || len(m.boxes.began) != 0 {
		t.Errorf("%s %q", s, m.boxes.began)
	}
	m.maker.err = create.Taken("There is already an idea called iss.")
	if w := ask(m, "POST", "/api/ideas", `{"name":"iss","idea":"Passes"}`, nil); w.Code != 409 {
		t.Errorf("%d %s", w.Code, w.Body)
	}
}

func TestTemplatesOnPage(t *testing.T) {
	page := ask(setupMaking(t), "GET", "/", "", func(r *http.Request) { r.Host = "abgen.localhost:7490" }).Body.String()
	var got, want []string
	for _, m := range regexp.MustCompile(`name="template" value="(\w+)"[^>]*> ?(\w+)`).FindAllStringSubmatch(page, -1) {
		got = append(got, m[1]+" "+m[2])
	}
	for _, x := range templates.All {
		want = append(want, x.ID+" "+x.Name)
	}
	if !slices.Equal(got, want) {
		t.Errorf("%q, want %q", got, want)
	}
}
