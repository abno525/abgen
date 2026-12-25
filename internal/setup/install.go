package setup

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

// needs are the programs that come from the system's own packages.
var needs = []struct {
	name, program string
	packages      map[string]string // by package manager, where it isn't called like the program
}{
	{"Git", "git", nil},
	{"Podman", "podman", map[string]string{"apt-get": "podman uidmap"}},
	{"passt, for Podman's network", "pasta", map[string]string{"": "passt"}},
	{"curl, for installers", "curl", nil},
	{"gh, for GitHub", "gh", map[string]string{"pacman": "github-cli"}},
	{"ssh, for other machines", "ssh", map[string]string{"": "openssh-clients", "apt-get": "openssh-client", "pacman": "openssh"}},
	{"notify-send, for notes on the desktop", "notify-send", map[string]string{"zypper": "libnotify-tools", "dnf": "libnotify", "apt-get": "libnotify-bin", "pacman": "libnotify"}},
}

// managers install packages, by the family of Linux that they belong to.
var managers = []struct{ family, name, install string }{
	{"suse", "zypper", "zypper --non-interactive install"},
	{"fedora", "dnf", "dnf install -y"},
	{"rhel", "dnf", "dnf install -y"},
	{"debian", "apt-get", "apt-get update && apt-get install --yes"},
	{"ubuntu", "apt-get", "apt-get update && apt-get install --yes"},
	{"arch", "pacman", "pacman -S --needed --noconfirm"},
}

// Plan is what Install would do.
type Plan struct {
	Names   []string `json:"names"`   // what is missing
	Command string   `json:"command"` // for a terminal. There is none if this Linux isn't known, or nothing can be installed into it while it runs.
}

func (s *Setup) Plan(what string) Plan {
	if script := installers[what]; script != "" {
		return Plan{[]string{what}, script}
	}
	if what == "ids" {
		as, then := s.ids()
		return Plan{[]string{"a range of ids for " + s.name()}, "sudo " + as + " && " + then}
	}
	names, command := s.missing()
	if command != "" {
		command = "sudo " + strings.ReplaceAll(command, " && ", " && sudo ")
	}
	return Plan{names, command}
}

// ids gives the owner's user a range of ids for containers, which some systems
// don't do by themselves. The first command is for root, the other one isn't.
func (s *Setup) ids() (asRoot, then string) {
	from := 100000
	for _, file := range []string{"subuid", "subgid"} {
		b, _ := os.ReadFile(filepath.Join(cmp.Or(s.etc, "/etc"), file))
		for l := range strings.Lines(string(b)) {
			if p := strings.Split(strings.TrimSpace(l), ":"); len(p) == 3 {
				at, _ := strconv.Atoi(p[1])
				n, _ := strconv.Atoi(p[2])
				from = max(from, at+n)
			}
		}
	}
	return fmt.Sprintf("usermod --add-subuids %d-%d --add-subgids %[1]d-%[2]d '%s'", from, from+65535, strings.ReplaceAll(s.name(), "'", `'\''`)), "podman system migrate"
}

func (s *Setup) name() string {
	if u, err := user.Current(); err == nil {
		return u.Username
	}
	return os.Getenv("USER")
}

func (s *Setup) missing() (names []string, command string) {
	manager, install := s.manager()
	var packages []string
	for _, n := range needs {
		if there(n.program) {
			continue
		}
		names = append(names, n.name)
		p := n.packages[manager]
		if p == "" {
			p = n.packages[""]
		}
		if p == "" {
			p = n.program
		}
		packages = append(packages, p)
	}
	if manager == "" || len(packages) == 0 {
		return names, ""
	}
	return names, install + " " + strings.Join(packages, " ")
}

