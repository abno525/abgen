package create

import (
	"context"
	"errors"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/abno525/abgen/internal/catalog"
	"github.com/abno525/abgen/internal/cloudflare"
)

const gh = `#!/bin/sh
echo "$*" >> "$GH_LOG"
case "$GH_MODE $1 $2" in
  "offline "*) echo "error connecting to api.github.com" >&2; exit 1 ;;
  *" api user") echo me ;;
  "exists api repos/"*) echo '{}' ;;
  *" api repos/"*) echo "gh: Not Found (HTTP 404)" >&2; exit 1 ;;
  "fail repo create") printf 'GraphQL: it broke\nmore\n' >&2; exit 1 ;;
  *" repo create") git init -q --bare "$GH_BARE" && git -C "$6" remote add origin "$GH_BARE" && git -C "$6" push -q -u origin main ;;
esac
`

func free(context.Context, string) ([]string, error) {
	return nil, &net.DNSError{Err: "no such host", IsNotFound: true}
}

// maker gives an empty root, a stand-in for gh and a git without the owner's settings.
func maker(t *testing.T) *Maker {
	t.Helper()
	bin, root := t.TempDir(), t.TempDir()
	os.WriteFile(filepath.Join(bin, "gh"), []byte(gh), 0o755)
	os.WriteFile(filepath.Join(bin, "gitconfig"), []byte("[user]\n\tname = T\n\temail = t@example.com\n"), 0o644)
	for k, v := range map[string]string{
		"PATH": bin + ":" + os.Getenv("PATH"), "GH_LOG": filepath.Join(bin, "log"), "GH_BARE": filepath.Join(bin, "bare"), "GH_MODE": "ok",
		"GIT_CONFIG_GLOBAL": filepath.Join(bin, "gitconfig"), "GIT_CONFIG_NOSYSTEM": "1",
	} {
		t.Setenv(k, v)
	}
	s, err := catalog.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return &Maker{Root: root, Domain: "example.org", Store: s, Lookup: free}
}

func (m *Maker) git(t *testing.T, name string, args ...string) string {
	t.Helper()
	out, err := exec.Command("git", append([]string{"-C", filepath.Join(m.Root, name)}, args...)...).CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %s", args, out)
	}
	return strings.TrimSpace(string(out))
}

func (m *Maker) names(t *testing.T) string {
	t.Helper()
	var out []string
	dirs, _ := os.ReadDir(m.Root)
	for _, d := range dirs {
		out = append(out, d.Name())
	}
	all, err := m.Store.List()
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range all {
		out = append(out, "["+p.Name+" "+p.Status+"]")
	}
	return strings.Join(out, " ")
}

func TestSuggest(t *testing.T) {
	for idea, want := range map[string]string{
		"a page that shows tonight's ISS passes over Oslo": "tonights-iss",
		"Strona o żółwiach i łódkach":                      "zolwiach-lodkach",
		"Sudoku":                                           "sudoku",
		"An app for the":                                   "an-app",
		"\n\n  2048, but with cats!\nand more":             "2048-cats",
		"日本":                                               "project",
		"":                                                 "project",
		strings.Repeat("x", 90) + " y":                     strings.Repeat("x", 40),
	} {
		if got := maker(t).Check(t.Context(), Order{Idea: idea, Template: "page"}); got.Name != want || got.Taken != "" {
			t.Errorf("%q: %+v, want %s", idea, got, want)
		}
	}
	m := maker(t)
	os.MkdirAll(filepath.Join(m.Root, "iss-map", "x"), 0o755)
	if got := m.Check(t.Context(), Order{Idea: "ISS map viewer", Template: "page"}); got.Name != "iss-map-viewer" {
		t.Errorf("two words are taken: %+v", got)
	}
	m.Lookup = func(_ context.Context, h string) ([]string, error) {
		if strings.HasPrefix(h, "iss-map-viewer.") {
			return []string{"192.0.2.1"}, nil
		}
		return free(nil, h)
	}
	if got := m.Check(t.Context(), Order{Idea: "ISS map viewer", Template: "page"}); got.Name != "iss-map-2" || got.Taken != "" {
		t.Errorf("three are too: %+v", got)
	}
}

