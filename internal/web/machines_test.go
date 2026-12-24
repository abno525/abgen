package web

import (
	"context"
	"encoding/json"
	"errors"
	"os/exec"
	"strings"
	"testing"

	"github.com/abno525/abgen/internal/box"
	"github.com/abno525/abgen/internal/machines"
)

// fakeMachines writes down what it is asked for.
type fakeMachines struct {
	did    []string
	note   string
	err    error
	script string
}

func (f *fakeMachines) say(words ...string) { f.did = append(f.did, strings.Join(words, " ")) }
func (f *fakeMachines) List() ([]machines.Machine, error) {
	return []machines.Machine{{Name: "workbox"}, {Name: "ann@x:22", Own: true}}, f.err
}
func (f *fakeMachines) Forget(name string) error   { f.say("forget", name); return f.err }
func (f *fakeMachines) Begin(project string) error { f.say("begin", project); return f.err }
func (f *fakeMachines) Tabs(project string) []box.Tab {
	if project != "zeta" {
		return nil
	}
	return []box.Tab{{ID: "ssh-1", Machine: "workbox", Kind: "claude", Agent: "waiting"}}
}
func (f *fakeMachines) New(project, machine, kind string) (string, error) {
	f.say("new", project, machine, kind)
	return "ssh-1", f.err
}
func (f *fakeMachines) Attach(project, tab string) (*exec.Cmd, error) {
	return exec.Command("sh", "-c", f.script), f.err
}
func (f *fakeMachines) Ended(project, tab string, code int) string {
	if code == 255 {
		return "There is no connection to workbox."
	}
	return ""
}
func (f *fakeMachines) Close(ctx context.Context, project, tab string) (string, error) {
	f.say("close", project, tab)
	return f.note, errors.Join(f.err, short(ctx))
}
func (f *fakeMachines) Paste(_ context.Context, project, tab string, b []byte) (string, error) {
	return "/far/" + string(b), f.err
}
func (f *fakeMachines) Access() (map[string][]machines.Access, error) {
	return map[string][]machines.Access{"zeta": {{Machine: "workbox", Left: true}}}, f.err
}
func (f *fakeMachines) Drop(project, machine string) error {
	f.say("drop", project, machine)
	return f.err
}
func (f *fakeMachines) Allow(ctx context.Context, project, machine string) error {
	f.say("allow", project, machine)
	return errors.Join(f.err, short(ctx))
}
func (f *fakeMachines) Revoke(ctx context.Context, project, machine string) (string, error) {
	f.say("revoke", project, machine)
	return f.note, errors.Join(f.err, short(ctx))
}

func short(ctx context.Context) error {
	if ctx.Done() != nil {
		return errors.New("a closed page would cut this short")
	}
	return nil
}

func TestMachineRoutes(t *testing.T) {
	t.Parallel()
	f := &fakeMachines{note: "it is off"}
	h, _ := setupWork(t, &fakeBoxes{open: map[string]int{"zeta": 7501, "sky": 7502}}, f)
	for _, c := range []struct{ method, path, body, want string }{
		{"GET", "/api/machines", "", `{"machines":[{"name":"workbox","own":false},{"name":"ann@x:22","own":true}]}`},
		{"DELETE", "/api/machines/ann%40x%3A22", "{}", `{}`},
		{"POST", "/api/work/zeta/tabs", `{"kind":"claude","machine":"ann@x:22"}`, `{"id":"ssh-1"}`},
		{"DELETE", "/api/work/zeta/ssh-1", "{}", `{"note":"it is off"}`},
		{"POST", "/api/work/zeta/pictures", `{"tab":"ssh-1","data":"QUI="}`, `{"path":"/far/AB"}`},
		{"GET", "/api/access", "", `{"zeta":[{"machine":"workbox","left":true}]}`},
		{"PUT", "/api/access/new%20one/ann%40x%3A22", "{}", `{}`},
		{"DELETE", "/api/access/new%20one/ann%40x%3A22", "{}", `{"note":"it is off"}`},
		{"DELETE", "/api/access/zeta/workbox?only=list", "{}", `{}`},
	} {
		if w := ask(h, c.method, c.path, c.body, nil); w.Code != 200 || strings.TrimSpace(w.Body.String()) != c.want {
			t.Errorf("%s %s: %d %s", c.method, c.path, w.Code, w.Body)
		}
	}
	if got, want := strings.Join(f.did, "; "), "forget ann@x:22; new zeta ann@x:22 claude; close zeta ssh-1; allow new one ann@x:22; revoke new one ann@x:22; drop zeta workbox"; got != want {
		t.Errorf("%s", got)
	}
	var all []box.State
	json.Unmarshal(ask(h, "GET", "/api/work", "", nil).Body.Bytes(), &all)
	for _, s := range all {
		if last := s.Tabs[len(s.Tabs)-1]; (last.ID == "ssh-1") != (s.Name == "zeta") {
			t.Errorf("%+v", s)
		} else if want := map[string]string{"zeta": "waiting", "sky": "working"}[s.Name]; s.Agent != want {
			t.Errorf("%s: %q", s.Name, s.Agent)
		}
	}
	f.err = errors.New("no such thing")
	for _, c := range [][3]string{{"DELETE", "/api/machines/x", "{}"}, {"PUT", "/api/access/zeta/x", "{}"}, {"DELETE", "/api/access/zeta/x", "{}"}, {"DELETE", "/api/access/zeta/x?only=list", "{}"}, {"GET", "/api/access", ""}, {"DELETE", "/api/work/zeta/ssh-1", "{}"},
		{"POST", "/api/work/zeta/tabs", `{"kind":"claude","machine":"x"}`}, {"POST", "/api/work/zeta/pictures", `{"tab":"ssh-1","data":"QUI="}`}} {
		if w := ask(h, c[0], c[1], c[2], nil); w.Code != 409 || !strings.Contains(w.Body.String(), "no such thing") {
			t.Errorf("%s: %d %s", c, w.Code, w.Body)
		}
	}
}

// The page must not come back by itself: with a wrong password that would go on
// until the machine locks the owner out.
func TestMachineTerminal(t *testing.T) {
	t.Parallel()
	f := &fakeMachines{script: "echo Permission denied; exit 255"}
	h, _ := setupWork(t, &fakeBoxes{err: errors.New("this isn't for a container")}, f)
	c, _, err := dial(t, h, "/api/work/zeta/ssh-1", "http://127.0.0.1:7490")
	if err != nil {
		t.Fatal(err)
	}
	if got := until(t, c, `"end":"There is no connection to workbox."`); !strings.Contains(got, "Permission denied") {
		t.Errorf("%q", got)
	}
}
