package pictures

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// fake is a Store with a script in place of Chrome. It notes how it was called
// and writes its picture where Chrome would.
func fake(t *testing.T, script string) (*Store, func() []string) {
	t.Helper()
	dir := t.TempDir()
	calls, browser := filepath.Join(dir, "calls"), filepath.Join(dir, "chrome")
	os.WriteFile(browser, []byte("#!/bin/sh\necho \"$HOME $*\" >>"+calls+"\nfor a; do case $a in --screenshot=*) out=${a#*=};; esac; done\n"+script), 0o755)
	s := Open(filepath.Join(dir, "pictures"))
	s.browser = browser
	return s, func() []string {
		b, _ := os.ReadFile(calls)
		return strings.Split(strings.TrimSuffix(string(b), "\n"), "\n")
	}
}

func TestTakenOnceAndKept(t *testing.T) {
	t.Parallel()
	s, calls := fake(t, `sleep .1; echo picture >"$out"`)
	var wg sync.WaitGroup
	for range 5 {
		wg.Go(func() {
			file, err := s.Get(context.Background(), "a.example")
			if b, _ := os.ReadFile(file); err != nil || string(b) != "picture\n" {
				t.Errorf("%q %v: %q", file, err, b)
			}
		})
	}
	wg.Wait()
	s.Get(context.Background(), "a.example")
	c := calls()
	if len(c) != 1 {
		t.Fatalf("taken %d times", len(c))
	}
	home, args, _ := strings.Cut(c[0], " ")
	if own, _ := os.UserHomeDir(); home == own || !strings.Contains(args, "--user-data-dir="+home) {
		t.Errorf("Chrome must not get the owner's home or profile: %s", c[0])
	}
	if strings.Contains(args, "no-sandbox") || !strings.HasSuffix(args, " https://a.example/") {
		t.Errorf("args: %s", args)
	}
	if left, _ := os.ReadDir(s.dir); len(left) != 1 {
		t.Errorf("left behind: %v", left)
	}
}

func TestOldPictureIsShownWhileANewOneIsTaken(t *testing.T) {
	t.Parallel()
	s, _ := fake(t, `echo new >"$out"`)
	file := filepath.Join(s.dir, "a.example.png")
	os.MkdirAll(s.dir, 0o700)
	os.WriteFile(file, []byte("old"), 0o600)
	old := time.Now().Add(-2 * fresh)
	os.Chtimes(file, old, old)
	if got, err := s.Get(context.Background(), "a.example"); got != file || err != nil {
		t.Fatal(got, err)
	}
	for range 100 {
		if b, _ := os.ReadFile(file); string(b) == "new\n" {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Error("no new picture")
}

func TestFailureIsNotRepeatedAtOnce(t *testing.T) {
	t.Parallel()
	for name, script := range map[string]string{"error": "exit 1", "no picture": "exit 0", "empty picture": `: >"$out"`} {
		s, calls := fake(t, script)
		for range 3 {
			if _, err := s.Get(context.Background(), "a.example"); err == nil {
				t.Errorf("%s: no error", name)
			}
		}
		if n := len(calls()); n != 1 {
			t.Errorf("%s: tried %d times", name, n)
		}
	}
}

func TestNoBrowserAndBadNames(t *testing.T) {
	t.Parallel()
	s, _ := fake(t, `echo x >"$out"`)
	for _, d := range []string{"", "..", "../a", "a/b"} {
		if _, err := s.Get(context.Background(), d); err == nil {
			t.Errorf("%q: no error", d)
		}
	}
	s.browser = ""
	if _, err := s.Get(context.Background(), "a.example"); err == nil {
		t.Error("no browser: no error")
	}
}