func TestTaken(t *testing.T) {
	m := maker(t)
	os.MkdirAll(filepath.Join(m.Root, "Full", "x"), 0o755)
	os.MkdirAll(filepath.Join(m.Root, "empty", ".claude"), 0o755)
	os.Symlink("/tmp", filepath.Join(m.Root, "link"))
	os.WriteFile(filepath.Join(m.Root, "file"), nil, 0o644)
	for _, p := range []catalog.Project{
		{Name: "gone", Status: "live", Kind: "site"},
		{Name: "game", Status: "live", Kind: "site", Domain: "auto.example.org", Worker: "autoplay"},
		{Name: "zoo", Status: "idea", Kind: "tool"},
		{Name: "pageCount", Status: "idea", Kind: "tool"},
	} {
		if err := m.Store.Save(p); err != nil {
			t.Fatal(err)
		}
	}
	m.Lookup = func(_ context.Context, h string) ([]string, error) {
		if h == "online.example.org" {
			return []string{"192.0.2.1"}, nil
		}
		return free(nil, h)
	}
	for _, c := range []struct {
		o    Order
		want string // a part of the reason, or nothing if the name can be used
	}{
		{Order{Name: "new"}, ""},
		{Order{Name: "empty"}, ""},
		{Order{Name: "zoo", From: "zoo"}, ""},
		{Order{Name: "zoo"}, "already an idea called zoo"}, // its notes would be lost
		{Order{Name: "zoo", From: "gone"}, "already an idea called zoo"},
		{Order{Name: "pageCount", From: "pageCount"}, ""},
		{Order{Name: "pageCount"}, "lower-case"},
		{Order{Name: "pagecount"}, "called pageCount"},
		{Order{Name: "Bad Name"}, "lower-case"},
		{Order{Name: "-x"}, "lower-case"},
		{Order{Name: strings.Repeat("a", 41)}, "40"},
		{Order{Name: "../x"}, "lower-case"},
		{Order{Name: "hono"}, "package"},
		{Order{Name: "full"}, "folder Full"},
		{Order{Name: "link"}, "folder link"},
		{Order{Name: "file"}, "folder file"},
		{Order{Name: "gone"}, "called gone"},
		{Order{Name: "auto"}, "auto.example.org belongs to game"},
		{Order{Name: "autoplay"}, "Worker of game"},
		{Order{Name: "online"}, "online.example.org is already online"},
		{Order{Name: "online", Template: "blank"}, ""},
	} {
		if c.o.Template == "" {
			c.o.Template = "page"
		}
		got := m.Check(t.Context(), c.o)
		if (c.want == "") != (got.Taken == "") || !strings.Contains(got.Taken, c.want) || got.Name != c.o.Name {
			t.Errorf("%+v: %+v, want %q", c.o, got, c.want)
		}
	}
	t.Setenv("GH_MODE", "exists")
	if got := m.Check(t.Context(), Order{Name: "new", Template: "page", GitHub: true}); !strings.Contains(got.Taken, "me/new") {
		t.Errorf("a repo that exists: %+v", got)
	}
	if got := m.Check(t.Context(), Order{Name: "new", Template: "page"}); got.Taken != "" || got.Note != "new.example.org is free." {
		t.Errorf("no repo wanted: %+v", got)
	}
}

func TestSuggestAvoidsIdeas(t *testing.T) {
	m := maker(t)
	if _, err := m.Keep(Order{Name: "sudoku", Idea: "Sudoku\n\npages of notes", Template: "worker"}); err != nil {
		t.Fatal(err)
	}
	if a := m.Check(t.Context(), Order{Idea: "a sudoku page", Template: "page"}); a.Name != "sudoku-2" || a.Taken != "" {
		t.Errorf("%+v", a)
	}
}

