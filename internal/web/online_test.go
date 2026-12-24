package web

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/abno525/abgen/internal/catalog"
	"github.com/abno525/abgen/internal/cloudflare"
	"github.com/abno525/abgen/internal/deploy"
	"github.com/abno525/abgen/internal/push"
	"github.com/abno525/abgen/internal/scan"
)

// fakeOnline stands for everything that isn't on this PC.
type fakeOnline struct {
	token string
	err   error
	did   []string
	job   *deploy.Job
	order any
	links []deploy.Link
}

func (f *fakeOnline) note(ctx context.Context, s string) error {
	f.did = append(f.did, s)
	if ctx.Done() != nil {
		return errors.New("a closed tab would cut this short")
	}
	return f.err
}
func (f *fakeOnline) Has() bool { return f.token != "" }
func (f *fakeOnline) Save(_ context.Context, token string) error {
	if f.err == nil {
		f.token = token
	}
	return f.err
}
func (f *fakeOnline) Workers(context.Context) ([]cloudflare.Worker, error) {
	return []cloudflare.Worker{{Name: "zeta"}, {Name: "elk", Hosts: []string{"elk.example.org"}}}, f.err
}
func (f *fakeOnline) Plan(_ context.Context, name string) (deploy.Plan, error) {
	return deploy.Plan{ID: "7", Worker: name, Warnings: []string{"careful"}}, f.err
}
func (f *fakeOnline) Start(ctx context.Context, name string, o deploy.Order) {
	if f.note(ctx, "deploy "+name) != nil {
		f.did = append(f.did, "cut short")
	}
	f.order, f.job = o, &deploy.Job{Output: "hello"}
}
func (f *fakeOnline) Job(string) (deploy.Job, bool) {
	if f.job == nil {
		return deploy.Job{}, false
	}
	return *f.job, true
}
func (f *fakeOnline) Stop(name string) error { f.did = append(f.did, "stop "+name); return f.err }
func (f *fakeOnline) FrontPage(context.Context) ([]deploy.Link, error) {
	return []deploy.Link{{Title: "Blog", URL: "https://blog.example.org"}}, f.err
}
func (f *fakeOnline) AddLink(ctx context.Context, l deploy.Link) ([]deploy.Link, error) {
	return []deploy.Link{l}, f.note(ctx, "add "+l.Title+" "+l.URL)
}
func (f *fakeOnline) RemoveLink(ctx context.Context, address string) ([]deploy.Link, error) {
	return []deploy.Link{}, f.note(ctx, "remove "+address)
}
func (f *fakeOnline) Look(_ context.Context, name string) (push.Look, error) {
	return push.Look{ID: "9", Repo: "me/" + name, Secrets: []string{"a.js: an API key"}}, f.err
}
func (f *fakeOnline) Push(ctx context.Context, name string, o push.Order) (string, error) {
	f.order = o
	return "https://github.com/me/" + name, f.note(ctx, "push "+name)
}

func setupOnline(t *testing.T) (http.Handler, *fakeOnline, *catalog.Store) {
	t.Helper()
	s, err := catalog.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	s.Save(catalog.Project{Name: "zeta", Status: "live", Kind: "site"})
	f, looks := &fakeOnline{}, 0
	entry := func(p catalog.Project) scan.Entry { return scan.Entry{Project: p, State: scan.State{Exists: true}} }
	return Handler(Parts{Store: s, Port: 7490, Pictures: noPictures{}, Boxes: &fakeBoxes{open: map[string]int{"zeta": 7500}}, Machines: &fakeMachines{},
		Scan: func(_ context.Context, ps []catalog.Project) scan.Result {
			return scan.Result{Entries: []scan.Entry{{Project: catalog.Project{Name: "fresh"}, New: true, State: scan.State{Exists: true}}, entry(ps[0])}}
		},
		Look: func(_ context.Context, p catalog.Project) scan.Entry {
			looks++
			e := entry(p)
			e.State.Git.Unpushed = looks
			return e
		},
		Deployer: f, Cloud: f, Pusher: f, Front: "example.org"}), f, s
}

