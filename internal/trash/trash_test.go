package trash

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestPut(t *testing.T) {
	t.Parallel()
	dir, at := filepath.Join(t.TempDir(), "Trash"), filepath.Join(t.TempDir(), "żółw & co 100%")
	info := func(name string) string {
		b, _ := os.ReadFile(filepath.Join(dir, "info", name+".trashinfo"))
		return string(b)
	}
	for i, name := range []string{"żółw & co 100%", "żółw & co 100% (3)"} {
		if err := os.MkdirAll(filepath.Join(at, "sub"), 0o755); err != nil {
			t.Fatal(err)
		}
		os.WriteFile(filepath.Join(at, "sub", "file"), []byte(name), 0o644)
		if err := Put(dir, at); err != nil {
			t.Fatal(err)
		}
		if b, _ := os.ReadFile(filepath.Join(dir, "files", name, "sub", "file")); string(b) != name {
			t.Errorf("%s: %q", name, b)
		}
		if _, err := os.Lstat(at); err == nil {
			t.Error("it is still there")
		}
		lines := strings.Split(info(name), "\n")
		if len(lines) != 4 || lines[0] != "[Trash Info]" || !strings.HasSuffix(lines[1], "/%C5%BC%C3%B3%C5%82w%20&%20co%20100%25") || !strings.HasPrefix(lines[1], "Path=/") {
			t.Errorf("%q", lines)
		}
		if d, err := time.ParseInLocation("DeletionDate=2006-01-02T15:04:05", lines[2], time.Local); err != nil || time.Since(d) > time.Minute {
			t.Errorf("%q: %v", lines[2], err)
		}
		if i == 0 { // something without a note has the next name
			os.Mkdir(filepath.Join(dir, "files", at[strings.LastIndex(at, "/")+1:]+" (2)"), 0o755)
		}
	}
	if s := info("żółw & co 100% (2)"); s != "" {
		t.Errorf("a note for something else: %q", s)
	}
	if err := Put(dir, at); err != nil {
		t.Errorf("not there: %v", err)
	}
}

func TestPutLink(t *testing.T) {
	t.Parallel()
	dir, to := filepath.Join(t.TempDir(), "Trash"), t.TempDir()
	link, broken := filepath.Join(t.TempDir(), "link"), filepath.Join(t.TempDir(), "broken")
	if err := errors.Join(os.Symlink(to, link), os.Symlink("/nowhere", broken)); err != nil {
		t.Fatal(err)
	}
	if err := errors.Join(Put(dir, link), Put(dir, broken)); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(broken); err == nil {
		t.Error("a link that leads nowhere is still there")
	}
	if _, err := os.Stat(to); err != nil {
		t.Error("what the link leads to is gone")
	}
	if got, _ := os.Readlink(filepath.Join(dir, "files", "link")); got != to {
		t.Errorf("%q", got)
	}
}

func TestPutFails(t *testing.T) {
	t.Parallel()
	dir, closed := filepath.Join(t.TempDir(), "Trash"), t.TempDir()
	at := filepath.Join(closed, "x")
	os.Mkdir(at, 0o755)
	os.Chmod(closed, 0o555)
	defer os.Chmod(closed, 0o755)
	if err := Put(dir, at); err == nil {
		t.Error("it can't be moved")
	}
	if left, _ := os.ReadDir(filepath.Join(dir, "info")); len(left) != 0 {
		t.Errorf("a note is left for something that isn't in the trash: %v", left)
	}
}
