package setup

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/abno525/abgen/internal/cloudflare"
)

var ctx = context.Background()

type fakeCloud struct {
	has bool
	err error
}

func (f *fakeCloud) Has() bool     { return f.has }
func (f *fakeCloud) Remove() error { f.has = false; return nil }
func (f *fakeCloud) Workers(context.Context) ([]cloudflare.Worker, error) {
	return make([]cloudflare.Worker, 3), f.err
}

// pc is a PC that has only the programs that a test puts there.
type pc struct {
	*Setup
	t   *testing.T
	bin string
}

func newPC(t *testing.T) *pc {
	t.Helper()
	p := &pc{t: t, bin: t.TempDir()}
	home := t.TempDir()
	t.Setenv("PATH", p.bin)
	t.Setenv("HOME", home)
	for _, real := range []string{"sh", "bash", "cat", "sleep", "chmod", "mkdir"} {
		at, err := exec.LookPath("/usr/bin/" + real)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(at, filepath.Join(p.bin, real)); err != nil {
			t.Fatal(err)
		}
	}
	p.Setup = &Setup{Home: home, Keys: filepath.Join(home, "keys"), Cloud: &fakeCloud{}, release: filepath.Join(home, "os-release")}
	p.system("ID=\"opensuse-tumbleweed\"\nID_LIKE=\"opensuse suse\"\n")
	return p
}

func (p *pc) system(release string) { p.file(p.release, release, 0o644) }
func (p *pc) has(name, script string) {
	p.file(filepath.Join(p.bin, name), "#!/bin/sh\n"+script+"\n", 0o755)
}
func (p *pc) file(at, text string, mode os.FileMode) {
	p.t.Helper()
	if err := errors.Join(os.MkdirAll(filepath.Dir(at), 0o755), os.WriteFile(at, []byte(text), mode)); err != nil {
		p.t.Fatal(err)
	}
}
func (p *pc) programs() {
	for _, n := range []string{"podman", "pasta", "curl", "gh", "ssh", "notify-send"} {
		p.has(n, "echo 65536")
	}
	real, err := exec.LookPath("/usr/bin/git")
	if err != nil {
		p.t.Fatal(err)
	}
	os.Symlink(real, filepath.Join(p.bin, "git"))
}

// is checks a part, and that its note has the words.
func (p *pc) is(part, state, next, words string) Part {
	p.t.Helper()
	got, ok := p.Look(ctx, part)
	if !ok || got.State != state || got.Next != next || !strings.Contains(got.Note, words) {
		p.t.Errorf("%s: %+v, not %s %q with %q", part, got, state, next, words)
	}
	return got
}

func TestNothingIsThere(t *testing.T) {
	p := newPC(t)
	for part, next := range map[string]string{"git": "programs", "podman": "programs", "claude": "programs", "github": "programs", "cloudflare": "cloudflare", "deepseek": "programs"} {
		got := p.is(part, "todo", next, "")
		if want := slices.Contains([]string{"git", "podman", "claude"}, part); got.Needed != want || got.Key || got.Note == "" {
			t.Errorf("%s: %+v", part, got)
		}
	}
	if _, ok := p.Look(ctx, "weather"); ok {
		t.Error("there is no such part")
	}
}

func TestGit(t *testing.T) {
	p := newPC(t)
	p.programs()
	p.is("git", "todo", "identity", "name")
	for _, wrong := range [][2]string{{"", "a@b.c"}, {"Ann", ""}, {"Ann", "ann"}, {"Ann", "a b@c.d"}, {"A\nnn", "a@b.c"}, {"Ann <x>", "a@b.c"}, {"Ann", "a@b.c>"}, {"-Ann", "@"}} {
		if err := p.Introduce(ctx, wrong[0], wrong[1]); err == nil {
			t.Errorf("%q was taken", wrong)
		}
	}
	p.is("git", "todo", "identity", "name")
	p.file(filepath.Join(p.Home, ".gitconfig"), "[user]\n\tname = Ann\n", 0o644)
	p.is("git", "todo", "identity", "name") // an email is needed too
	if err := p.Introduce(ctx, " Ann Lee ", " ann@example.org "); err != nil {
		t.Fatal(err)
	}
	p.is("git", "ready", "", "Ann Lee <ann@example.org>")
	if b, _ := os.ReadFile(filepath.Join(p.Home, ".gitconfig")); !strings.Contains(string(b), "ann@example.org") {
		t.Errorf("git's own settings: %s", b)
	}
}