func TestOffline(t *testing.T) {
	m := maker(t)
	t.Setenv("GH_MODE", "offline")
	m.Lookup = func(context.Context, string) ([]string, error) { return nil, errors.New("no network") }
	got := m.Check(t.Context(), Order{Name: "new", Template: "page", GitHub: true})
	if got.Taken != "" || !strings.Contains(got.Note, "new.example.org") || !strings.Contains(got.Note, "GitHub") || !strings.Contains(got.Note, "couldn't be checked") {
		t.Errorf("%+v", got)
	}
	p, note, err := m.Create(t.Context(), Order{Name: "new", Template: "page", GitHub: true})
	if err != nil || p.Name != "new" || !strings.Contains(note, "error connecting") {
		t.Errorf("%+v %q %v", p, note, err)
	}
	if n := m.names(t); n != "new [new active]" {
		t.Error(n)
	}
}

func TestCreate(t *testing.T) {
	m := maker(t)
	idea := "Tonight's ISS passes\n\nwith \"quotes\" and $(x)"
	p, note, err := m.Create(t.Context(), Order{Name: "iss", Idea: idea, Template: "worker", GitHub: true})
	want := catalog.Project{Name: "iss", Purpose: "Tonight's ISS passes", Status: "active", Kind: "site", Domain: "iss.example.org"}
	if err != nil || note != "" || p != want {
		t.Fatalf("%+v %q %v", p, note, err)
	}
	if n := m.names(t); n != "iss [iss active]" {
		t.Error(n)
	}
	if fi, _ := os.Stat(filepath.Join(m.Root, "iss")); fi.Mode().Perm() != 0o755 {
		t.Errorf("mode %v", fi.Mode())
	}
	b, _ := os.ReadFile(filepath.Join(m.Root, "iss", "AGENTS.md"))
	if !strings.Contains(string(b), "> with \"quotes\" and $(x)\n") {
		t.Errorf("%s", b)
	}
	if s := m.git(t, "iss", "status", "--porcelain", "-b"); s != "## main...origin/main" {
		t.Errorf("status %q", s)
	}
	if s := m.git(t, "iss", "log", "--format=%an %s"); s != "T Start iss from the Worker template" {
		t.Errorf("log %q", s)
	}
	if s := m.git(t, "iss", "ls-files"); !strings.Contains(s, ".gitignore") || !strings.Contains(s, "src/index.tsx") {
		t.Errorf("files %q", s)
	}
	log, _ := os.ReadFile(os.Getenv("GH_LOG"))
	if !strings.Contains(string(log), "repo create iss --private --source "+filepath.Join(m.Root, "iss")+" --remote origin --push\n") {
		t.Errorf("gh got %s", log)
	}
	if _, _, err := m.Create(t.Context(), Order{Name: "x", Template: "nope"}); err == nil {
		t.Error("made from a template that isn't there")
	}
	if _, _, err := m.Create(t.Context(), Order{Template: "page"}); err == nil {
		t.Error("made without a name")
	}
}

func TestCreateFromIdea(t *testing.T) {
	m := maker(t)
	for _, n := range []string{"pageCount", "zoo", "nofolder"} {
		if err := m.Store.Save(catalog.Project{Name: n, Status: "idea", Kind: "tool", Purpose: "Old", Idea: "Old\nand longer", Port: 7510}); err != nil {
			t.Fatal(err)
		}
	}
	os.MkdirAll(filepath.Join(m.Root, "pageCount", ".claude"), 0o755)
	os.WriteFile(filepath.Join(m.Root, "pageCount", ".claude", "x"), []byte("mine"), 0o644)
	os.MkdirAll(filepath.Join(m.Root, "zoo"), 0o755)
	p, _, err := m.Create(t.Context(), Order{Name: "pageCount", From: "pageCount", Idea: "New", Template: "page"})
	want := catalog.Project{Name: "pageCount", Purpose: "New", Status: "active", Kind: "site", Domain: "pagecount.example.org", Worker: "pagecount", Port: 7510}
	if err != nil || p != want {
		t.Fatalf("%+v %v", p, err)
	}
	if b, _ := os.ReadFile(filepath.Join(m.Root, "pageCount", ".claude", "x")); string(b) != "mine" {
		t.Error("what was in the folder is gone")
	}
	if s := m.git(t, "pageCount", "status", "--porcelain"); s != "" {
		t.Errorf("status %q", s)
	}
	// Under another name: an idea without a folder goes, one with a folder stays.
	for from, name := range map[string]string{"nofolder": "one", "zoo": "two"} {
		if _, _, err := m.Create(t.Context(), Order{Name: name, From: from, Template: "blank"}); err != nil {
			t.Fatal(err)
		}
	}
	if n := m.names(t); n != "one pageCount two zoo [one active] [pageCount active] [two active] [zoo idea]" {
		t.Error(n)
	}
	// What isn't an idea never goes.
	if _, _, err := m.Create(t.Context(), Order{Name: "three", From: "one", Template: "blank"}); err != nil {
		t.Fatal(err)
	}
	if n := m.names(t); !strings.Contains(n, "[one active]") {
		t.Error(n)
	}
}

