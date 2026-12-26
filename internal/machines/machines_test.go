package machines

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/creack/pty"
)

// far is a machine for tests: a program in place of ssh that runs what the
// machine would run, in a home folder of its own.
type far struct{ dir, home string }

const fakeSSH = `#!/bin/bash
FAR='%'
printf '%s\n' "$@" >>"$FAR/args"; echo ---- >>"$FAR/args"
what=
while [ "$1" != -- ]; do [ "$1" = -G ] && what=G; shift; done
if [ "$what" = G ]; then
  [ -e "$FAR/slow" ] && exec sleep 30
  [ -e "$FAR/G" ] || { echo "config line 3: Bad number" >&2; exit 255; }
  cat "$FAR/G"; echo "controlpath $FAR/master"; exit
fi
[ -e "$FAR/down" ] && { echo "ssh: connect to host workbox port 22: No route to host" >&2; exit 255; }
echo "a greeting from the machine's own settings"
export HOME="$FAR/home" TMUX_TMPDIR="$FAR" SHELL=/bin/bash PATH=/usr/bin:/bin
unset TMUX
exec bash -c "$3"
`

func setup(t *testing.T) (*Machines, far) {
	t.Helper()
	dir, err := os.MkdirTemp("", "far") // short: tmux's socket goes here
	if err != nil {
		t.Fatal(err)
	}
	f := far{dir, filepath.Join(dir, "home")}
	put(t, filepath.Join(dir, "ssh"), strings.ReplaceAll(fakeSSH, "'%'", "'"+dir+"'"), 0o755)
	put(t, filepath.Join(dir, "config"), "Host workbox\n", 0o644)
	put(t, filepath.Join(dir, "G"), "user ann\nhostname 192.0.2.7\nport 22\n", 0o644)
	put(t, filepath.Join(f.home, ".bash_profile"), "PS1='$ '\n. ~/.bashrc\n", 0o644)
	put(t, filepath.Join(f.home, ".bashrc"), "", 0o644)
	put(t, filepath.Join(dir, "etc", "ssh_host_ed25519_key.pub"), "ssh-ed25519 AAAAhost root@workbox\n", 0o644)
	put(t, filepath.Join(dir, "etc", "ssh_host_odd_key.pub"), "Host * \n ProxyCommand x\n", 0o644)
	t.Cleanup(func() {
		c := exec.Command("tmux", "-L", "abgen", "kill-server")
		c.Env = append(os.Environ(), "TMUX_TMPDIR="+dir)
		c.Run()
		os.RemoveAll(dir)
	})
	return &Machines{File: filepath.Join(dir, "data", "ssh.json"), Config: filepath.Join(dir, "config"), Run: filepath.Join(dir, "run"),
		Home: "/home/ann", Root: "/home/ann/work", Program: filepath.Join(dir, "ssh"), etc: filepath.Join(dir, "etc")}, f
}

func put(t *testing.T, file, s string, mode os.FileMode) {
	t.Helper()
	os.MkdirAll(filepath.Dir(file), 0o700)
	syscall.ForkLock.RLock() // a program that another test starts now would keep it open, and nobody could run it
	defer syscall.ForkLock.RUnlock()
	if err := os.WriteFile(file, []byte(s), mode); err != nil {
		t.Fatal(err)
	}
}

func (f far) read(name string) string {
	b, _ := os.ReadFile(filepath.Join(f.dir, name))
	return string(b)
}