// The name can be in a file that the usual one includes.
func TestGitIncludes(t *testing.T) {
	p := newPC(t)
	p.programs()
	p.file(filepath.Join(p.Home, "me"), "[user]\n\tname = Ann\n\temail = ann@example.org\n", 0o644)
	p.file(filepath.Join(p.Home, ".gitconfig"), "[include]\n\tpath = ~/me\n", 0o644)
	p.is("git", "ready", "", "Ann <ann@example.org>")
}

func TestWhoOnGitHub(t *testing.T) {
	p := newPC(t)
	if name, email := p.Who(ctx); name+email != "" {
		t.Errorf("without gh: %q %q", name, email)
	}
	p.has("gh", `[ "$1 $2" = "api user" ] && printf 'Ann Lee\t12+ann@users.noreply.github.com\n'`)
	if name, email := p.Who(ctx); name != "Ann Lee" || email != "12+ann@users.noreply.github.com" {
		t.Errorf("%q %q", name, email)
	}
}

func TestPodman(t *testing.T) {
	p := newPC(t)
	p.programs()
	p.is("podman", "ready", "", "container")
	p.has("podman", "echo 1")
	p.is("podman", "broken", "ids", "subuid")
	p.has("podman", "echo cannot do it >&2; exit 125")
	p.is("podman", "broken", "", "cannot do it")
	p.has("podman", "echo 65536")
	p.has("pasta", `for a; do [ "$a" = --map-guest-addr ] && exit 1; done; exit 0`)
	p.is("podman", "broken", "", "too old")
	os.Remove(filepath.Join(p.bin, "pasta"))
	p.is("podman", "todo", "programs", "")
}

func TestGitHub(t *testing.T) {
	p := newPC(t)
	p.has("gh", "echo ann")
	p.is("github", "ready", "", "ann")
	for said, want := range map[string]Part{
		"To get started with GitHub CLI, please run:  gh auth login": {State: "todo", Next: "github"},
		"gh: Bad credentials (HTTP 401)":                             {State: "todo", Next: "github"},
		"error connecting to api.github.com":                         {State: "broken", Next: ""},
	} {
		p.has("gh", "echo '"+said+"' >&2; exit 1")
		p.is("github", want.State, want.Next, "")
	}
}

func TestCloudflare(t *testing.T) {
	p := newPC(t)
	f := p.Cloud.(*fakeCloud)
	f.has = true
	if got := p.is("cloudflare", "ready", "cloudflare", "3 Workers"); !got.Key {
		t.Errorf("it can be removed: %+v", got)
	}
	f.err = errors.New("invalid token")
	if got := p.is("cloudflare", "broken", "cloudflare", "invalid token"); !got.Key {
		t.Errorf("it can be removed: %+v", got)
	}
	if err := p.Forget("cloudflare"); err != nil || f.has {
		t.Errorf("it stayed: %v", err)
	}
}

func TestClaude(t *testing.T) {
	p := newPC(t)
	p.has("curl", "")
	program := filepath.Join(p.Home, ".local/bin/claude")
	p.file(program, "half a download", 0o644)
	p.is("claude", "todo", "claude", "isn't installed")
	os.Remove(program)
	p.file(program, "#!/bin/sh\n", 0o755)
	if got := p.is("claude", "ready", "", "log in once"); got.Needed || got.Key {
		t.Errorf("%+v", got)
	}
	if err := p.Keep(ctx, "claude", "sk-ant-oat01-abc"); err == nil || !strings.Contains(err.Error(), "keeps no key") {
		t.Error("abgen may not collect Claude's logins")
	}
	// Whoever makes a token puts it there without the page.
	p.file(filepath.Join(p.Keys, "claude-token"), "sk-ant-oat01-abc\n", 0o600)
	if got := p.is("claude", "ready", "", "claude-token"); !got.Key || strings.Contains(got.Note, "sk-") {
		t.Errorf("%+v", got)
	}
	for range 2 { // it may be gone already
		if err := p.Forget("claude"); err != nil {
			t.Fatal(err)
		}
	}
	p.is("claude", "ready", "", "log in once")
	if p.Forget("../x") == nil || p.Keep(ctx, "../x", "sk-right") == nil {
		t.Error("there is no such key")
	}
}