func TestCreateFails(t *testing.T) {
	m := maker(t)
	os.WriteFile(os.Getenv("GIT_CONFIG_GLOBAL"), []byte("[user]\n\tuseConfigOnly = true\n"), 0o644)
	os.MkdirAll(filepath.Join(m.Root, "zoo", ".claude"), 0o755)
	for _, n := range []string{"new", "zoo"} {
		if _, _, err := m.Create(t.Context(), Order{Name: n, Template: "page"}); err == nil {
			t.Error("git failed, but nobody was told")
		}
	}
	if n := m.names(t); n != "zoo" {
		t.Errorf("left behind: %s", n)
	}
	if d, _ := os.ReadDir(filepath.Join(m.Root, "zoo")); len(d) != 1 {
		t.Errorf("left in the folder: %v", d)
	}
}

func TestCatalogFails(t *testing.T) {
	m := maker(t)
	dir := t.TempDir()
	m.Store, _ = catalog.Open(filepath.Join(dir, "c"))
	os.MkdirAll(filepath.Join(m.Root, "zoo", ".claude"), 0o755)
	os.Chmod(filepath.Join(dir, "c"), 0o500)
	defer os.Chmod(filepath.Join(dir, "c"), 0o700)
	for _, n := range []string{"new", "zoo"} {
		if _, _, err := m.Create(t.Context(), Order{Name: n, Template: "page"}); err == nil {
			t.Error("the catalog can't be written, but nobody was told")
		}
	}
	if n := m.names(t); n != "zoo" {
		t.Errorf("left behind: %s", n)
	}
	if d, _ := os.ReadDir(filepath.Join(m.Root, "zoo")); len(d) != 1 {
		t.Errorf("left in the folder: %v", d)
	}
}

func TestNoGitHub(t *testing.T) {
	m := maker(t)
	t.Setenv("GH_MODE", "fail")
	_, note, err := m.Create(t.Context(), Order{Name: "new", Template: "page", GitHub: true})
	if err != nil || !strings.Contains(note, "GraphQL: it broke") || strings.Contains(note, "more") {
		t.Errorf("%q %v", note, err)
	}
	if n := m.names(t); n != "new [new active]" {
		t.Error(n)
	}
}