// screen runs the command on a terminal, types, and waits until it shows a text.
func screen(t *testing.T, cmd *exec.Cmd, typed, want string) (seen string, tty *os.File) {
	t.Helper()
	tty, err := pty.StartWithSize(cmd, &pty.Winsize{Cols: 100, Rows: 30})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cmd.Process.Kill(); tty.Close() })
	got := make(chan string, 100)
	go func() {
		b := make([]byte, 65536)
		for {
			n, err := tty.Read(b)
			if err != nil {
				close(got)
				return
			}
			got <- string(b[:n])
		}
	}()
	end := time.After(15 * time.Second)
	for {
		select {
		case s, ok := <-got:
			if seen += s; strings.Contains(seen, want) {
				go func() {
					for range got {
					}
				}()
				return seen, tty
			} else if !ok {
				t.Fatalf("it ended without %q: %q", want, seen)
			}
			if typed != "" && strings.Contains(seen, "$ ") {
				tty.WriteString(typed)
				typed = ""
			}
		case <-end:
			t.Fatalf("no %q in %q", want, seen)
		}
	}
}

func TestHosts(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	put(t, filepath.Join(dir, "config"), `
# Host comment
Host workbox pi "nas"
  HostName 10.0.0.2
host=attic
Host * !not web-? -oProxyCommand=x ann@x
Host code.example
	User git
Host github.com
Include more/*.conf
Match host other
  User ann
Include missing
Host pi last`, 0o600)
	put(t, filepath.Join(dir, "more", "a.conf"), "Host inner\nInclude ../config\n", 0o600)
	want := []string{"workbox", "pi", "nas", "attic", "inner", "last"}
	if got := hosts(filepath.Join(dir, "config"), dir); !slices.Equal(got, want) {
		t.Errorf("got %q, want %q", got, want)
	}
	if got := hosts(filepath.Join(dir, "none"), dir); len(got) != 0 {
		t.Errorf("no file: %q", got)
	}
}

func TestNames(t *testing.T) {
	t.Parallel()
	for name, want := range map[string]string{
		"workbox": "workbox", "ann@10.0.0.2": "ann@10.0.0.2", "ann@box.lan:2222": "ssh://ann@box.lan:2222", "box:22": "ssh://box:22",
		"": "", "-oProxyCommand=x": "", "ann@-x": "", "a b": "", "a;b": "", "x:99999": "", "x:": "", "a@b@c": "", "a/b": "", "x\n": "",
	} {
		if got, err := destination(name); got != want || (err == nil) != (want != "") {
			t.Errorf("%q: %q, %v", name, got, err)
		}
	}
}

func TestTabsAreKept(t *testing.T) {
	t.Parallel()
	m, _ := setup(t)
	id, err := m.New("zeta", "workbox", "shell")
	if err != nil || id != "ssh-1" {
		t.Fatal(id, err)
	}
	if id, err = m.New("zeta", "ann@other:2222", "claude"); err != nil || id != "ssh-2" {
		t.Fatal(id, err)
	}
	for _, bad := range [][3]string{{"zeta", "-x", "shell"}, {"zeta", "workbox", "preview"}, {"../x", "workbox", "shell"}} {
		if _, err := m.New(bad[0], bad[1], bad[2]); err == nil {
			t.Errorf("%q was taken", bad)
		}
	}
	again := &Machines{File: m.File, Config: m.Config, Program: m.Program, Run: m.Run}
	tabs := again.Tabs("zeta")
	if len(tabs) != 2 || tabs[0].ID != "ssh-1" || tabs[0].Machine != "workbox" || tabs[0].Kind != "shell" || tabs[1].Kind != "claude" {
		t.Errorf("%+v", tabs)
	}
	if len(again.Tabs("other")) != 0 {
		t.Error("another project has them too")
	}
	all, err := again.List()
	if err != nil || len(all) != 2 || all[0] != (Machine{"workbox", false}) || all[1] != (Machine{"ann@other:2222", true}) {
		t.Errorf("%+v %v", all, err)
	}
	if err := again.Forget("ann@other:2222"); err == nil {
		t.Error("forgot a machine that a tab is on")
	}
	if fi, _ := os.Stat(m.File); fi.Mode().Perm() != 0o600 {
		t.Error(fi.Mode())
	}
	os.WriteFile(m.File, []byte("{broken"), 0o600)
	if _, err := m.New("zeta", "workbox", "shell"); err == nil || string(must(os.ReadFile(m.File))) != "{broken" {
		t.Error("a file that can't be read was replaced:", err)
	}
}