func TestCloudflare(t *testing.T) {
	t.Parallel()
	h, f, _ := setupOnline(t)
	var got struct {
		Ready                  bool
		NewToken, Front, Error string
		Links                  []deploy.Link
		Strays                 []cloudflare.Worker
	}
	look := func() string {
		got.Links, got.Strays, got.Error = nil, nil, ""
		w := press(h, "GET", "/api/cloudflare")
		if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil || w.Code != 200 {
			t.Fatal(w.Code, err)
		}
		return w.Body.String()
	}
	if look(); got.Ready || got.NewToken != cloudflare.NewToken || got.Strays != nil {
		t.Errorf("without a token: %+v", got)
	}
	f.err = errors.New("Cloudflare says: no")
	if w := ask(h, "PUT", "/api/cloudflare", `{"token":"the-token"}`, nil); w.Code != 409 || !strings.Contains(w.Body.String(), "says: no") || strings.Contains(w.Body.String(), "the-token") {
		t.Errorf("%d %s", w.Code, w.Body)
	}
	f.err = nil
	if w := ask(h, "PUT", "/api/cloudflare", `{"token":"the-token"}`, nil); w.Code != 200 || strings.Contains(w.Body.String(), "the-token") || f.token != "the-token" {
		t.Errorf("%d %s", w.Code, w.Body)
	}
	if s := look(); !got.Ready || got.Front != "example.org" || len(got.Links) != 1 || len(got.Strays) != 1 || got.Strays[0].Name != "elk" || strings.Contains(s, "the-token") {
		t.Errorf("with one: %+v", got)
	}
	f.err = errors.New("offline")
	if look(); !got.Ready || !strings.Contains(got.Error, "offline") {
		t.Errorf("offline: %+v", got)
	}
}

func TestDeploying(t *testing.T) {
	t.Parallel()
	h, f, _ := setupOnline(t)
	f.err = cloudflare.ErrNoToken
	if w := press(h, "GET", "/api/deploy/zeta/plan"); w.Code != 428 {
		t.Errorf("without a token: %d %s", w.Code, w.Body)
	}
	f.err = nil
	if w := press(h, "GET", "/api/deploy/zeta/plan"); w.Code != 200 || !strings.Contains(w.Body.String(), `"careful"`) || strings.Contains(w.Body.String(), "ecipe") {
		t.Errorf("%d %s", w.Code, w.Body)
	}
	if w := press(h, "GET", "/api/deploy/zeta"); strings.TrimSpace(w.Body.String()) != "{}" {
		t.Errorf("never deployed: %s", w.Body)
	}
	if w := ask(h, "POST", "/api/deploy/nobody", `{"seen":"7"}`, nil); w.Code != 404 || f.job != nil {
		t.Errorf("no such project: %d", w.Code)
	}
	if w := ask(h, "POST", "/api/deploy/zeta", `{"seen":"7","noTests":true}`, nil); w.Code != 200 || !strings.Contains(w.Body.String(), "hello") || f.order != (deploy.Order{Seen: "7", NoTests: true}) {
		t.Errorf("%d %s %+v", w.Code, w.Body, f.order)
	}
	if w := press(h, "GET", "/api/deploy/zeta"); !strings.Contains(w.Body.String(), "hello") {
		t.Errorf("under way: %s", w.Body)
	}
	if w := press(h, "DELETE", "/api/deploy/zeta"); w.Code != 200 {
		t.Errorf("%d", w.Code)
	}
	if got := strings.Join(f.did, ", "); got != "deploy zeta, stop zeta" {
		t.Error(got)
	}
}