func (s *Setup) manager() (name, install string) {
	file := s.release
	if file == "" {
		file = "/etc/os-release"
	}
	b, _ := os.ReadFile(file)
	is := map[string]string{}
	for l := range strings.Lines(string(b)) {
		k, v, _ := strings.Cut(strings.TrimSpace(l), "=")
		is[k] = strings.Trim(v, `"'`)
	}
	if is["OSTREE_VERSION"] != "" || slices.Contains([]string{"opensuse-microos", "opensuse-aeon", "opensuse-kalpa", "opensuse-leap-micro"}, is["ID"]) {
		return "", ""
	}
	family := strings.Fields(is["ID"] + " " + is["ID_LIKE"])
	for _, m := range managers {
		if slices.Contains(family, m.family) {
			return m.name, m.install
		}
	}
	return "", ""
}

// Job is an installation: the one that runs, or the last one.
type Job struct {
	What   string `json:"what,omitempty"`
	Output string `json:"output,omitempty"`
	Ended  bool   `json:"ended"`
	Error  string `json:"error,omitempty"`
}

type job struct {
	Job
	said said
}

func (s *Setup) Job() Job {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.job == nil {
		return Job{Ended: true}
	}
	j := s.job.Job
	j.Output = s.job.said.String()
	return j
}

// installers are the ones that Claude Code and omp document.
var installers = map[string]string{
	"claude": "curl -fsSL https://claude.ai/install.sh | bash",
	"omp":    "curl -fsSL https://omp.sh/install | sh",
}

// Install begins to install "claude", "omp" or all "programs" that are missing.
func (s *Setup) Install(what string) error {
	var cmd *exec.Cmd
	var check func() error
	if script := installers[what]; script != "" {
		if program(s.own(what)) {
			return fmt.Errorf("%s is there already", what)
		}
		cmd = exec.Command("bash", "-c", "set -o pipefail; "+script)
		check = func() error {
			if !program(s.own(what)) {
				return fmt.Errorf("the installer ended, but %s isn't in %s", what, s.own(what))
			}
			return nil
		}
	} else if what == "programs" {
		names, command := s.missing()
		if len(names) == 0 {
			return errors.New("nothing is missing any more")
		} else if command == "" {
			return errors.New("abgen doesn't know how to install programs on this Linux")
		}
		// It shows the desktop's own question for the password.
		cmd = exec.Command("pkexec", "sh", "-c", "export DEBIAN_FRONTEND=noninteractive; "+command)
		check = func() error {
			if names, _ := s.missing(); len(names) > 0 {
				return fmt.Errorf("it ended, but these are still missing: %s", strings.Join(names, ", "))
			}
			return nil
		}
	} else if what == "ids" {
		as, then := s.ids()
		cmd = exec.Command("sh", "-c", "pkexec "+as+" && "+then)
		check = func() error {
			ctx, cancel := context.WithTimeout(context.Background(), looking)
			defer cancel()
			if p := s.podman(ctx); p.State != "ready" {
				return errors.New(p.Note)
			}
			return nil
		}
	} else {
		return fmt.Errorf("there is nothing called %q to install", what)
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	if s.job != nil && !s.job.Ended {
		return errors.New("something is being installed already. Wait until that is done")
	}
	j := &job{Job: Job{What: what}}
	s.job = j
	cmd.Env, cmd.Dir, cmd.WaitDelay = s.env(), s.Home, time.Second
	cmd.Stdout, cmd.Stderr = &j.said, &j.said
	go func() { // not tied to the page: closing it doesn't stop an installation
		err := cmd.Run()
		var exit *exec.ExitError
		asks := what == "programs" || what == "ids"
		switch {
		case err == nil:
			err = check()
		case asks && errors.Is(err, exec.ErrNotFound), asks && errors.As(err, &exit) && exit.ExitCode() == 127:
			err = errors.New("this desktop can't ask for your password here. Run the command in a terminal instead")
		case asks && errors.As(err, &exit) && exit.ExitCode() == 126:
			err = errors.New("the question for your password was closed")
		default:
			err = fmt.Errorf("it didn't work (%w)", err)
		}
		s.mu.Lock()
		defer s.mu.Unlock()
		if j.Ended = true; err != nil {
			j.Error = err.Error()
		}
	}()
	return nil
}

// said collects what a program says, for the page.
type said struct {
	mu   sync.Mutex
	text []byte
}

const enough = 64 << 10

func (s *said) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.text = append(s.text, p...); len(s.text) > 2*enough {
		s.text = slices.Clone(s.text[len(s.text)-enough:])
	}
	return len(p), nil
}

