// Package machines reaches other machines with the PC's own ssh: as tabs of a
// project, and for a project's agent if the owner allows it.
package machines

import (
	"bytes"
	"context"
	_ "embed"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/abno525/abgen/internal/box"
)

// Machines knows where things are on the PC.
type Machines struct {
	File    string // what abgen remembers. No container sees it: an agent that could change it could make the PC connect somewhere.
	Config  string // ssh's settings, if not the owner's own
	Run     string // for the shared connections, only for the owner
	Home    string // the owner's home folder
	Root    string // the folder with the projects
	Inside  Inside
	Program string // in place of ssh, for tests

	path   string // where programs may be on a machine besides its PATH
	etc    string // where a machine keeps its own keys
	lookup func(context.Context, string) ([]string, error)

	mu     sync.Mutex // for the file
	access sync.Mutex // one change at a time to who may use what

	seen   sync.Mutex
	states map[string]*state
}

// Inside is the project's side of an access.
type Inside interface {
	IsOpen(ctx context.Context, project string) bool
	Give(project, machine string, k box.Key) error
	Take(ctx context.Context, project, machine string) error
	Try(ctx context.Context, project, alias string) error
}

// Machine is one that the owner can choose.
type Machine struct {
	Name string `json:"name"`
	Own  bool   `json:"own"` // added by hand
}

type memory struct {
	Machines []string            `json:"machines,omitempty"`
	Projects map[string]*project `json:"projects,omitempty"`
}

type project struct {
	Tabs   []tab   `json:"tabs,omitempty"`
	Access []grant `json:"access,omitempty"`
}

// load reads what abgen remembers.
func (m *Machines) load() (memory, error) {
	all := memory{Projects: map[string]*project{}}
	b, err := os.ReadFile(m.File)
	if errors.Is(err, fs.ErrNotExist) {
		return all, nil
	}
	if err == nil {
		err = json.Unmarshal(b, &all)
	}
	if err != nil {
		return all, fmt.Errorf("%s can't be read: %w", m.File, err)
	}
	if all.Projects == nil {
		all.Projects = map[string]*project{}
	}
	return all, nil
}

// change edits it. If f fails, nothing changes.
func (m *Machines) change(f func(*memory) error) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	all, err := m.load()
	if err != nil {
		return err
	}
	if err := f(&all); err != nil {
		return err
	}
	for name, p := range all.Projects {
		if len(p.Tabs)+len(p.Access) == 0 {
			delete(all.Projects, name)
		}
	}
	b, err := json.MarshalIndent(all, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(m.File), 0o700); err != nil {
		return err
	}
	if err := os.WriteFile(m.File+".new", append(b, '\n'), 0o600); err != nil {
		return err
	}
	return os.Rename(m.File+".new", m.File)
}

func (all *memory) project(name string) *project {
	if all.Projects[name] == nil {
		all.Projects[name] = &project{}
	}
	return all.Projects[name]
}

// configured returns the machines in ssh's settings.
func (m *Machines) configured() []string {
	if m.Config != "" {
		return hosts(m.Config, filepath.Dir(m.Config))
	}
	dir := filepath.Join(m.Home, ".ssh")
	return hosts(filepath.Join(dir, "config"), dir)
}

// List returns the machines to choose from. It reads ssh's settings, so it is
// only asked when the owner wants to choose one.
func (m *Machines) List() ([]Machine, error) {
	all, err := m.load()
	out := []Machine{}
	for _, h := range m.configured() {
		out = append(out, Machine{h, false})
	}
	for _, h := range all.Machines {
		if !slices.ContainsFunc(out, func(x Machine) bool { return x.Name == h }) {
			out = append(out, Machine{h, true})
		}
	}
	return out, err
}

// Forget drops a machine that was added by hand.
func (m *Machines) Forget(name string) error {
	return m.change(func(all *memory) error {
		for project, p := range all.Projects {
			if slices.ContainsFunc(p.Tabs, func(t tab) bool { return t.Machine == name }) {
				return fmt.Errorf("%s has a tab on it", project)
			}
			if slices.ContainsFunc(p.Access, func(g grant) bool { return g.Machine == name }) {
				return fmt.Errorf("%s may use it. Take that back first", project)
			}
		}
		all.Machines = slices.DeleteFunc(all.Machines, func(s string) bool { return s == name })
		return nil
	})
}