func TestDeepSeek(t *testing.T) {
	p := newPC(t)
	answer := 0
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if answer != 0 {
			w.WriteHeader(answer)
		} else if r.URL.Path != "/models" || r.Header.Get("Authorization") != "Bearer sk-right" {
			w.WriteHeader(401)
		}
	}))
	defer s.Close()
	p.DeepSeek = s.URL
	p.file(filepath.Join(p.Home, ".local/bin/omp"), "#!/bin/sh\n", 0o755)
	p.is("deepseek", "todo", "key", "")
	for _, wrong := range []string{"", "right", "sk-wrong", "sk-two words", "sk-r\u00fcght"} {
		if err := p.Keep(ctx, "deepseek", wrong); err == nil {
			t.Errorf("%q was taken", wrong)
		}
	}
	p.is("deepseek", "todo", "key", "")
	if err := p.Keep(ctx, "deepseek", " sk-right\n"); err != nil {
		t.Fatal(err)
	}
	if fi, err := os.Stat(filepath.Join(p.Keys, "deepseek-key")); err != nil || fi.Mode().Perm() != 0o600 {
		t.Errorf("others can read it: %v %v", fi, err)
	}
	if got := p.is("deepseek", "ready", "key", "omp"); !got.Key {
		t.Errorf("%+v", got)
	}
	p.file(filepath.Join(p.Keys, "deepseek-key"), "sk-old\n", 0o600)
	p.is("deepseek", "broken", "key", "doesn't take")
	answer = 500
	p.is("deepseek", "broken", "key", "can't be asked")
	s.Close()
	p.is("deepseek", "broken", "key", "can't be asked")
}

func TestPrograms(t *testing.T) {
	p := newPC(t)
	for release, command := range map[string]string{
		"ID=\"opensuse-tumbleweed\"\nID_LIKE=\"opensuse suse\"\n": "sudo zypper --non-interactive install git podman passt curl gh openssh-clients libnotify-tools",
		"NAME=\"Fedora Linux\"\nID=fedora\n":                      "sudo dnf install -y git podman passt curl gh openssh-clients libnotify",
		"ID=ubuntu\nID_LIKE=debian\n":                             "sudo apt-get update && sudo apt-get install --yes git podman uidmap passt curl gh openssh-client libnotify-bin",
		"ID=debian\n":                                             "sudo apt-get update && sudo apt-get install --yes git podman uidmap passt curl gh openssh-client libnotify-bin",
		"ID=cachyos\nID_LIKE=arch\n":                              "sudo pacman -S --needed --noconfirm git podman passt curl github-cli openssh libnotify",
		"ID=nixos\n":                                              "",
		"ID=opensuse-microos\nID_LIKE=\"suse opensuse\"\n":        "", // nothing can be installed into the running system
		"ID=fedora\nVARIANT_ID=silverblue\nOSTREE_VERSION='43'\n": "",
		"": "",
	} {
		p.system(release)
		got := p.Plan("programs")
		if got.Command != command || len(got.Names) != 7 {
			t.Errorf("%q: %+v", release, got)
		}
		if command == "" {
			if err := p.Install("programs"); err == nil || p.Job().What != "" {
				t.Errorf("%q: it can't be installed here", release)
			}
		}
	}
	p.system("ID=fedora\n")
	p.programs()
	os.Remove(filepath.Join(p.bin, "podman"))
	if got := p.Plan("programs"); got.Command != "sudo dnf install -y podman" || !slices.Equal(got.Names, []string{"Podman"}) {
		t.Errorf("%+v", got)
	}
}

func (p *pc) wait() Job {
	p.t.Helper()
	for range 500 {
		if j := p.Job(); j.Ended {
			return j
		}
		time.Sleep(10 * time.Millisecond)
	}
	p.t.Fatal("it doesn't end")
	return Job{}
}

