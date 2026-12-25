package machines

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/abno525/abgen/internal/box"
)

// inside stands for a project's container.
type inside struct {
	stuck  error // the project's home folder is odd
	keys   map[string]box.Key
	works  func(box.Key) error
	closed bool
}

func (i *inside) IsOpen(context.Context, string) bool { return !i.closed }
func (i *inside) Give(project, machine string, k box.Key) error {
	i.keys[project+" "+machine] = k
	return nil
}
func (i *inside) Take(_ context.Context, project, machine string) error {
	if i.stuck == nil {
		delete(i.keys, project+" "+machine)
	}
	return i.stuck
}
func (i *inside) Try(_ context.Context, project, alias string) error {
	for _, k := range i.keys {
		return i.works(k)
	}
	return errors.New("no key")
}

func setupAccess(t *testing.T) (*Machines, far, *inside, string) {
	m, f := setup(t)
	in := &inside{keys: map[string]box.Key{}, works: func(box.Key) error { return nil }}
	m.Inside = in
	m.lookup = func(context.Context, string) ([]string, error) { return []string{"fe80::1", "10.0.0.9"}, nil }
	return m, f, in, filepath.Join(f.home, ".ssh", "authorized_keys")
}

func access(t *testing.T, m *Machines) map[string][]Access {
	t.Helper()
	a, err := m.Access()
	if err != nil {
		t.Fatal(err)
	}
	return a
}

func TestAccess(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	m, f, in, file := setupAccess(t)
	const mine = "ssh-ed25519 AAAAmine ann@laptop" // without a line break at the end
	put(t, file, mine, 0o640)
	if err := m.Allow(ctx, "zeta", "workbox"); err != nil {
		t.Fatal(err)
	}
	k := in.keys["zeta workbox"]
	if k.Alias != "workbox" || k.Host != "192.0.2.7" || k.User != "ann" || k.Port != "22" || !strings.Contains(k.Private, "OPENSSH PRIVATE KEY") {
		t.Errorf("%+v", k)
	}
	if len(k.HostKeys) != 1 || k.HostKeys[0] != "ssh-ed25519 AAAAhost" {
		t.Errorf("how the machine proves that it is itself: %q", k.HostKeys)
	}
	lines := strings.Split(strings.TrimSpace(f.read("home/.ssh/authorized_keys")), "\n")
	if len(lines) != 2 || lines[0] != mine || !strings.HasPrefix(lines[1], "restrict,pty ssh-ed25519 AAAA") || !strings.HasSuffix(lines[1], " abgen:zeta") {
		t.Fatalf("%q", lines)
	}
	if strings.Contains(f.read("data/ssh.json"), "PRIVATE") {
		t.Error("the private key is kept a second time")
	}
	if a := access(t, m); len(a["zeta"]) != 1 || a["zeta"][0] != (Access{"workbox", false}) {
		t.Errorf("%+v", a)
	}
	if err := m.Allow(ctx, "zeta", "workbox"); err == nil {
		t.Error("given twice")
	}
	if err := m.Allow(ctx, "zeta", "bob@workbox"); err == nil {
		t.Error("inside, both would have the same name")
	}
	if err := m.Allow(ctx, "sky", "workbox"); err != nil {
		t.Fatal(err)
	}

	// The machine is off: the key is gone here, but still opens it.
	put(t, filepath.Join(f.dir, "down"), "", 0o644)
	if note, err := m.Revoke(ctx, "zeta", "workbox"); err != nil || !strings.Contains(note, "workbox") {
		t.Error(note, err)
	}
	if a := access(t, m)["zeta"]; len(in.keys) != 1 || len(a) != 1 || !a[0].Left {
		t.Errorf("%+v %+v", in.keys, a)
	}
	os.Remove(filepath.Join(f.dir, "down"))
	if note, err := m.Revoke(ctx, "zeta", "workbox"); err != nil || note != "" {
		t.Error(note, err)
	}
	got := strings.Split(strings.TrimSpace(f.read("home/.ssh/authorized_keys")), "\n")
	if len(got) != 2 || got[0] != mine || !strings.HasSuffix(got[1], " abgen:sky") {
		t.Errorf("%q", got)
	}
	if fi, _ := os.Stat(file); fi.Mode().Perm() != 0o640 {
		t.Error("its mode changed:", fi.Mode())
	}
	if len(access(t, m)["zeta"]) != 0 {
		t.Error("still shown")
	}
}

