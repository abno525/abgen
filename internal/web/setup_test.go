package web

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/abno525/abgen/internal/catalog"
	"github.com/abno525/abgen/internal/setup"
)

type fakeSetup struct {
	did []string
	err error
}

func (f *fakeSetup) say(words ...string) error {
	f.did = append(f.did, strings.Join(words, " "))
	return f.err
}
func (f *fakeSetup) Look(_ context.Context, part string) (setup.Part, bool) {
	return setup.Part{State: "todo", Note: "Hello.", Next: "programs"}, part == "git"
}
func (f *fakeSetup) Plan(what string) setup.Plan {
	return setup.Plan{Names: []string{"Git"}, Command: "sudo install " + what}
}
func (f *fakeSetup) Install(what string) error { return f.say("install", what) }
func (f *fakeSetup) Job() setup.Job            { return setup.Job{What: "claude", Output: "half done"} }
func (f *fakeSetup) Connect() (setup.Login, error) {
	return setup.Login{Code: "AB12-CD34"}, f.say("connect")
}
func (f *fakeSetup) Login() setup.Login { return setup.Login{Code: "AB12-CD34", Ended: true} }
func (f *fakeSetup) Cancel()            { f.say("cancel") }
func (f *fakeSetup) Who(context.Context) (string, string) {
	return "Ann", "ann@example.org"
}
func (f *fakeSetup) Introduce(_ context.Context, name, email string) error {
	return f.say("introduce", name, email)
}
func (f *fakeSetup) Keep(_ context.Context, what, key string) error { return f.say("keep", what, key) }
func (f *fakeSetup) Forget(what string) error                       { return f.say("forget", what) }
func (f *fakeSetup) Settings() Settings {
	return Settings{Projects: "~/Projects", First: true}
}
func (f *fakeSetup) Change(_ context.Context, projects, domain string) error {
	return f.say("change", projects, domain)
}

func setupSettings(t *testing.T) (http.Handler, *fakeSetup, *fakeNotes) {
	t.Helper()
	s, err := catalog.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	f, start := &fakeSetup{}, &fakeNotes{quiet: true}
	return Handler(Parts{Store: s, Port: 7490, Setup: f, Owner: f, Start: start}), f, start
}

func TestSettingsRoutes(t *testing.T) {
	t.Parallel()
	h, f, start := setupSettings(t)
	for _, c := range []struct{ method, path, body, answer, did string }{
		{"GET", "/api/settings", "", `{"projects":"~/Projects","domain":"","first":true}`, ""},
		{"PUT", "/api/settings", `{"projects":"~/Code","domain":"example.org"}`, `{}`, "change ~/Code example.org"},
		{"GET", "/api/setup/git", "", `{"state":"todo","note":"Hello.","next":"programs"}`, ""},
		{"GET", "/api/setup/plan/claude", "", `{"names":["Git"],"command":"sudo install claude"}`, ""},
		{"GET", "/api/setup/job", "", `{"what":"claude","output":"half done","ended":false}`, ""},
		{"POST", "/api/setup/job", `{"what":"claude"}`, `{"what":"claude","output":"half done","ended":false}`, "install claude"},
		{"POST", "/api/setup/github/login", `{}`, `{"code":"AB12-CD34","address":"","ended":false}`, "connect"},
		{"GET", "/api/setup/github/login", "", `{"code":"AB12-CD34","address":"","ended":true}`, ""},
		{"DELETE", "/api/setup/github/login", "", `{}`, "cancel"},
		{"GET", "/api/setup/git/who", "", `{"email":"ann@example.org","name":"Ann"}`, ""},
		{"PUT", "/api/setup/git/who", `{"name":"Ann","email":"a@b.c"}`, `{}`, "introduce Ann a@b.c"},
		{"PUT", "/api/setup/keys/deepseek", `{"key":"sk"}`, `{}`, "keep deepseek sk"},
		{"DELETE", "/api/setup/keys/deepseek", "", `{}`, "forget deepseek"},
		{"GET", "/api/setup/start", "", `{"on":false}`, ""},
		{"PUT", "/api/setup/start", `{"on":true}`, `{"on":true}`, ""},
	} {
		f.did = nil
		if r := ask(h, c.method, c.path, c.body, nil); r.Code != 200 || strings.TrimSpace(r.Body.String()) != c.answer || strings.Join(f.did, "|") != c.did {
			t.Errorf("%s %s: %d %s %q", c.method, c.path, r.Code, r.Body, f.did)
		}
	}
	if r := ask(h, "GET", "/api/setup/weather", "", nil); r.Code != 404 {
		t.Errorf("no such part: %d", r.Code)
	}
	f.err, start.err = errors.New("no way"), errors.New("no way")
	for path, body := range map[string]string{"POST /api/setup/job": `{"what":"claude"}`, "POST /api/setup/github/login": `{}`, "PUT /api/setup/git/who": `{}`,
		"PUT /api/setup/keys/deepseek": `{}`, "DELETE /api/setup/keys/deepseek": "", "PUT /api/setup/start": `{"on":false}`, "PUT /api/settings": `{}`} {
		method, path, _ := strings.Cut(path, " ")
		if r := ask(h, method, path, body, nil); r.Code < 400 || !strings.Contains(r.Body.String(), "no way") {
			t.Errorf("%s %s: %d %s", method, path, r.Code, r.Body)
		}
	}
}

func TestOnlyThePanelSetsUp(t *testing.T) {
	t.Parallel()
	h, f, _ := setupSettings(t)
	for _, path := range []string{"POST /api/setup/job", "POST /api/setup/github/login", "PUT /api/setup/git/who", "PUT /api/setup/keys/deepseek", "DELETE /api/setup/keys/deepseek", "PUT /api/setup/start", "PUT /api/settings"} {
		method, path, _ := strings.Cut(path, " ")
		r := ask(h, method, path, `{}`, func(r *http.Request) { r.Header.Set("Origin", "http://p7500.abgen.localhost:7490") })
		if r.Code != 403 || len(f.did) > 0 {
			t.Errorf("%s %s from a preview: %d %q", method, path, r.Code, f.did)
		}
	}
}