// Begin is for a new project: what an older one with this name had isn't for it.
func (m *Machines) Begin(name string) error {
	return m.change(func(all *memory) error {
		p := all.project(name)
		p.Tabs = nil
		for i := range p.Access {
			p.Access[i].Left = true
		}
		return nil
	})
}

/* Running something there */

// quote makes one word of s for sh.
func quote(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

// command wraps a script so that every login shell passes it on unchanged: in
// fish, for example, quotes have other rules than in bash.
func command(script string) string {
	return `exec sh -c 'eval "$(echo ` + base64.StdEncoding.EncodeToString([]byte(script)) + ` | base64 -d)"'`
}

// ssh returns the command that runs a script on a machine. It shares one
// connection per machine, so that the owner is asked for a password once. The
// options go first, because ssh takes the first value it is given.
func (m *Machines) ssh(ctx context.Context, machine string, options []string, script string) (*exec.Cmd, error) {
	to, err := destination(machine)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(m.Run, 0o700); err != nil {
		return nil, err
	}
	var args []string
	if m.Config != "" {
		args = append(args, "-F", m.Config)
	}
	for _, o := range append(slices.Clone(options), "ControlMaster=auto", "ControlPersist=600", "ServerAliveInterval=10", "ServerAliveCountMax=3",
		"RemoteCommand=none", "EscapeChar=none", "ControlPath="+filepath.Join(m.Run, "%C")) {
		if strings.HasPrefix(o, "-") {
			args = append(args, strings.Fields(o)...)
		} else {
			args = append(args, "-o", o)
		}
	}
	args = append(args, "--", to) // without --, a command that starts with a dash would be an option
	if script != "" {
		args = append(args, command(script))
	}
	program := m.Program
	if program == "" {
		program = "ssh"
	}
	cmd := exec.CommandContext(ctx, program, args...)
	cmd.Env = append(os.Environ(), "TERM=xterm-256color")
	cmd.WaitDelay = time.Second
	return cmd, nil
}

const begin = "abgen-begin" // before it, a machine's own settings may have said something

// call runs a script there and returns what it said. Nobody can answer a
// question, so it needs a connection that is there already or a key. began says
// that the script was started. It may take 20 seconds, unless ctx says otherwise.
func (m *Machines) call(ctx context.Context, machine, script string, stdin []byte, options ...string) (out string, began bool, err error) {
	if _, set := ctx.Deadline(); !set {
		var cancel func()
		ctx, cancel = context.WithTimeout(ctx, 20*time.Second)
		defer cancel()
	}
	cmd, err := m.ssh(ctx, machine, append([]string{"-T", "BatchMode=yes", "ConnectTimeout=8"}, options...), "echo "+begin+"\n"+script)
	if err != nil {
		return "", false, err
	}
	var stdout, stderr some
	cmd.Stdin, cmd.Stdout, cmd.Stderr = bytes.NewReader(stdin), &stdout, &stderr
	err = cmd.Run()
	_, out, began = strings.Cut(stdout.kept.String(), begin+"\n")
	if err != nil {
		if last := lastLine(stderr.kept.String()); last != "" {
			err = said{last, err}
		}
	}
	return out, began, err
}

// said is an error in ssh's or the machine's own words.
type said struct {
	words string
	error
}

func (e said) Error() string { return e.words }
func (e said) Unwrap() error { return e.error }

// some keeps the first MB of what a program says. The buffer has a name, because
// as an embedded one it would be filled directly, without Write.
type some struct{ kept bytes.Buffer }

func (s *some) Write(p []byte) (int, error) {
	s.kept.Write(p[:min(len(p), max(0, 1<<20-s.kept.Len()))])
	return len(p), nil
}

func lastLine(s string) string {
	s = strings.TrimSpace(s)
	return strings.TrimRight(s[strings.LastIndexByte(s, '\n')+1:], ". \r")
}

// addresses returns the ones that a name has on this PC, IPv4 only: containers
// have nothing else.
func (m *Machines) addresses(ctx context.Context, host string) []string {
	if net.ParseIP(host) != nil {
		return nil
	}
	lookup := m.lookup
	if lookup == nil {
		lookup = net.DefaultResolver.LookupHost
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	found, _ := lookup(ctx, host)
	return slices.DeleteFunc(found, func(a string) bool { ip := net.ParseIP(a); return ip == nil || ip.To4() == nil })
}