func TestInstallPrograms(t *testing.T) {
	p := newPC(t)
	if j := p.Job(); j.What != "" || !j.Ended {
		t.Errorf("nothing was installed: %+v", j)
	}
	if err := p.Install("weather"); err == nil {
		t.Error("there is no such program")
	}
	// Without pkexec, and then with one that the owner closes.
	p.Install("programs")
	if j := p.wait(); !strings.Contains(j.Error, "terminal") {
		t.Errorf("%+v", j)
	}
	p.has("pkexec", "exit 126")
	p.Install("programs")
	if j := p.wait(); !strings.Contains(j.Error, "password") {
		t.Errorf("%+v", j)
	}
	p.has("pkexec", `[ "$1 $2" = "sh -c" ] || exit 9; echo "as root: $3"; for i in git podman pasta curl gh ssh notify-send; do printf '#!/bin/sh\n' >`+p.bin+`/$i; chmod +x `+p.bin+`/$i; done`)
	if err := p.Install("programs"); err != nil {
		t.Fatal(err)
	}
	if j := p.wait(); j.Error != "" || j.What != "programs" || !strings.Contains(j.Output, "as root: ") || !strings.Contains(j.Output, "zypper --non-interactive install git podman") || strings.Contains(j.Output, "sudo") {
		t.Errorf("%+v", j)
	}
	if err := p.Install("programs"); err == nil {
		t.Error("nothing is missing")
	}
	// The package manager says that all is well, but it isn't.
	os.Remove(filepath.Join(p.bin, "git"))
	p.has("pkexec", "echo done")
	p.Install("programs")
	if j := p.wait(); !strings.Contains(j.Error, "missing: Git") {
		t.Errorf("%+v", j)
	}
}

func TestCurlFirst(t *testing.T) {
	p := newPC(t)
	p.is("claude", "todo", "programs", "curl")
	p.is("deepseek", "todo", "programs", "curl")
	p.has("curl", "")
	p.is("claude", "todo", "claude", "")
	p.is("deepseek", "todo", "omp", "")
}

func TestIDs(t *testing.T) {
	p := newPC(t)
	p.programs()
	p.has("podman", `[ "$1 $2" = "system migrate" ] && : >`+p.bin+`/migrated; [ -e `+p.bin+`/migrated ] && echo 2 || echo 1`)
	p.etc = t.TempDir()
	me := p.name()
	is := func(from, to string) {
		t.Helper()
		want := "sudo usermod --add-subuids " + from + "-" + to + " --add-subgids " + from + "-" + to + " '" + me + "' && podman system migrate"
		if got := p.Plan("ids"); got.Command != want {
			t.Errorf("%+v, want %s", got, want)
		}
	}
	is("100000", "165535")
	p.file(filepath.Join(p.etc, "subuid"), "bob:100000:65536\n\nodd\n", 0o644)
	p.file(filepath.Join(p.etc, "subgid"), "bob:200000:65536\n", 0o644)
	is("265536", "331071") // nobody else's

	p.has("pkexec", "echo as root: $*; exit 126")
	p.Install("ids")
	if j := p.wait(); !strings.Contains(j.Error, "password was closed") {
		t.Errorf("%+v", j)
	}
	p.has("pkexec", "echo as root: $*")
	if err := p.Install("ids"); err != nil {
		t.Fatal(err)
	}
	if j := p.wait(); j.Error != "" || !strings.Contains(j.Output, "as root: usermod --add-subuids 265536-331071 --add-subgids 265536-331071 "+me) {
		t.Errorf("%+v", j)
	}
	p.is("podman", "ready", "", "")
	os.Remove(filepath.Join(p.bin, "migrated"))
	p.has("podman", "echo 1")
	p.Install("ids")
	if j := p.wait(); !strings.Contains(j.Error, "subuid") {
		t.Errorf("it didn't help: %+v", j)
	}
}

func TestInstallAgents(t *testing.T) {
	for what, c := range map[string]struct{ address, program string }{
		"claude": {"https://claude.ai/install.sh", "claude"},
		"omp":    {"https://omp.sh/install", "omp"},
	} {
		p := newPC(t)
		p.has("curl", "echo no network >&2; exit 6")
		p.Install(what)
		if j := p.wait(); !strings.Contains(j.Error, "exit status 6") || !strings.Contains(j.Output, "no network") {
			t.Errorf("%s: a failed download: %+v", what, j)
		}
		p.has("curl", `for a; do u=$a; done; echo "echo from $u; mkdir -p $HOME/.local/bin; echo x >$HOME/.local/bin/`+c.program+`; chmod +x $HOME/.local/bin/`+c.program+`"`)
		if got := p.Plan(what); len(got.Names) != 1 || !strings.HasPrefix(got.Command, "curl -fsSL "+c.address+" | ") {
			t.Errorf("%s: the owner sees %+v", what, got)
		}
		if err := p.Install(what); err != nil {
			t.Fatal(err)
		}
		if j := p.wait(); j.Error != "" || !strings.Contains(j.Output, "from "+c.address) {
			t.Errorf("%s: %+v", what, j)
		}
		if err := p.Install(what); err == nil {
			t.Errorf("%s is there already", what)
		}
	}
}