func TestAccessLink(t *testing.T) {
	t.Parallel()
	m, f, _, file := setupAccess(t)
	real := filepath.Join(f.home, "dotfiles", "keys")
	put(t, real, "", 0o600)
	os.MkdirAll(filepath.Dir(file), 0o700)
	os.Symlink(real, file)
	if err := m.Allow(context.Background(), "zeta", "workbox"); err != nil {
		t.Fatal(err)
	}
	if note, err := m.Revoke(context.Background(), "zeta", "workbox"); note != "" || err != nil {
		t.Fatal(note, err)
	}
	if fi, err := os.Lstat(file); err != nil || fi.Mode()&os.ModeSymlink == 0 || f.read("home/dotfiles/keys") != "" {
		t.Error("the link was replaced", err)
	}
}

func TestAccessThatDoesNotWork(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	m, f, in, _ := setupAccess(t)
	clean := func(why string) {
		t.Helper()
		if s := f.read("home/.ssh/authorized_keys"); s != "" || len(in.keys) != 0 || len(access(t, m)) != 0 {
			t.Errorf("%s: left behind: %q %v %v", why, s, in.keys, access(t, m))
		}
	}
	in.works = func(box.Key) error { return errors.New("No route to host") }
	if err := m.Allow(ctx, "zeta", "workbox"); err == nil || !strings.Contains(err.Error(), "No route to host") {
		t.Error(err)
	}
	clean("it can't be reached from inside")

	put(t, filepath.Join(f.dir, "G"), "user ann\nhostname box.lan\nport 22\n", 0o644)
	in.works = func(k box.Key) error {
		if k.Host != "10.0.0.9" {
			return errors.New("unknown name")
		}
		return nil
	}
	if err := m.Allow(ctx, "zeta", "workbox"); err != nil || in.keys["zeta workbox"].Host != "10.0.0.9" {
		t.Error("a name that only the PC knows:", err, in.keys)
	}
	m.Revoke(ctx, "zeta", "workbox")
	clean("taken back")

	for _, g := range []string{"proxyjump other", "proxycommand nc x 22"} {
		put(t, filepath.Join(f.dir, "G"), "user ann\nhostname box.lan\nport 22\n"+g+"\n", 0o644)
		if err := m.Allow(ctx, "zeta", "workbox"); err == nil {
			t.Error("behind another machine:", g)
		}
		clean(g)
	}
	put(t, filepath.Join(f.dir, "G"), "user ann\nhostname 192.0.2.7\nport 22\n", 0o644)
	in.closed = true
	if err := m.Allow(ctx, "zeta", "workbox"); err == nil {
		t.Error("nobody could try it")
	}
	clean("closed")
	in.closed = false
	put(t, filepath.Join(f.dir, "down"), "", 0o644)
	if err := m.Allow(ctx, "zeta", "workbox"); err == nil || !strings.Contains(err.Error(), "log in") {
		t.Error(err)
	}
	clean("off")
	os.Remove(filepath.Join(f.dir, "G"))
	if err := m.Allow(ctx, "zeta", "workbox"); err == nil || !strings.Contains(err.Error(), "Bad number") {
		t.Error("ssh's own words are missing:", err)
	}
}

// A new project can have the name of an older one. It gets nothing of it.
func TestForgetProject(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	m, _, _, _ := setupAccess(t)
	m.New("zeta", "workbox", "shell")
	if err := m.Allow(ctx, "zeta", "workbox"); err != nil {
		t.Fatal(err)
	}
	if err := m.Begin("zeta"); err != nil {
		t.Fatal(err)
	}
	if a := access(t, m)["zeta"]; len(m.Tabs("zeta")) != 0 || len(a) != 1 || !a[0].Left {
		t.Errorf("%+v %+v", m.Tabs("zeta"), a)
	}
}