var escapes = regexp.MustCompile("\x1b(\\[[0-9;?]*[a-zA-Z]|\\][^\x07\x1b]*(\x07|\x1b\\\\)|.)")

// String is the text as a terminal would leave it: of a line that was written
// several times, such as a progress bar, only the last one is there.
func (s *said) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	lines := strings.Split(escapes.ReplaceAllString(string(s.text), ""), "\n")
	for i, l := range lines {
		l = strings.TrimRight(l, "\r")
		lines[i] = l[strings.LastIndexByte(l, '\r')+1:]
	}
	return strings.TrimSpace(strings.Join(lines, "\n"))
}

// Login is one at GitHub: the owner types the code on the page at the address.
type Login struct {
	Code    string `json:"code"`
	Address string `json:"address"`
	Ended   bool   `json:"ended"`
	Error   string `json:"error,omitempty"`
}

type login struct {
	Login
	said  said
	stop  context.CancelFunc
	asked chan struct{} // closed when there is a code, or none will come
}

var code = regexp.MustCompile(`\b[0-9A-Z]{4}-[0-9A-Z]{4}\b`)

// Connect begins gh's own login, or returns the one that is under way.
func (s *Setup) Connect() (Login, error) {
	s.mu.Lock()
	l := s.login
	if l == nil || l.Ended {
		ctx, stop := context.WithTimeout(context.Background(), 16*time.Minute) // a code is good for 15
		l = &login{Login: Login{Address: "https://github.com/login/device"}, stop: stop, asked: make(chan struct{})}
		cmd := exec.CommandContext(ctx, "gh", "auth", "login", "--hostname", "github.com", "--git-protocol", "https", "--web")
		cmd.Env, cmd.WaitDelay = s.env(), time.Second
		cmd.Stdout, cmd.Stderr = &l.said, &l.said
		s.login = l
		go s.follow(ctx, l, cmd)
	}
	s.mu.Unlock()
	select {
	case <-l.asked:
	case <-time.After(20 * time.Second):
		l.stop()
		return Login{}, errors.New("GitHub gave no code in time")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if l.Code == "" {
		return Login{}, errors.New(l.Error)
	}
	return l.Login, nil
}

func (s *Setup) follow(ctx context.Context, l *login, cmd *exec.Cmd) {
	defer l.stop()
	ended := make(chan error, 1)
	go func() { ended <- cmd.Run() }()
	tick := time.NewTicker(50 * time.Millisecond)
	defer tick.Stop()
	for {
		var err error
		done := false
		select {
		case err = <-ended:
			done = true
		case <-tick.C:
		}
		s.mu.Lock()
		first := l.Code == ""
		if first {
			l.Code = code.FindString(l.said.String())
		}
		if done {
			l.Ended = true
			lines := strings.Split(l.said.String(), "\n")
			if ctx.Err() != nil {
				l.Error = "it was cancelled, or took too long"
			} else if l.Error = lines[len(lines)-1]; err == nil {
				l.Error = ""
			} else if l.Error == "" {
				l.Error = "gh can't log in: " + err.Error()
			}
		}
		if first && (l.Code != "" || done) {
			close(l.asked)
		}
		s.mu.Unlock()
		if done {
			return
		}
	}
}

func (s *Setup) Login() Login {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.login == nil {
		return Login{Ended: true}
	}
	return s.login.Login
}

// Cancel ends a login that waits for the owner.
func (s *Setup) Cancel() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.login != nil {
		s.login.stop()
		s.login = nil // the next one gets a code of its own, however soon it comes
	}
}