func TestOneInstallAtATime(t *testing.T) {
	p := newPC(t)
	p.has("curl", "echo 'sleep 0.3'")
	if err := p.Install("claude"); err != nil {
		t.Fatal(err)
	}
	if err := p.Install("omp"); err == nil {
		t.Error("two at once")
	}
	if j := p.wait(); !strings.Contains(j.Error, "claude") {
		t.Errorf("the installer did nothing: %+v", j)
	}
}

func TestConnectGitHub(t *testing.T) {
	p := newPC(t)
	if _, err := p.Connect(); err == nil {
		t.Error("without gh")
	}
	p.has("gh", `[ "$*" = "auth login --hostname github.com --git-protocol https --web" ] || exit 9
echo x >>`+p.Home+`/asked; echo >&2; echo "! First copy your one-time code: AB12-CD34" >&2
echo "Open this URL to continue in your web browser: https://github.com/login/device" >&2
while [ ! -e `+p.Home+`/yes ]; do sleep 0.02; done; echo "Logged in as ann" >&2`)
	l, err := p.Connect()
	if err != nil || l.Code != "AB12-CD34" || l.Address != "https://github.com/login/device" || l.Ended {
		t.Fatalf("%+v %v", l, err)
	}
	if again, err := p.Connect(); err != nil || again != l {
		t.Errorf("another code while one waits: %+v %v", again, err)
	}
	if b, _ := os.ReadFile(p.Home + "/asked"); string(b) != "x\n" {
		t.Errorf("gh runs more than once: %q", b)
	}
	p.file(p.Home+"/yes", "", 0o644)
	if l = p.ended(); l.Error != "" {
		t.Errorf("%+v", l)
	}

	p.has("gh", `echo "! One-time code (EF56-GH78) copied to clipboard" >&2; sleep 0.1; echo "failed to authenticate: the code has expired" >&2; exit 1`)
	if l, err = p.Connect(); err != nil || l.Code != "EF56-GH78" {
		t.Errorf("%+v %v", l, err)
	}
	if l = p.ended(); !strings.Contains(l.Error, "expired") {
		t.Errorf("%+v", l)
	}
	p.has("gh", `echo "The value of the GH_TOKEN environment variable is being used" >&2; exit 1`)
	if _, err = p.Connect(); err == nil || !strings.Contains(err.Error(), "GH_TOKEN") {
		t.Errorf("no code came: %v", err)
	}
}

func (p *pc) ended() Login {
	p.t.Helper()
	for range 500 {
		if l := p.Login(); l.Ended {
			return l
		}
		time.Sleep(10 * time.Millisecond)
	}
	p.t.Fatal("it doesn't end")
	return Login{}
}

func TestCancelGitHub(t *testing.T) {
	p := newPC(t)
	p.Cancel() // nothing runs
	p.has("gh", `echo "code: AB12-CD34" >&2; echo $$ >`+p.Home+`/pid; exec sleep 60`)
	if _, err := p.Connect(); err != nil {
		t.Fatal(err)
	}
	p.Cancel()
	if l := p.Login(); !l.Ended || l.Code != "" {
		t.Errorf("%+v", l)
	}
	p.has("gh", `echo "code: EF56-GH78" >&2`)
	if l, err := p.Connect(); err != nil || l.Code != "EF56-GH78" {
		t.Errorf("right after cancelling: %+v %v", l, err)
	}
	b, _ := os.ReadFile(p.Home + "/pid")
	for i := 0; ; i++ {
		if _, err := os.Stat("/proc/" + strings.TrimSpace(string(b))); err != nil {
			break
		} else if i > 300 {
			t.Fatal("gh still waits")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestSaid(t *testing.T) {
	var s said
	s.Write([]byte("Loading\r\n\x1b[32mgit\x1b[0m 10%\rgit 40%\r"))
	s.Write([]byte("git 100%\r\nDone.\n\n"))
	if got := s.String(); got != "Loading\ngit 100%\nDone." {
		t.Errorf("%q", got)
	}
	for range 1000 {
		s.Write([]byte(strings.Repeat("x", 999) + "\n"))
	}
	s.Write([]byte("the end"))
	if got := s.String(); len(got) > 2*enough || !strings.HasSuffix(got, "\nthe end") {
		t.Errorf("%d bytes are kept, up to %q", len(got), got[max(0, len(got)-20):])
	}
}