func must(b []byte, _ error) []byte { return b }

func TestShellGoesOn(t *testing.T) {
	t.Parallel()
	m, f := setup(t)
	put(t, filepath.Join(f.home, "work", "zeta", "x"), "", 0o644)
	id, _ := m.New("zeta", "workbox", "shell")
	cmd, err := m.Attach("zeta", id)
	if err != nil {
		t.Fatal(err)
	}
	_, tty := screen(t, cmd, "pwd; umask; echo sum $((40+2)) $TERM\n", "sum 42")
	if args := f.read("args"); !strings.Contains(args, "\n--\nworkbox\nexec sh -c ") || !strings.Contains(args, "ControlMaster=auto") || !strings.Contains(args, "EscapeChar=none") {
		t.Error(args)
	}
	cmd.Process.Kill() // the page is closed
	tty.Close()
	cmd.Wait()
	cmd, _ = m.Attach("zeta", id)
	seen, tty := screen(t, cmd, "", "sum 42")
	if !strings.Contains(seen, f.home+"/work/zeta") {
		t.Errorf("not in the project's folder: %q", seen)
	}
	if strings.Contains(seen, "0077") {
		t.Errorf("what is made there is hidden from others, a web server for example: %q", seen)
	}
	tty.WriteString("exit\n")
	cmd.Wait()
	if code := cmd.ProcessState.ExitCode(); code != over {
		t.Fatalf("code %d", code)
	}
	if why := m.Ended("zeta", id, over); why == "" || len(m.Tabs("zeta")) != 0 {
		t.Errorf("the tab of an ended shell is still there: %q", why)
	}
}

func TestEnded(t *testing.T) {
	t.Parallel()
	m, _ := setup(t)
	id, _ := m.New("zeta", "workbox", "claude")
	for code, want := range map[int]string{0: "another window", broken: "tmux", 255: "connection to workbox", over: "has ended", 1: "workbox", -1: ""} {
		if got := m.Ended("zeta", id, code); !strings.Contains(got, want) || (got == "") != (want == "") {
			t.Errorf("%d: %q", code, got)
		}
	}
	if len(m.Tabs("zeta")) != 1 {
		t.Error("an agent's tab is gone")
	}
}

// If tmux can't start, its message must stay on the screen, and so must the tab.
func TestTmuxFails(t *testing.T) {
	t.Parallel()
	m, f := setup(t)
	put(t, filepath.Join(f.home, "odd", "tmux"), "#!/bin/sh\necho no server for you >&2; exit 1\n", 0o755)
	put(t, filepath.Join(f.dir, "ssh"), strings.Replace(f.read("ssh"), "PATH=/usr/bin", `PATH="$FAR/home/odd":/usr/bin`, 1), 0o755)
	id, _ := m.New("zeta", "workbox", "shell")
	cmd, _ := m.Attach("zeta", id)
	screen(t, cmd, "", "no server for you")
	cmd.Wait()
	m.Ended("zeta", id, cmd.ProcessState.ExitCode())
	if code := cmd.ProcessState.ExitCode(); code != broken || len(m.Tabs("zeta")) != 1 {
		t.Errorf("code %d, tabs %v", code, m.Tabs("zeta"))
	}
}

