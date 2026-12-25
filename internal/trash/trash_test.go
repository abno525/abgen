package trash

import (
	"errors"
	"os"
	"path/filepath"
	"strconv"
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

// A project on another disk goes to the trash of that disk.
func TestOtherDisk(t *testing.T) {
	home, usb := t.TempDir(), t.TempDir()
	was := disk
	defer func() { disk = was }()
	disk = func(path string) (uint64, error) {
		if path == usb || strings.HasPrefix(path, usb+"/") {
			return 2, nil
		}
		return 1, nil
	}
	me := strconv.Itoa(os.Getuid())
	put := func(want string) {
		t.Helper()
		at := filepath.Join(usb, "my code", "zeta")
		os.MkdirAll(at, 0o755)
		if err := errors.Join(Ready(home+"/Trash", at), Put(home+"/Trash", at)); err != nil {
			t.Fatal(err)
		}
		b, _ := os.ReadFile(filepath.Join(usb, want, "info/zeta.trashinfo"))
		if _, err := os.Stat(filepath.Join(usb, want, "files/zeta")); err != nil || !strings.Contains(string(b), "\nPath=my%20code/zeta\n") {
			t.Errorf("%s: %v %q", want, err, b)
		}
	}
	put(".Trash-" + me)
	os.Mkdir(filepath.Join(usb, ".Trash"), 0o777) // without the sticky bit it doesn't count
	os.RemoveAll(filepath.Join(usb, ".Trash-"+me))
	put(".Trash-" + me)
	os.Chmod(filepath.Join(usb, ".Trash"), 0o777|os.ModeSticky)
	put(".Trash/" + me)

	os.RemoveAll(filepath.Join(usb, ".Trash"))
	os.RemoveAll(filepath.Join(usb, ".Trash-"+me))
	os.Symlink(home, filepath.Join(usb, ".Trash-"+me))
	if err := Ready(home+"/Trash", filepath.Join(usb, "my code")); err == nil || !strings.Contains(err.Error(), "isn't a trash") {
		t.Errorf("somebody else's: %v", err)
	}
	os.Remove(filepath.Join(usb, ".Trash-"+me))
	os.Chmod(usb, 0o555)
	defer os.Chmod(usb, 0o755)
	if err := Ready(home+"/Trash", filepath.Join(usb, "my code")); err == nil || !strings.Contains(err.Error(), "no trash of its own") {
		t.Errorf("a disk that can't be written to: %v", err)
	}
	if err := Ready(home+"/Trash", filepath.Join(usb, "none")); err != nil {
		t.Errorf("nothing is there: %v", err)
	}
}

func TestPutFails(t *testing.T) {
	t.Parallel()
	dir, closed := filepath.Join(t.TempDir(), "Trash"), t.TempDir()
	at := filepath.Join(closed, "x")
	os.Mkdir(at, 0o755)
	os.Chmod(closed, 0o555)
	defer os.Chmod(closed, 0o755)
	if Put(dir, at) == nil || Ready(dir, at) == nil {
		t.Error("it can't be moved")
	}
	if left, _ := os.ReadDir(filepath.Join(dir, "info")); len(left) != 0 {
		t.Errorf("a note is left for something that isn't in the trash: %v", left)
	}
}