// Whatever an agent did to its home folder, the machine must stop taking the key.
func TestTakeBackFromAnOddHome(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	m, f, in, _ := setupAccess(t)
	if err := m.Allow(ctx, "zeta", "workbox"); err != nil {
		t.Fatal(err)
	}
	in.stuck = errors.New("path escapes from parent")
	note, err := m.Revoke(ctx, "zeta", "workbox")
	if s := f.read("home/.ssh/authorized_keys"); s != "" || err != nil || note != "" || len(access(t, m)) != 0 {
		t.Errorf("%q %v; there: %q, listed: %v", note, err, s, access(t, m))
	}
	in.works = func(box.Key) error { return errors.New("no") }
	if err := m.Allow(ctx, "zeta", "workbox"); err == nil || f.read("home/.ssh/authorized_keys") != "" || len(access(t, m)) != 0 {
		t.Errorf("not undone: %v %q", err, f.read("home/.ssh/authorized_keys"))
	}
	in.works = func(box.Key) error { return nil }
	in.stuck = nil
	m.Allow(ctx, "zeta", "workbox")
	in.stuck = errors.New("path escapes from parent")
	put(t, filepath.Join(f.dir, "down"), "", 0o644)
	if note, _ := m.Revoke(ctx, "zeta", "workbox"); !strings.Contains(note, "path escapes") || !strings.Contains(note, "No route") {
		t.Errorf("neither side worked, and it says %q", note)
	}
	if a := access(t, m)["zeta"]; len(a) != 1 || a[0].Left || m.Drop("zeta", "workbox") == nil {
		t.Errorf("the project still has its key, and that is forgotten: %v", a)
	}
	in.stuck = nil
	if note, err := m.Revoke(ctx, "zeta", "workbox"); err != nil || !strings.Contains(note, "has no key any more") || !access(t, m)["zeta"][0].Left {
		t.Errorf("%q %v", note, err)
	}
}

// By now the name can mean another machine. The old one still has the key.
func TestTakeBackElsewhere(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	m, f, _, file := setupAccess(t)
	if err := m.Allow(ctx, "zeta", "workbox"); err != nil {
		t.Fatal(err)
	}
	put(t, file, "ssh-ed25519 AAAAother\n", 0o600)
	put(t, filepath.Join(f.dir, "G"), "user ann\nhostname 192.0.2.99\nport 22\n", 0o644)
	note, err := m.Revoke(ctx, "zeta", "workbox")
	if a := access(t, m)["zeta"]; err != nil || !strings.Contains(note, "192.0.2.7") || !strings.Contains(note, "abgen:zeta") || len(a) != 1 || !a[0].Left {
		t.Errorf("%q %v %v", note, err, a)
	}
	if err := m.Drop("zeta", "workbox"); err != nil || len(access(t, m)) != 0 {
		t.Error("the owner can't put an end to it:", err)
	}
	put(t, filepath.Join(f.dir, "G"), "user ann\nhostname 192.0.2.7\nport 22\n", 0o644)
	if err := m.Allow(ctx, "zeta", "workbox"); err != nil {
		t.Fatal(err)
	}
	if err := m.Drop("zeta", "workbox"); err == nil {
		t.Error("forgot a key that the project has")
	}
	put(t, file, "", 0o600) // the owner took it out by hand
	if note, err := m.Revoke(ctx, "zeta", "workbox"); err != nil || note != "" || len(access(t, m)) != 0 {
		t.Error(note, err)
	}
}

func TestTakeBackCantWrite(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	m, f, _, file := setupAccess(t)
	put(t, file, "ssh-ed25519 AAAAmine\n", 0o600)
	if err := m.Allow(ctx, "zeta", "workbox"); err != nil {
		t.Fatal(err)
	}
	before := f.read("home/.ssh/authorized_keys")
	os.Chmod(filepath.Dir(file), 0o500)
	defer os.Chmod(filepath.Dir(file), 0o700)
	note, err := m.Revoke(ctx, "zeta", "workbox")
	if err != nil || note == "" || !access(t, m)["zeta"][0].Left || f.read("home/.ssh/authorized_keys") != before {
		t.Errorf("%q %v %q", note, err, f.read("home/.ssh/authorized_keys"))
	}
}

func TestAccessCantBeRead(t *testing.T) {
	t.Parallel()
	m, _, _, _ := setupAccess(t)
	put(t, m.File, "{broken", 0o600)
	if a, err := m.Access(); err == nil {
		t.Errorf("it looks as if nobody has access: %v", a)
	}
}

func TestAccessDoesNotHang(t *testing.T) {
	t.Parallel()
	m, f, _, _ := setupAccess(t)
	put(t, filepath.Join(f.dir, "slow"), "", 0o600)
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	began := time.Now()
	if err := m.Allow(ctx, "zeta", "workbox"); err == nil || time.Since(began) > 5*time.Second {
		t.Error(err, time.Since(began))
	}
}
