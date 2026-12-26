package catalog

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"
)

func open(t *testing.T) (*Store, string) {
	t.Helper()
	dir := t.TempDir()
	s, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	return s, dir
}

func TestSaveAndList(t *testing.T) {
	s, dir := open(t)
	want := []Project{
		{Name: "PS", Purpose: "Notes with \"quotes\" and ąę", Status: "archived", Kind: "school"},
		{Name: "half.done", Purpose: "Research", Status: "paused", Kind: "papers"},
		{Name: "sums+", Purpose: "Practice", Status: "live", Kind: "site", Domain: "a.example.org", Worker: "sums2000", Port: 4301},
	}
	for _, i := range []int{2, 0, 1} {
		if err := s.Save(want[i]); err != nil {
			t.Fatal(err)
		}
	}
	got, err := s.List()
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got  %+v\nwant %+v", got, want)
	}
	b, _ := os.ReadFile(filepath.Join(dir, "PS.toml"))
	if n := strings.Count(string(b), "="); n != 3 {
		t.Errorf("what isn't set was written too:\n%s", b)
	}
}

func TestBrokenFileIsKept(t *testing.T) {
	s, dir := open(t)
	good := Project{Name: "good", Status: "active", Kind: "tool"}
	if err := s.Save(good); err != nil {
		t.Fatal(err)
	}
	file, broken := filepath.Join(dir, "bad.toml"), "status = \n"
	os.WriteFile(file, []byte(broken), 0o644)
	got, err := s.List()
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].Name != "bad" || got[0].Err == "" || !reflect.DeepEqual(got[1], good) {
		t.Fatalf("got %+v", got)
	}
	if err := s.Save(Project{Name: "bad", Status: "active", Kind: "tool"}); err == nil {
		t.Fatal("saved over a file that can't be read")
	}
	if b, _ := os.ReadFile(file); string(b) != broken {
		t.Fatalf("file changed to %q", b)
	}
}

func TestSaveRefuses(t *testing.T) {
	s, dir := open(t)
	ok := Project{Name: "x", Status: "active", Kind: "tool"}
	for what, change := range map[string]func(*Project){
		"no name":     func(p *Project) { p.Name = "" },
		"parent":      func(p *Project) { p.Name = ".." },
		"slash":       func(p *Project) { p.Name = "a/b" },
		"dot folder":  func(p *Project) { p.Name = ".git" },
		"status":      func(p *Project) { p.Status = "done" },
		"no kind":     func(p *Project) { p.Kind = "" },
		"wide kind":   func(p *Project) { p.Kind = " Games" },
		"long kind":   func(p *Project) { p.Kind = strings.Repeat("ż", 31) },
		"kind lines":  func(p *Project) { p.Kind = "Games\nand more" },
		"domain":      func(p *Project) { p.Domain = "https://x" },
		"two lines":   func(p *Project) { p.Purpose = "a\nb" },
		"negative":    func(p *Project) { p.Port = -1 },
		"port in use": func(p *Project) { p.Port = 80 },
	} {
		p := ok
		change(&p)
		if s.Save(p) == nil {
			t.Errorf("%s: saved %+v", what, p)
		}
	}
	if left, _ := os.ReadDir(dir); len(left) != 0 {
		t.Fatalf("files left behind: %v", left)
	}
}

func TestUnknownKeysAreAnError(t *testing.T) {
	s, dir := open(t)
	os.WriteFile(filepath.Join(dir, "a.toml"), []byte("purpos = \"x\"\nstatus = \"live\"\nkind = \"site\"\n"), 0o644)
	got, _ := s.List()
	if len(got) != 1 || !strings.Contains(got[0].Err, "purpos") {
		t.Fatalf("got %+v", got)
	}
}

func TestCommentsSurvive(t *testing.T) {
	s, dir := open(t)
	file := filepath.Join(dir, "a.toml")
	os.WriteFile(file, []byte("# ask Ola first\nstatus = \"live\"\nkind = \"site\"\n"), 0o644)
	for range 2 {
		if err := s.Save(Project{Name: "a", Status: "paused", Kind: "site"}); err != nil {
			t.Fatal(err)
		}
	}
	if b, _ := os.ReadFile(file); strings.Count(string(b), "# ask Ola first\n") != 1 || !strings.Contains(string(b), `"paused"`) {
		t.Fatalf("got %s", b)
	}
}