func TestAgentThere(t *testing.T) {
	t.Parallel()
	m, f := setup(t)
	put(t, filepath.Join(f.home, "own", "claude"), `#!/bin/bash
[ -e "$ABGEN_TAB/state" ] && echo STALE >>~/stale; echo "$*" >>~/runs; echo "key=$CLAUDE_CODE_OAUTH_TOKEN$DEEPSEEK_API_KEY." >>~/runs
hook() { jq -r ".hooks.$1[0].hooks[0].command" "$2"; }
echo '{"a":1,"session_id":"t-1","b":"c"}' | sh -c "$(hook SessionStart "$2")"; sh -c "$(hook Stop "$2")"
mkdir -p ~/.claude/projects/p; touch ~/.claude/projects/p/t-1.jsonl
echo "I AM CLAUDE"; read -r _
`, 0o755)
	put(t, filepath.Join(f.home, ".bashrc"), "PATH=~/own:$PATH\n", 0o644) // only an interactive shell finds it
	id, _ := m.New("żółć", "workbox", "claude")                           // a name without a letter that tmux or a file name would do
	cmd, _ := m.Attach("żółć", id)
	_, tty := screen(t, cmd, "", "I AM CLAUDE")
	if got := m.Agents(); len(got) != 0 {
		t.Errorf("nobody looked at it yet: %+v", got)
	}
	for range 5 {
		if m.Tabs("żółć")[0].Agent != "" {
			t.Fatal("asked without a connection that is there already")
		}
		time.Sleep(30 * time.Millisecond)
	}
	if n := strings.Count(f.read("args"), "----"); n != 2 { // Attach, and the question where the connection would be
		t.Errorf("%d times ssh: %s", n, f.read("args"))
	}
	put(t, filepath.Join(f.dir, "master"), "", 0o600)
	m.seen.Lock()
	m.states["workbox"].asked = time.Time{}
	m.seen.Unlock()
	if !strings.Contains(f.read("args"), "\nForwardAgent=no\n") {
		t.Error("the owner's keys are forwarded to an agent")
	}
	for end := time.Now().Add(10 * time.Second); m.Tabs("żółć")[0].Agent != "waiting"; time.Sleep(50 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatalf("state: %+v", m.Tabs("żółć"))
		}
	}
	if got := m.Agents(); len(got) != 1 || got[0].Name != "żółć" || got[0].Tabs[0].Agent != "waiting" {
		t.Errorf("%+v", got)
	}
	last := strings.Split(f.read("args"), "----\n")
	if a := last[len(last)-2]; strings.Index(a, "ControlPath="+f.dir+"/master\n") > strings.Index(a, "ControlPath="+m.Run) || !strings.Contains(a, "\nProxyCommand=false\n") || !strings.Contains(a, "\nBatchMode=yes\n") {
		t.Errorf("it could log in anew, again and again: %s", a)
	}
	tty.WriteString("\r")
	time.Sleep(300 * time.Millisecond)
	tty.WriteString("\r") // "Press Enter to start it again"
	for end := time.Now().Add(10 * time.Second); strings.Count(f.read("home/runs"), "key=") < 2; time.Sleep(50 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal(f.read("home/runs"))
		}
	}
	if runs := strings.Split(f.read("home/runs"), "\n"); strings.Contains(runs[0], "--resume") || !strings.HasSuffix(runs[2], "--resume t-1") || runs[1] != "key=." {
		t.Errorf("%q", runs)
	}
	if s := f.read("home/.cache/abgen/claude.json"); strings.Contains(s, "sandbox") {
		t.Error("the machine's own protection is switched off:", s)
	}

	// The machine starts again: the last word of a Claude that was killed isn't true any more.
	put(t, filepath.Join(f.home, ".cache/abgen/tabs", nameThere(t, m, "żółć"), "state"), "working\n", 0o600)
	kill := exec.Command("tmux", "-L", "abgen", "kill-server")
	kill.Env = append(os.Environ(), "TMUX_TMPDIR="+f.dir)
	if out, err := kill.CombinedOutput(); err != nil {
		t.Fatal(err, string(out))
	}
	cmd.Wait()
	cmd, _ = m.Attach("żółć", id)
	screen(t, cmd, "", "I AM CLAUDE")
	if f.read("home/stale") != "" {
		t.Error("it says that Claude works, but that was the one before")
	}

	os.Remove(filepath.Join(f.home, "own", "claude"))
	id, _ = m.New("zeta", "workbox", "claude")
	cmd, _ = m.Attach("zeta", id)
	screen(t, cmd, "", "Claude Code isn't installed")
	if _, err := m.New("zeta", "workbox", "deepseek"); err == nil {
		t.Error("the key for DeepSeek would have to go to that machine")
	}
}