func TestLinksAndPush(t *testing.T) {
	t.Parallel()
	h, f, _ := setupOnline(t)
	for _, c := range []struct{ method, path, body, answer string }{
		{"PUT", "/api/links", `{"title":"Zeta","url":"https://zeta.example.org/"}`, `"Zeta"`},
		{"DELETE", "/api/links?url=https%3A%2F%2Fzeta.example.org%2F", `{}`, `[]`},
		{"GET", "/api/push/zeta", `{}`, `"a.js: an API key"`},
		{"POST", "/api/push/zeta", `{"seen":"9","branches":["main"]}`, `"address":"https://github.com/me/zeta"`},
	} {
		if w := ask(h, c.method, c.path, c.body, nil); w.Code != 200 || !strings.Contains(w.Body.String(), c.answer) {
			t.Errorf("%s %s: %d %s", c.method, c.path, w.Code, w.Body)
		}
	}
	if got := strings.Join(f.did, ", "); got != "add Zeta https://zeta.example.org/, remove https://zeta.example.org/, push zeta" {
		t.Error(got)
	}
	f.err = push.Changed
	if w := ask(h, "POST", "/api/push/zeta", `{"seen":"9"}`, nil); w.Code != 409 {
		t.Errorf("changed: %d", w.Code)
	}
	f.err = errors.New("no")
	if w := ask(h, "POST", "/api/push/zeta", `{"seen":"9"}`, nil); w.Code != 502 {
		t.Errorf("failed: %d", w.Code)
	}
}

func TestOnlyThePanelDeploys(t *testing.T) {
	t.Parallel()
	h, f, _ := setupOnline(t)
	for _, c := range [][2]string{{"POST", "/api/deploy/zeta"}, {"DELETE", "/api/deploy/zeta"}, {"PUT", "/api/cloudflare"}, {"PUT", "/api/links"}, {"DELETE", "/api/links?url=x"}, {"POST", "/api/push/zeta"}} {
		if w := ask(h, c[0], c[1], `{}`, func(r *http.Request) { r.Header.Set("Origin", "http://zeta.localhost:7500") }); w.Code != 403 {
			t.Errorf("%v from a preview: %d", c, w.Code)
		}
	}
	for _, p := range []string{"/api/cloudflare", "/api/deploy/zeta/plan", "/api/push/zeta", "/api/projects/zeta"} {
		if w := ask(h, "GET", p, "", func(r *http.Request) { r.Header.Set("Sec-Fetch-Site", "same-site") }); w.Code != 403 {
			t.Errorf("%s from a preview: %d", p, w.Code)
		}
	}
	if len(f.did) > 0 || f.token != "" {
		t.Errorf("did %v", f.did)
	}
}

func TestLookAgain(t *testing.T) {
	t.Parallel()
	h, _, s := setupOnline(t)
	press(h, "GET", "/api/projects") // a scan that comes later is newer than any look
	var e scan.Entry
	if w := press(h, "GET", "/api/projects/zeta"); w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &e) != nil || e.State.Git.Unpushed != 1 || e.New {
		t.Errorf("%d %s", w.Code, w.Body)
	}
	if w := press(h, "GET", "/api/projects/fresh"); json.Unmarshal(w.Body.Bytes(), &e) != nil || !e.New || e.State.Git.Unpushed != 2 {
		t.Errorf("a new folder: %+v", e)
	}
	if w := press(h, "GET", "/api/projects/nobody"); w.Code != 404 {
		t.Errorf("%d", w.Code)
	}
	var l struct{ Entries []scan.Entry }
	json.Unmarshal(press(h, "GET", "/api/projects").Body.Bytes(), &l)
	if len(l.Entries) != 2 || l.Entries[0].State.Git.Unpushed != 2 || l.Entries[1].State.Git.Unpushed != 1 {
		t.Errorf("the list still has the old look: %+v", l.Entries)
	}
	s.Edit("zeta", func(p *catalog.Project) error { p.Status = "paused"; return nil })
	if json.Unmarshal(press(h, "GET", "/api/projects/zeta").Body.Bytes(), &e); e.Project.Status != "paused" {
		t.Errorf("the catalog as it was: %+v", e.Project)
	}
}

// TestNoFrontPage: most people have no page with links to their projects.
func TestNoFrontPage(t *testing.T) {
	t.Parallel()
	s, err := catalog.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	f := &fakeOnline{token: "x"}
	h := Handler(Parts{Store: s, Port: 7490, Scan: func(context.Context, []catalog.Project) scan.Result { return scan.Result{} }, Deployer: f, Cloud: f, Pusher: f})
	if r := ask(h, "GET", "/api/cloudflare", "", nil); r.Code != 200 || strings.Contains(r.Body.String(), "Blog") || !strings.Contains(r.Body.String(), `"ready":true`) {
		t.Errorf("%d %s", r.Code, r.Body)
	}
}