// The panel was stopped in the middle of making something.
func TestAnotherLogin(t *testing.T) {
	m := maker(t)
	if who := m.user(t.Context()); who != "me" {
		t.Fatal(who)
	}
	bin, _, _ := strings.Cut(os.Getenv("PATH"), ":")
	os.WriteFile(filepath.Join(bin, "gh"), []byte("#!/bin/sh\necho ann\n"), 0o755)
	if who := m.user(t.Context()); who != "me" {
		t.Error("it is asked every time")
	}
	m.asked = m.asked.Add(-2 * time.Minute)
	if who := m.user(t.Context()); who != "ann" {
		t.Error(who)
	}
	if m.Busy() {
		t.Error("nothing is being made")
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if !m.Busy() {
		t.Error("something is being made")
	}
}

func TestLeftovers(t *testing.T) {
	m := maker(t)
	old, young := filepath.Join(m.Root, ".abgen-new-1"), filepath.Join(m.Root, ".abgen-new-2")
	os.MkdirAll(filepath.Join(old, "x"), 0o755)
	os.MkdirAll(young, 0o755)
	os.MkdirAll(filepath.Join(m.Root, ".other"), 0o755)
	past := time.Now().Add(-2 * time.Hour)
	os.Chtimes(old, past, past)
	os.Chtimes(filepath.Join(m.Root, ".other"), past, past)
	if _, _, err := m.Create(t.Context(), Order{Name: "new", Template: "blank"}); err != nil {
		t.Fatal(err)
	}
	if n := m.names(t); n != ".abgen-new-2 .other new [new active]" {
		t.Error(n)
	}
}

func TestTwice(t *testing.T) {
	m := maker(t)
	var wg sync.WaitGroup
	errs := make([]error, 2)
	for i := range errs {
		wg.Go(func() { _, _, errs[i] = m.Create(t.Context(), Order{Name: "new", Template: "page"}) })
	}
	wg.Wait()
	var taken Taken
	if (errs[0] == nil) == (errs[1] == nil) || !errors.As(errors.Join(errs...), &taken) {
		t.Errorf("%v", errs)
	}
}

func TestKeep(t *testing.T) {
	m := maker(t)
	long := "A long first line " + strings.Repeat("żółw ", 80)
	p, err := m.Keep(Order{Name: "zolw", Idea: long + "\n\nmore\ttext", Template: "worker"})
	if err != nil || p.Status != "idea" || p.Kind != "site" || len(p.Purpose) > 300 || !strings.HasSuffix(p.Purpose, " żółw…") || p.Idea != long+"\n\nmore\ttext" {
		t.Errorf("%+v %v", p, err)
	}
	if p, err := m.Keep(Order{Idea: "Sudoku", Template: "blank"}); err != nil || p.Name != "sudoku" || p.Idea != "" || p.Purpose != "Sudoku" || p.Kind != "tool" {
		t.Errorf("without a name: %+v %v", p, err)
	}
	if p, err := m.Keep(Order{Name: "sudoku", From: "sudoku", Idea: "Sudoku, but hard", Template: "blank"}); err != nil || p.Purpose != "Sudoku, but hard" {
		t.Errorf("changed: %+v %v", p, err)
	}
	var taken Taken
	if _, err := m.Keep(Order{Name: "sudoku", Idea: "Another", Template: "page"}); !errors.As(err, &taken) {
		t.Errorf("over another idea: %v", err)
	}
	if _, err := m.Keep(Order{Name: "empty", Template: "page"}); err == nil {
		t.Error("an idea without an idea")
	}
	// The template waits with the idea, and is forgotten once it is used.
	if all, _ := m.Store.List(); len(all) != 2 || all[1].Template != "worker" {
		t.Errorf("%+v", all)
	}
	if p, _, err := m.Create(t.Context(), Order{Name: "zolw", From: "zolw", Template: "worker"}); err != nil || p.Template != "" || p.Idea != "" {
		t.Errorf("%+v %v", p, err)
	}
	// Kept under another name, the idea moves.
	if _, err := m.Keep(Order{Name: "sudoku-hard", From: "sudoku", Idea: "Sudoku, but hard", Template: "blank"}); err != nil {
		t.Error(err)
	}
	if n := m.names(t); n != "zolw [sudoku-hard idea] [zolw active]" {
		t.Error(n)
	}
}

func TestFirst(t *testing.T) {
	if s := (Order{Idea: " \n", Template: "page"}).First(); s != "" {
		t.Errorf("without an idea: %q", s)
	}
	s := Order{Idea: "Make \x1b[31m$(x)\n\nnow ", Template: "writing"}.First()
	if !strings.Contains(s, "\n\nMake [31m$(x)\n\nnow\n\n") || !strings.Contains(s, "Writing template") || strings.HasPrefix(s, "-") || !strings.HasSuffix(s, "that I can see in the preview.") {
		t.Errorf("%q", s)
	}
	if s := (Order{Idea: "Count words", Template: "go"}).First(); !strings.HasSuffix(s, "that I can try in the shell.") {
		t.Errorf("a program has nothing to see: %q", s)
	}
}

// A Go module is called like its repo on GitHub, also if that comes later.
func TestCreateGo(t *testing.T) {
	m := maker(t)
	p, note, err := m.Create(t.Context(), Order{Name: "words", Idea: "Count words", Template: "go"})
	if want := (catalog.Project{Name: "words", Purpose: "Count words", Status: "active", Kind: "tool"}); err != nil || note != "" || p != want {
		t.Fatalf("%+v %q %v", p, note, err)
	}
	module := func(name string) string {
		b, _ := os.ReadFile(filepath.Join(m.Root, name, "go.mod"))
		line, _, _ := strings.Cut(string(b), "\n")
		return line
	}
	if s := module("words"); s != "module github.com/me/words" {
		t.Error(s)
	}
	t.Setenv("GH_MODE", "offline")
	m.login = ""
	if _, _, err := m.Create(t.Context(), Order{Name: "sort", Template: "go"}); err != nil || module("sort") != "module example.org/sort" {
		t.Errorf("without GitHub: %q %v", module("sort"), err)
	}
}

func TestWorkerAtCloudflare(t *testing.T) {
	m := maker(t)
	ctx, o := context.Background(), Order{Name: "shop", Template: "page"}
	var err error
	m.Workers = func(context.Context) ([]string, error) { return []string{"other", "shop"}, err }
	if a := m.Check(ctx, o); !strings.Contains(a.Taken, "a Worker called shop") {
		t.Errorf("there: %+v", a)
	}
	if a := m.Check(ctx, Order{Name: "shop", Template: "blank"}); a.Taken != "" {
		t.Errorf("a project without a site has no Worker: %+v", a)
	}
	if a := m.Check(ctx, Order{Idea: "shop", Template: "page"}); a.Taken != "" || a.Name != "shop-2" {
		t.Errorf("a suggestion must be free there too: %+v", a)
	}
	err = errors.New("offline")
	if a := m.Check(ctx, o); a.Taken != "" || !strings.Contains(a.Note, "Cloudflare couldn't be checked") {
		t.Errorf("not asked: %+v", a)
	}
	err = cloudflare.ErrNoToken
	if a := m.Check(ctx, o); a.Taken != "" || strings.Contains(a.Note, "Cloudflare") {
		t.Errorf("without a token: %+v", a)
	}
}

// TestWithoutDomain: a site gets its address from Cloudflare when it goes online.
func TestWithoutDomain(t *testing.T) {
	m := maker(t)
	m.Domain, m.Root = "", filepath.Join(m.Root, "new/folder")
	m.Lookup = func(_ context.Context, host string) ([]string, error) {
		t.Errorf("asked for %q", host)
		return nil, nil
	}
	if err := m.Store.Save(catalog.Project{Name: "old", Status: "active", Kind: "tool"}); err != nil {
		t.Fatal(err)
	}
	if a := m.Check(t.Context(), Order{Name: "iss", Template: "page"}); a.Taken != "" || a.Note != "The name is free." {
		t.Errorf("%+v", a)
	}
	p, _, err := m.Create(t.Context(), Order{Name: "iss", Template: "page", Idea: "x"})
	if err != nil || p.Domain != "" || p.Status != "active" {
		t.Fatalf("%+v %v", p, err)
	}
	if b, _ := os.ReadFile(filepath.Join(m.Root, "iss/wrangler.jsonc")); !strings.Contains(string(b), `"workers_dev": true`) {
		t.Errorf("%s", b)
	}
	os.WriteFile(filepath.Join(os.Getenv("PATH")[:strings.Index(os.Getenv("PATH"), ":")], "gh"), []byte("#!/bin/sh\nexit 1\n"), 0o755)
	if _, _, err := m.Create(t.Context(), Order{Name: "sort", Template: "go"}); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(filepath.Join(m.Root, "sort/go.mod")); !strings.HasPrefix(string(b), "module ") || strings.Contains(string(b), "/sort") && !strings.Contains(string(b), "github.com") {
		t.Errorf("%s", b)
	}
}