func nameThere(t *testing.T, m *Machines, project string) string {
	t.Helper()
	all, err := m.load()
	if err != nil || len(all.Projects[project].Tabs) == 0 {
		t.Fatal("no tab", err)
	}
	return all.Projects[project].Tabs[0].Name
}

func TestWithoutTmux(t *testing.T) {
	t.Parallel()
	m, f := setup(t)
	for _, p := range []string{"sh", "bash", "base64", "mkdir", "mv", "cat", "rm", "id", "hostname"} {
		at, err := exec.LookPath(p)
		if err != nil {
			t.Skip(err)
		}
		os.MkdirAll(filepath.Join(f.home, "few"), 0o700)
		os.Symlink(at, filepath.Join(f.home, "few", p))
	}
	s := strings.Replace(f.read("ssh"), `PATH=/usr/bin:/bin`, `PATH="$FAR/home/few"`, 1)
	put(t, filepath.Join(f.dir, "ssh"), s, 0o755)
	m.path = "$HOME/none"
	id, _ := m.New("zeta", "workbox", "shell")
	cmd, _ := m.Attach("zeta", id)
	seen, _ := screen(t, cmd, "echo sum $((40+2))\n", "sum 42")
	if !strings.Contains(seen, "\x1b]7490;plain\x07") || !strings.Contains(seen, "no tmux") {
		t.Errorf("%q", seen)
	}
}

func TestClose(t *testing.T) {
	t.Parallel()
	m, f := setup(t)
	id, _ := m.New("zeta", "workbox", "shell")
	cmd, _ := m.Attach("zeta", id)
	screen(t, cmd, "echo sum $((40+2))\n", "sum 42")
	if note, err := m.Close(context.Background(), "zeta", id); err != nil || note != "" {
		t.Error(note, err)
	}
	cmd.Wait()
	if len(m.Tabs("zeta")) != 0 {
		t.Error("still there")
	}
	if _, err := m.Attach("zeta", id); err == nil {
		t.Error("a window that still shows it could start it again")
	}
	if left, _ := os.ReadDir(filepath.Join(f.home, ".cache/abgen/tabs")); len(left) != 0 {
		t.Error(left)
	}
	id, _ = m.New("zeta", "workbox", "claude")
	put(t, filepath.Join(f.dir, "down"), "", 0o644)
	note, err := m.Close(context.Background(), "zeta", id)
	if err != nil || !strings.Contains(note, "workbox") || len(m.Tabs("zeta")) != 0 {
		t.Error("a machine that is off:", note, err)
	}
}

func TestPictureThere(t *testing.T) {
	t.Parallel()
	m, f := setup(t)
	id, _ := m.New("zeta", "workbox", "claude")
	png := "\x89PNG\r\n\x1a\n\x00rest"
	at, err := m.Paste(context.Background(), "zeta", id, []byte(png))
	if err != nil || !strings.HasPrefix(at, f.home+"/.cache/abgen/pasted/") || !strings.HasSuffix(at, ".png") {
		t.Fatal(at, err)
	}
	if string(must(os.ReadFile(at))) != png {
		t.Error("not the same picture")
	}
	if a := f.read("args"); !strings.Contains(a, "\nBatchMode=yes\n") {
		t.Error("it could wait for a password that nobody sees:", a)
	}
	if _, err := m.Paste(context.Background(), "zeta", id, []byte("#!/bin/sh")); err == nil {
		t.Error("not a picture, but taken")
	}
}

func TestNoEndOfWords(t *testing.T) {
	t.Parallel()
	m, _ := setup(t)
	out, _, err := m.call(context.Background(), "workbox", "echo first; head -c 30000000 /dev/zero | tr '\\0' x", nil)
	if err != nil || !strings.HasPrefix(out, "first") || len(out) > 2<<20 {
		t.Errorf("kept %d bytes, %v", len(out), err)
	}
}
