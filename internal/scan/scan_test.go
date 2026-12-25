package scan

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/abno525/abgen/internal/catalog"
)

func TestCheckSite(t *testing.T) {
	t.Parallel()
	followed := false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/login":
			followed = true
		case "/302":
			http.Redirect(w, r, "/login", http.StatusFound)
		case "/away":
			http.Redirect(w, r, "https://login.example/", http.StatusFound)
		case "/401":
			w.WriteHeader(401)
		case "/500":
			w.WriteHeader(500)
		}
	}))
	// A page of its own, or somebody else's login page?
	for path, want := range map[string][2]bool{"/": {true, true}, "/302": {true, true}, "/away": {true, false}, "/401": {true, false}, "/500": {false, false}} {
		if s := CheckSite(context.Background(), srv.Client(), srv.URL+path); s.Up != want[0] || s.Page != want[1] || s.Code == 0 {
			t.Errorf("%s: %+v", path, s)
		}
	}
	if followed {
		t.Error("followed the redirect")
	}
	srv.Close()
	if s := CheckSite(context.Background(), http.DefaultClient, srv.URL); s.Up || s.Err == "" {
		t.Errorf("closed server: %+v", s)
	}
}

func TestIssues(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)
	project := func(status string) catalog.Project { return catalog.Project{Name: "x", Status: status, Kind: "site"} }
	// a live project with nothing wrong
	fine := func() State {
		return State{Exists: true, Git: Git{Repo: true, Remotes: 1, LastCommit: now}, Site: &Site{Up: true, Code: 200}}
	}
	unpushed := func(age time.Duration) func(*State) {
		return func(s *State) { s.Git.Unpushed, s.Git.OldestOut = 3, now.Add(-age) }
	}
	for _, c := range []struct {
		what, status string
		change       func(*State)
		kind, text   string
	}{
		{"fine", "live", func(*State) {}, "", ""},
		{"gone", "active", func(s *State) { *s = State{} }, "gone", "The folder is gone"},
		{"gone and archived", "archived", func(s *State) { *s = State{} }, "", ""},
		{"an idea needs no folder", "idea", func(s *State) { *s = State{} }, "", ""},
		{"empty", "active", func(s *State) { *s = State{Exists: true, Empty: true} }, "empty", "The folder is empty"},
		{"empty idea", "idea", func(s *State) { *s = State{Exists: true, Empty: true} }, "", ""},
		{"empty, archived", "archived", func(s *State) { *s = State{Exists: true, Empty: true} }, "", ""},
		{"live, no git", "live", func(s *State) { s.Git = Git{} }, "nogit", "Live, but has no git"},
		{"active, no git", "active", func(s *State) { s.Git = Git{} }, "", ""},
		{"no remote", "live", func(s *State) { s.Git.Remotes = 0 }, "onlyhere", "Only on this PC"},
		{"no remote, no commits", "active", func(s *State) { s.Git = Git{Repo: true} }, "", ""},
		{"no remote, archived", "archived", func(s *State) { s.Git.Remotes = 0 }, "", ""},
		{"unpushed for two days", "active", unpushed(48 * time.Hour), "unpushed", "3 commits not pushed since 21 Dec"},
		{"unpushed for 23 hours", "active", unpushed(23 * time.Hour), "", ""},
		{"unpushed, archived", "archived", unpushed(48 * time.Hour), "", ""},
		{"leftover", "active", func(s *State) {
			s.Git.Leftover = []Branch{{"a", 2, now.Add(-48 * time.Hour)}, {"b", 1, now.Add(-25 * time.Hour)}, {"c", 1, now.Add(-time.Hour)}}
		}, "leftover", "2 other branches with commits that aren't in the main branch"},
		{"branches from today", "active", func(s *State) { s.Git.Leftover = []Branch{{"a", 2, now.Add(-time.Hour)}} }, "", ""},
		{"side branches can't be read", "active", func(s *State) { s.Git.LeftoverErr = "git cherry: x" }, "unsafe", "Other branches not checked: git cherry: x"},
		{"live, nothing committed", "live", func(s *State) { s.Git = Git{Repo: true} }, "nogit", "Live, but nothing is committed yet"},
		{"unpushed since another year", "active", unpushed(400 * 24 * time.Hour), "unpushed", "3 commits not pushed since 18 Nov 2025"},
		{"site down", "live", func(s *State) { s.Site = &Site{Code: 502} }, "down", "The site doesn't answer"},
		{"unsafe", "active", func(s *State) { s.Git = Git{Repo: true, Unsafe: []string{"because", "x"}} }, "unsafe", "Git not checked: because"},
		{"git error", "active", func(s *State) { s.Git.Err = "broken" }, "unsafe", "Git not checked: broken"},
	} {
		s := fine()
		c.change(&s)
		got := Issues(project(c.status), s, now)
		if c.kind == "" && len(got) == 0 || len(got) == 1 && got[0] == (Issue{c.kind, c.text}) {
			continue
		}
		t.Errorf("%s: got %+v, want %s %q", c.what, got, c.kind, c.text)
	}
	one := fine()
	one.Git.Unpushed, one.Git.OldestOut, one.Git.Leftover = 1, now.Add(-48*time.Hour), []Branch{{"a", 1, now.Add(-48 * time.Hour)}}
	if got := Issues(project("active"), one, now); len(got) != 2 || got[0].Text != "1 commit not pushed since 21 Dec" || got[1].Text != "1 other branch with commits that aren't in the main branch" {
		t.Errorf("singular: %+v", got)
	}
}

