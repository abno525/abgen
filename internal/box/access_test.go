package box

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestGiveAndTake(t *testing.T) {
	t.Parallel()
	b := pc(t)
	home := filepath.Join(b.Data, "homes", "zz test")
	put(t, home, map[string]string{".ssh/config": "Host own\n"})
	k := Key{Alias: "workbox", Host: "10.0.0.9", User: "ann", Port: "2222", Private: "PRIVATE\n", HostKeys: []string{"ssh-ed25519 AAAA"}}
	for range 2 {
		if err := b.Give("zz test", "ann@workbox:2222", k); err != nil {
			t.Fatal(err)
		}
	}
	read := func(f string) string { s, _ := os.ReadFile(filepath.Join(home, ".ssh", f)); return string(s) }
	if got := read("config"); got != "Include abgen/*.conf\nHost own\n" {
		t.Errorf("%q", got)
	}
	conf := read("abgen/ann@workbox:2222.conf")
	for _, want := range []string{"Host workbox\n", "HostName 10.0.0.9\n", "User ann\n", "Port 2222\n", "IdentitiesOnly yes\n", "StrictHostKeyChecking yes\n", "IdentityFile ~/.ssh/abgen/ann@workbox:2222.key\n"} {
		if !strings.Contains(conf, want) {
			t.Errorf("no %q in %q", want, conf)
		}
	}
	if got := read("abgen/ann@workbox:2222.hosts"); got != "workbox ssh-ed25519 AAAA\n" {
		t.Errorf("%q", got)
	}
	if fi, err := os.Stat(filepath.Join(home, ".ssh/abgen/ann@workbox:2222.key")); err != nil || fi.Mode().Perm() != 0o600 {
		t.Error(fi, err)
	}
	k.HostKeys = nil
	if err := b.Give("zz test", "other", k); err != nil || !strings.Contains(read("abgen/other.conf"), "StrictHostKeyChecking accept-new\n") {
		t.Error(err, read("abgen/other.conf"))
	}
	if err := b.Take(context.Background(), "zz test", "ann@workbox:2222"); err != nil {
		t.Fatal(err)
	}
	left, _ := os.ReadDir(filepath.Join(home, ".ssh/abgen"))
	if len(left) != 3 || !strings.HasPrefix(left[0].Name(), "other.") {
		t.Error(left)
	}
	if err := b.Take(context.Background(), "never", "x"); err != nil {
		t.Error("nothing to take:", err)
	}
}

// An agent owns its home folder: a link there must not lead the panel out.
func TestGiveFollowsNoLink(t *testing.T) {
	t.Parallel()
	b := pc(t)
	home, out := filepath.Join(b.Data, "homes", "zz test"), t.TempDir()
	put(t, home, map[string]string{"x": ""})
	os.Symlink(out, filepath.Join(home, ".ssh"))
	if err := b.Give("zz test", "workbox", Key{Alias: "workbox", Private: "PRIVATE"}); err == nil {
		t.Error("followed")
	}
	if got, _ := os.ReadDir(out); len(got) != 0 {
		t.Error(got)
	}
}

// An agent can leave anything there. What can be removed is, and connections end.
func TestTakeFromAnOddHome(t *testing.T) {
	t.Parallel()
	b := pc(t)
	home := filepath.Join(b.Data, "homes", "zz test")
	put(t, home, map[string]string{".ssh/abgen": "a file"})
	if err := b.Take(context.Background(), "zz test", "workbox"); err != nil {
		t.Error("there is no key, so nothing to complain about:", err)
	}
	if err := b.Give("zz test", "workbox", Key{Alias: "workbox"}); err == nil {
		t.Error("where did it go?")
	}
}