// An agent that works on abgen itself can write to the catalog's folder.
func TestOnlyReadsFiles(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	s, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := errors.Join(
		syscall.Mkfifo(filepath.Join(dir, "pipe.toml"), 0o644),
		os.Symlink("/dev/zero", filepath.Join(dir, "endless.toml")),
		os.WriteFile(filepath.Join(dir, "big.toml"), bytes.Repeat([]byte("# x\n"), 100_000), 0o644),
		s.Save(Project{Name: "fine", Status: "idea", Kind: "site"}),
	); err != nil {
		t.Fatal(err)
	}
	done := make(chan []Project, 1)
	go func() { l, _ := s.List(); done <- l }()
	select {
	case l := <-done:
		for _, p := range l {
			if (p.Err == "") != (p.Name == "fine") {
				t.Errorf("%s: %q", p.Name, p.Err)
			}
		}
		if len(l) != 4 {
			t.Errorf("%d projects", len(l))
		}
	case <-time.After(5 * time.Second):
		t.Fatal("hangs")
	}
}

func TestIdeaText(t *testing.T) {
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	p := Project{Name: "x", Status: "idea", Kind: "Gry i łamigłówki", Purpose: "One", Idea: "One\n\n\"two\"\t\\ żółw"}
	if err := s.Save(p); err != nil {
		t.Fatal(err)
	}
	if all, err := s.List(); err != nil || len(all) != 1 || all[0] != p {
		t.Errorf("%+v %v", all, err)
	}
	p.Idea = strings.Repeat("ż", 8000)
	if err := s.Save(p); err != nil {
		t.Errorf("8000 characters: %v", err)
	}
	for _, bad := range []string{strings.Repeat("x", 8001), "a\x1bb", "a\x00"} {
		p.Idea = bad
		if s.Save(p) == nil {
			t.Errorf("%.10q was saved", bad)
		}
	}
}

func TestDrop(t *testing.T) {
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	s.Save(Project{Name: "idea", Status: "idea", Kind: "site"})
	s.Save(Project{Name: "live", Status: "live", Kind: "site"})
	if err := s.Drop("idea"); err != nil {
		t.Error(err)
	}
	if s.Drop("live") == nil || s.Drop("../x") == nil || s.Drop("none") == nil {
		t.Error("something other than an idea was dropped")
	}
	if all, _ := s.List(); len(all) != 1 || all[0].Name != "live" {
		t.Errorf("%+v", all)
	}
}

func TestRemove(t *testing.T) {
	s, dir := open(t)
	s.Save(Project{Name: "live", Status: "live", Kind: "site"})
	os.WriteFile(filepath.Join(dir, "broken.toml"), []byte("status ="), 0o644)
	var went []string
	away := func(file string) error { went = append(went, filepath.Base(file)); return os.Remove(file) }
	if err := errors.Join(s.Remove("live", away), s.Remove("broken", away)); err != nil {
		t.Error(err)
	}
	if s.Remove("../x", away) == nil {
		t.Error("a file outside the catalog was removed")
	}
	if all, _ := s.List(); len(all) != 0 || !slices.Equal(went, []string{"live.toml", "broken.toml"}) {
		t.Errorf("%+v, %q", all, went)
	}
}

func TestGitHub(t *testing.T) {
	s, dir := open(t)
	for _, may := range []string{"ann/zeta", "all", ""} {
		if err := s.Save(Project{Name: "zeta", Status: "active", Kind: "tool", GitHub: may}); err != nil || s.Get("zeta").GitHub != may {
			t.Errorf("%q: %v", may, err)
		}
	}
	if err := s.Save(Project{Name: "zeta", Status: "active", Kind: "tool", GitHub: "zeta"}); err == nil {
		t.Error("whose zeta?")
	}
	// Without a file that can be read, nothing is allowed.
	os.WriteFile(filepath.Join(dir, "typo.toml"), []byte("status = \"active\"\nkind = \"tool\"\ngithub = \"all\"\nx = 1\n"), 0o644)
	os.WriteFile(filepath.Join(filepath.Dir(dir), "out.toml"), []byte("status = \"active\"\nkind = \"tool\"\ngithub = \"all\"\n"), 0o644)
	for _, name := range []string{"typo", "none", "../out", ""} {
		if got := s.Get(name); got != (Project{Name: name}) {
			t.Errorf("%s: %+v", name, got)
		}
	}
}