func TestAll(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	for _, d := range []string{"sums+", "found", ".hidden", "blank", "found/node_modules", "claude-only/.claude/x"} {
		os.MkdirAll(filepath.Join(root, d), 0o755)
	}
	old, newer, newest := time.Now().Add(-48*time.Hour), time.Now().Add(-24*time.Hour), time.Now()
	for f, at := range map[string]time.Time{"sums+/app.py": old, "found/a": newer, "found/node_modules/b": newest, "file": newest} {
		os.WriteFile(filepath.Join(root, f), nil, 0o644)
		os.Chtimes(filepath.Join(root, f), at, at)
	}
	got := All(context.Background(), root, []catalog.Project{
		{Name: "gone", Status: "paused", Kind: "tool"},
		{Name: "sums+", Status: "active", Kind: "tool"},
	}, http.DefaultClient).Entries
	names := ""
	by := map[string]Entry{}
	for _, e := range got {
		names += e.Project.Name + " "
		by[e.Project.Name] = e
	}
	if names != "blank claude-only found gone sums+ " {
		t.Fatalf("got %q", names)
	}
	if !by["found"].New || by["sums+"].New || by["gone"].New {
		t.Error("New is wrong")
	}
	if by["gone"].State.Exists || len(by["gone"].Issues) != 1 {
		t.Errorf("gone: %+v", by["gone"])
	}
	if !by["blank"].State.Empty || !by["claude-only"].State.Empty || by["found"].State.Empty {
		t.Error("Empty is wrong")
	}
	if d := by["found"].State.LastActive.Sub(newer).Abs(); d > time.Second {
		t.Errorf("found: last active %v, want %v", by["found"].State.LastActive, newer)
	}
}

type answer func(host string) (int, error)

func (a answer) RoundTrip(r *http.Request) (*http.Response, error) {
	code, err := a(r.URL.Host)
	if err != nil {
		return nil, err
	}
	return &http.Response{StatusCode: code, Body: http.NoBody, Request: r}, nil
}

func TestNoConnectionIsNotSitesDown(t *testing.T) {
	t.Parallel()
	projects := []catalog.Project{
		{Name: "a", Status: "live", Kind: "site", Domain: "a.example"},
		{Name: "b", Status: "live", Kind: "site", Domain: "b.example"},
	}
	down := func(r Result) (n int) {
		for _, e := range r.Entries {
			for _, i := range e.Issues {
				if i.Kind == "down" {
					n++
				}
			}
		}
		return n
	}
	for what, err := range map[string]error{"no network": &net.OpError{Op: "dial", Err: os.NewSyscallError("connect", syscall.ENETUNREACH)}, "no DNS": &net.DNSError{Err: "server misbehaving", IsTemporary: true}} {
		c := &http.Client{Transport: answer(func(string) (int, error) { return 0, err })}
		r := All(context.Background(), t.TempDir(), projects[:1], c)
		if down(r) != 0 || r.Entries[0].State.Site != nil || r.Note == "" {
			t.Errorf("%s with a single site: %+v", what, r)
		}
		if e := One(context.Background(), t.TempDir(), projects[0], c); e.State.Site != nil {
			t.Errorf("%s: %+v", what, e)
		}
	}
	gone := &http.Client{Transport: answer(func(string) (int, error) { return 0, &net.DNSError{Err: "no such host", IsNotFound: true} })}
	if r := All(context.Background(), t.TempDir(), projects[:1], gone); down(r) != 1 || r.Note != "" {
		t.Errorf("a single site that is gone: %+v", r)
	}
	lost := errors.New("no network")
	r := All(context.Background(), t.TempDir(), projects, &http.Client{Transport: answer(func(string) (int, error) { return 0, lost })})
	if down(r) != 0 || r.Entries[0].State.Site != nil || !strings.Contains(r.Note, "No connection") {
		t.Errorf("no network: %+v", r)
	}
	r = All(context.Background(), t.TempDir(), projects, &http.Client{Transport: answer(func(h string) (int, error) {
		if h == "a.example" {
			return 200, nil
		}
		return 0, lost
	})})
	if down(r) != 1 || r.Note != "" {
		t.Errorf("one site down: %+v", r)
	}
}

func TestOne(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	os.MkdirAll(filepath.Join(root, "a"), 0o755)
	os.WriteFile(filepath.Join(root, "a", "x"), nil, 0o644)
	p := catalog.Project{Name: "a", Status: "active", Kind: "tool"}
	if e := One(t.Context(), root, p, nil); e.Project != p || !e.State.Exists || e.State.Empty || e.New || e.Issues != nil {
		t.Errorf("%+v", e)
	}
	if e := One(t.Context(), root, catalog.Project{Name: "b", Status: "active"}, nil); len(e.Issues) != 1 || e.Issues[0].Kind != "gone" {
		t.Errorf("%+v", e)
	}
}

func TestWorkerSettings(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	sh(t, root, "mkdir a b b/sub; echo >a/wrangler.jsonc; echo >b/sub/wrangler.toml; echo >b/wrangler.md")
	at := func(n string) bool {
		return One(t.Context(), root, catalog.Project{Name: n, Status: "active"}, nil).State.Worker
	}
	if !at("a") || at("b") {
		t.Errorf("a %v, b %v", at("a"), at("b"))
	}
}
