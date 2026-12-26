package web

import (
	"context"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/abno525/abgen/internal/catalog"
	"github.com/abno525/abgen/internal/deploy"
	"github.com/abno525/abgen/internal/scan"
)

func TestEnvironmentRoutes(t *testing.T) {
	t.Parallel()
	boxes, online, went := &fakeBoxes{}, &fakeOnline{}, ""
	h := Handler(Parts{Port: 7490, Boxes: boxes, Deployer: online, Away: func(path string) error { went = path; return nil }})
	if w := ask(h, "GET", "/api/environments", "", nil); w.Code != 200 || !strings.Contains(w.Body.String(), `"name":"zeta"`) {
		t.Errorf("%d %s", w.Code, w.Body)
	}
	for body, want := range map[string]string{`{"keep":true}`: "home of zeta true", `{"keep":false}`: "home of zeta false"} {
		if w := ask(h, "DELETE", "/api/environments/zeta", body, nil); w.Code != 200 || went != want {
			t.Errorf("%s: %d %s, %q", body, w.Code, w.Body, went)
		}
	}
	went, online.job = "", &deploy.Job{}
	if w := ask(h, "DELETE", "/api/environments/zeta", "{}", nil); w.Code != 409 || went != "" {
		t.Errorf("while its tests run in there: %d %q", w.Code, went)
	}
	online.job, boxes.err = nil, errors.New("podman is broken")
	for _, method := range []string{"GET", "DELETE"} {
		if w := ask(h, method, strings.TrimSuffix("/api/environments/zeta", strings.Repeat("/zeta", len(method)%2)), "{}", nil); w.Code != 502 || !strings.Contains(w.Body.String(), "podman is broken") {
			t.Errorf("%s: %d %s", method, w.Code, w.Body)
		}
	}
}

func TestRemove(t *testing.T) {
	t.Parallel()
	s, err := catalog.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for _, n := range []string{"zeta", "zoe"} {
		s.Save(catalog.Project{Name: n, Status: "active", Kind: "site"})
	}
	boxes, far, online := &fakeBoxes{open: map[string]int{"zeta": 7500}}, &fakeMachines{}, &fakeOnline{}
	var went []string
	var room error
	begun, scans := make(chan struct{}, 9), make(chan struct{}, 9)
	folders := []string{"fresh"} // without a catalog file
	h := Handler(Parts{Store: s, Port: 7490, Boxes: boxes, Machines: far, Deployer: online, Pictures: noPictures{},
		Room: func(string) error { return room },
		Away: func(path string) error {
			went = append(went, filepath.Base(path))
			if filepath.IsAbs(path) {
				if err := os.Remove(path); !errors.Is(err, os.ErrNotExist) {
					return err
				}
			}
			return nil
		},
		Scan: func(_ context.Context, ps []catalog.Project) (r scan.Result) {
			for _, p := range ps {
				r.Entries = append(r.Entries, scan.Entry{Project: p, State: scan.State{Exists: true}})
			}
			for _, n := range folders {
				r.Entries = append(r.Entries, scan.Entry{Project: catalog.Project{Name: n}, New: true, State: scan.State{Exists: true}})
			}
			begun <- struct{}{}
			<-scans
			return r
		}})
	scans <- struct{}{}
	names := func() string {
		var out []string
		for _, e := range listOf(t, h).Entries {
			out = append(out, e.Project.Name)
		}
		slices.Sort(out)
		return strings.Join(out, " ")
	}
	if got := names(); got != "fresh zeta zoe" {
		t.Fatal(got)
	}
	<-begun
	refuses := func(what string, code int, name, says string) {
		t.Helper()
		w := ask(h, "DELETE", "/api/projects/"+name, "", nil)
		if w.Code != code || !strings.Contains(w.Body.String(), says) || len(went) != 0 {
			t.Errorf("%s: %d %s, went: %q", what, w.Code, w.Body, went)
		}
	}

	refuses("not there", 404, "none", "no such project")
	boxes.stays = errors.New("the list is in it")
	refuses("abgen itself", 409, "zeta", "the list is in it")
	if len(far.did) != 0 {
		t.Errorf("a project that stays lost %q", far.did)
	}
	boxes.stays, online.job = nil, &deploy.Job{}
	refuses("on its way to Cloudflare", 409, "zeta", "being deployed")
	online.job, room = &deploy.Job{Ended: true}, errors.New("no trash there")
	refuses("a disk without a trash", 409, "zeta", "no trash there")
	if len(far.did) != 0 {
		t.Errorf("a project that stays lost %q", far.did)
	}
	room, far.note = nil, "workbox is off."
	refuses("a key that can't be taken back", 409, "zeta", "Nothing was deleted")
	if w := ask(h, "DELETE", "/api/projects/zeta", "", func(r *http.Request) { r.Header.Del("X-Abgen") }); w.Code != 403 {
		t.Errorf("from another site: %d", w.Code)
	}

	// A scan that is under way still sees it.
	far.note, far.did = "", nil
	done := make(chan struct{})
	go func() { ask(h, "POST", "/api/scan", "", nil); close(done) }()
	<-begun
	if w := ask(h, "DELETE", "/api/projects/zeta", "", nil); w.Code != 200 {
		t.Fatal(w.Body)
	}
	if got := strings.Join(far.did, ", "); got != "revoke zeta workbox, close zeta ssh-1" {
		t.Errorf("on other machines: %s", got)
	}
	if !slices.Equal(went, []string{"folder of zeta", "zeta.toml"}) || len(boxes.open) != 0 {
		t.Errorf("went: %q, open: %v", went, boxes.open)
	}
	scans <- struct{}{}
	<-done
	if got := names(); got != "fresh zoe" {
		t.Errorf("after a scan that began before: %s", got)
	}

	went = nil
	if w := ask(h, "DELETE", "/api/projects/fresh", "", nil); w.Code != 200 || names() != "zoe" {
		t.Errorf("a new folder: %d %s, left: %s", w.Code, w.Body, names())
	}
	boxes.err = errors.New("another disk")
	if w := ask(h, "DELETE", "/api/projects/zoe", "", nil); w.Code != 502 || names() != "zoe" {
		t.Errorf("it can't be moved: %d %s, left: %s", w.Code, w.Body, names())
	}
}
