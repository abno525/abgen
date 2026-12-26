package box

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestEnvironments(t *testing.T) {
	b := pc(t)
	bin := t.TempDir()
	put(t, bin, map[string]string{"podman": "#!/bin/sh\n[ \"$1\" = ps ] && echo '[{\"Image\":\"x\",\"Labels\":{\"abgen\":\"zeta\",\"abgen.port\":\"1\"}}]'\n"})
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	if all, err := b.Environments(t.Context()); len(all) != 0 || err != nil {
		t.Errorf("before the first project: %v %v", all, err)
	}
	put(t, b.Root, map[string]string{"zeta/a": "", "zoe/a": "", "zed/a": ""})
	big := strings.Repeat("x", 300_000)
	put(t, b.Data, map[string]string{
		"homes/zeta/a": big, "caches/zeta/b": big, "homes/gone/a": big, "caches/zoe/a": "x",
		"homes/.hidden/a": big, "removed/zeta environment 1/a": big, "homes/a file": big,
	})
	if err := os.Link(filepath.Join(b.Data, "homes/zeta/a"), filepath.Join(b.Data, "homes/zeta/again")); err != nil {
		t.Fatal(err)
	}
	os.Symlink(b.Data, filepath.Join(b.Data, "homes/zeta/link"))
	then := time.Now().Add(time.Hour).Truncate(time.Second)
	os.Chtimes(filepath.Join(b.Data, "caches/zoe/a"), then, then)
	all, err := b.Environments(t.Context())
	if err != nil || len(all) != 3 {
		t.Fatalf("%v %+v", err, all)
	}
	near := func(n int64) bool { return n >= 300_000 && n < 400_000 }
	if e := all[0]; e.Name != "zeta" || !e.Open || e.Gone || !near(e.Home) || !near(e.Downloads) {
		t.Errorf("%+v", e)
	}
	if e := all[1]; e.Name != "gone" || e.Open || !e.Gone || !near(e.Home) || e.Downloads != 0 {
		t.Errorf("%+v", e)
	}
	if e := all[2]; e.Name != "zoe" || e.Home != 0 || !e.Used.Equal(then) {
		t.Errorf("%+v", e)
	}
}

func TestDiscard(t *testing.T) {
	b, log := pc(t), running(t)
	home, other := filepath.Join(b.Data, "homes/zeta"), filepath.Join(b.Data, "homes/other")
	var went string
	var fails error
	away := func(path string) error {
		if !b.Busy() {
			t.Error("nobody may open it meanwhile")
		}
		for _, f := range []string{".claude/.credentials.json", ".claude-deepseek/.credentials.json"} {
			if _, err := os.Lstat(filepath.Join(path, f)); err == nil {
				t.Errorf("a login goes to the trash: %s", f)
			}
		}
		if went = path; fails != nil {
			return fails
		}
		return os.RemoveAll(path)
	}
	fill := func() {
		put(t, b.Root, map[string]string{"zeta/a": "the project"})
		put(t, b.Data, map[string]string{
			"homes/zeta/.claude/projects/x/1.jsonl": "a talk", "homes/zeta/.claude-deepseek/projects/x/2.jsonl": "a talk", "homes/zeta/.claude-deepseek/.credentials.json": "a login", "homes/zeta/.claude/.credentials.json": "a login", "homes/zeta/.claude/settings.json": "{}",
			"homes/zeta/.abgen/tabs/claude-2/talk": "1", "homes/zeta/.abgen/preview": "serve", "homes/zeta/.abgen/first": "the idea",
			"homes/zeta/.ssh/abgen/far.conf": "Host far", "homes/zeta/.local/bin/tool": "x", "caches/zeta/npm/a": "x", "homes/other/.abgen/tabs/1": "not its own",
		})
	}
	there := func(want bool, dir string, files ...string) {
		t.Helper()
		for _, f := range files {
			if _, err := os.Lstat(filepath.Join(dir, f)); (err == nil) != want {
				t.Errorf("%s: %v", f, err)
			}
		}
	}
	fill()
	os.RemoveAll(filepath.Join(home, ".abgen"))
	os.Symlink("../other/.abgen", filepath.Join(home, ".abgen")) // an agent did that
	if err := b.Discard(t.Context(), "zeta", true, away); err != nil {
		t.Fatal(err)
	}
	there(false, home, ".abgen/tabs/1")
	there(true, other, ".abgen/tabs/1")
	os.RemoveAll(home)
	fill()
	if err := b.Discard(t.Context(), "zeta", true, away); err != nil {
		t.Fatal(err)
	}
	there(true, home, ".claude/projects/x/1.jsonl", ".claude-deepseek/projects/x/2.jsonl", ".abgen/tabs/claude-2/talk", ".abgen/preview", ".ssh/abgen/far.conf")
	there(false, home, ".claude/.credentials.json", ".claude-deepseek/.credentials.json", ".claude/settings.json", ".abgen/first", ".local")
	there(true, b.Root, "zeta/a")
	there(false, b.Data, "caches/zeta")
	if s := read(t, log); !strings.Contains(s, "stop --ignore --time=3 abgen-zeta\n") || !strings.HasPrefix(filepath.Base(went), "zeta environment 2") {
		t.Errorf("%s %s", went, s)
	}
	if err := b.prepareHome("zeta"); err != nil {
		t.Errorf("it can't be opened again: %v", err)
	}

	fill()
	if err := b.Discard(t.Context(), "zeta", false, away); err != nil {
		t.Fatal(err)
	}
	there(true, home, ".ssh/abgen/far.conf")
	there(false, home, ".claude", ".abgen", ".local")

	os.RemoveAll(home)
	put(t, b.Data, map[string]string{"caches/zeta/a": "x"}) // only downloads
	if err := b.Discard(t.Context(), "zeta", true, func(p string) error {
		if _, err := os.Lstat(p); err == nil {
			t.Errorf("%s goes to the trash", p)
		}
		return nil
	}); err != nil {
		t.Error(err)
	}
	there(false, b.Data, "caches/zeta", "homes/zeta")

	fill()
	fails = errors.New("no trash")
	if err := b.Discard(t.Context(), "zeta", true, away); !errors.Is(err, fails) {
		t.Errorf("%v", err)
	}
	there(true, home, ".claude/projects/x/1.jsonl")
	there(true, went, ".local/bin/tool")
	if err := b.Discard(t.Context(), "../x", true, away); err == nil || b.Busy() {
		t.Errorf("%v", err)
	}
}
