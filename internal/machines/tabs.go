package machines

import (
	"context"
	"crypto/rand"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/abno525/abgen/image"
	"github.com/abno525/abgen/internal/box"
	"github.com/abno525/abgen/internal/catalog"
)

//go:embed attach.sh
var attach string

//go:embed run.sh
var run string

const (
	most   = 9  // tabs on other machines, in one project
	over   = 42 // attach.sh: the tab's program has ended
	broken = 43 // attach.sh: tmux doesn't work
)

// programs are for the tabs there, by their kind. DeepSeek isn't among them: its
// key stays on this PC.
var programs = map[string]string{"claude": "Claude", "shell": "This shell"}

// tab is one on another machine.
type tab struct {
	ID      string `json:"id"`
	Machine string `json:"machine"`
	Kind    string `json:"kind"`
	Name    string `json:"name"` // there. No two tabs ever have the same.
}

// Is: the tab is on another machine.
func Is(id string) bool { return strings.HasPrefix(id, "ssh-") }

func (m *Machines) tab(project, id string) (tab, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	all, err := m.load()
	if err != nil {
		return tab{}, err
	}
	if p := all.Projects[project]; p != nil {
		for _, t := range p.Tabs {
			if t.ID == id {
				return t, nil
			}
		}
	}
	return tab{}, errors.New("this tab was closed")
}

// Tabs returns a project's tabs on other machines.
func (m *Machines) Tabs(project string) []box.Tab {
	m.mu.Lock()
	all, _ := m.load()
	m.mu.Unlock()
	return m.tabs(all.Projects[project])
}

func (m *Machines) tabs(p *project) []box.Tab {
	var out []box.Tab
	if p != nil {
		for _, t := range p.Tabs {
			b := box.Tab{ID: t.ID, Machine: t.Machine, Kind: t.Kind}
			if t.Kind != "shell" {
				b.Agent = m.agent(t)
			}
			out = append(out, b)
		}
	}
	return out
}

// Agents returns the projects with tabs on machines that somebody looked at
// since the panel was started. The others have no connection that could be used.
func (m *Machines) Agents() []box.State {
	m.mu.Lock()
	all, _ := m.load()
	m.mu.Unlock()
	var out []box.State
	for name, p := range all.Projects {
		m.seen.Lock()
		known := p != nil && slices.ContainsFunc(p.Tabs, func(t tab) bool { return m.states[t.Machine] != nil })
		m.seen.Unlock()
		if known {
			out = append(out, box.State{Name: name, Tabs: m.tabs(p)})
		}
	}
	return out
}

var odd = regexp.MustCompile(`[^a-z0-9]+`)

// New adds a tab. The connection is made when somebody looks at it.
func (m *Machines) New(name, machine, kind string) (string, error) {
	if !catalog.ValidName(name) {
		return "", fmt.Errorf("%q can't be a project name", name)
	}
	if programs[kind] == "" {
		return "", fmt.Errorf("there are no tabs of the kind %q", kind)
	}
	if _, err := destination(machine); err != nil {
		return "", err
	}
	known, id := slices.Contains(m.configured(), machine), ""
	return id, m.change(func(all *memory) error {
		p := all.project(name)
		for n := 1; id == "" && n <= most; n++ {
			if s := fmt.Sprintf("ssh-%d", n); !slices.ContainsFunc(p.Tabs, func(t tab) bool { return t.ID == s }) {
				id = s
			}
		}
		if id == "" {
			return fmt.Errorf("there are %d tabs on other machines already: close one first", most)
		}
		if !known && !slices.Contains(all.Machines, machine) {
			all.Machines = append(all.Machines, machine)
		}
		b := make([]byte, 4)
		rand.Read(b)
		short := strings.Trim(odd.ReplaceAllString(strings.ToLower(name), "-"), "-")
		if short == "" {
			short = "project" // it must not begin with a dash
		}
		p.Tabs = append(p.Tabs, tab{id, machine, kind, fmt.Sprintf("%.30s-%s-%s", short, kind, hex.EncodeToString(b))})
		return nil
	})
}

func (m *Machines) drop(project, id string) error {
	return m.change(func(all *memory) error {
		p := all.project(project)
		p.Tabs = slices.DeleteFunc(p.Tabs, func(t tab) bool { return t.ID == id })
		return nil
	})
}

// Attach returns the command that shows a tab. Run it on a terminal: ssh may ask
// something there.
func (m *Machines) Attach(project, id string) (*exec.Cmd, error) {
	t, err := m.tab(project, id)
	if err != nil {
		return nil, err
	}
	conf, err := fs.ReadFile(image.Main.Files, "tmux.conf")
	if err != nil {
		return nil, err
	}
	hooks, err := json.Marshal(map[string]any{"hooks": box.Hooks(false)})
	if err != nil {
		return nil, err
	}
	folder, err := filepath.Rel(m.Home, filepath.Join(m.Root, project))
	if err != nil || !filepath.IsLocal(folder) {
		folder = ""
	}
	more := m.path
	if more == "" {
		more = "$HOME/.local/bin:/usr/local/bin:/opt/homebrew/bin"
	}
	script := fmt.Sprintf("kind=%s name=%s folder=%s more=\"%s\"\nrun=%s\nconf=%s\nhooks=%s\n%s",
		t.Kind, t.Name, quote(folder), more, quote(run), quote(string(conf)), quote(string(hooks)), attach)
	m.seen.Lock()
	delete(m.states, t.Machine) // look again where its connection is
	m.seen.Unlock()
	options := []string{"-t", "ConnectTimeout=15"}
	if t.Kind != "shell" {
		options = append(options, "ForwardAgent=no") // the owner's keys aren't for agents
	}
	return m.ssh(context.Background(), t.Machine, options, script)
}

// Ended says why the command of Attach ended, by its code. It isn't started
// again without the owner: with a wrong password, a machine may lock them out.
func (m *Machines) Ended(project, id string, code int) string {
	t, err := m.tab(project, id)
	if err != nil {
		return err.Error()
	}
	switch code {
	case -1: // the page is gone
		return ""
	case 0:
		return "This tab was opened in another window."
	case 255:
		return "There is no connection to " + t.Machine + "."
	case broken:
		return "tmux doesn't work on " + t.Machine + "."
	case over:
		if t.Kind == "shell" {
			if err := m.drop(project, id); err != nil {
				return err.Error()
			}
		}
		return programs[t.Kind] + " has ended."
	}
	return fmt.Sprintf("%s ended this with code %d.", t.Machine, code)
}

// Close ends a tab and its program. The note says what the owner should know.
func (m *Machines) Close(ctx context.Context, project, id string) (note string, err error) {
	t, err := m.tab(project, id)
	if err != nil {
		return "", err
	}
	if err := m.drop(project, id); err != nil {
		return "", err
	}
	_, _, err = m.call(ctx, t.Machine, fmt.Sprintf(`PATH="$PATH:/usr/local/bin:/opt/homebrew/bin:$HOME/.local/bin"
tmux -L abgen kill-session -t '=%s' 2>/dev/null
rm -rf "$HOME/.cache/abgen/tabs/%[1]s"`, t.Name), nil)
	if err != nil {
		return fmt.Sprintf("The tab is closed, but %s can't be reached (%v). What ran in it may still run there.", t.Machine, err), nil
	}
	return "", nil
}

// Paste puts a picture on the tab's machine and returns where.
func (m *Machines) Paste(ctx context.Context, project, id string, picture []byte) (string, error) {
	t, err := m.tab(project, id)
	if err != nil {
		return "", err
	}
	name, err := box.PictureName(picture)
	if err != nil {
		return "", err
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute) // the line may be slow
	defer cancel()
	out, _, err := m.call(ctx, t.Machine, fmt.Sprintf(`umask 077; f="$HOME/.cache/abgen/pasted/%s"
mkdir -p "$HOME/.cache/abgen/pasted" && cat >"$f" && [ "$(wc -c <"$f")" -eq %d ] && echo "$f" || { rm -f "$f"; exit 1; }`, name, len(picture)), picture)
	return strings.TrimSpace(out), err
}

/* What the agents there are doing */

type state struct {
	path  string // of the shared connection
	asked time.Time
	busy  bool
	tabs  map[string]string
}

// agent says what a tab's agent was doing when last seen, and looks again in the
// background: a slow machine must not hold up the panel.
func (m *Machines) agent(t tab) string {
	m.seen.Lock()
	defer m.seen.Unlock()
	if m.states == nil {
		m.states = map[string]*state{}
	}
	s := m.states[t.Machine]
	if s == nil {
		s = &state{}
		m.states[t.Machine] = s
	}
	if !s.busy && time.Since(s.asked) > 2*time.Second {
		s.busy = true
		path := s.path
		go func() {
			if path == "" {
				path = m.connection(t.Machine)
			}
			now := m.look(t.Machine, path)
			m.seen.Lock()
			s.path, s.asked, s.busy, s.tabs = path, time.Now(), false, now
			m.seen.Unlock()
		}()
	}
	return s.tabs[t.Name]
}

// connection returns where ssh would share the connection to a machine.
func (m *Machines) connection(machine string) string {
	is, err := m.settings(context.Background(), machine)
	if err != nil {
		return ""
	}
	return is["controlpath"]
}

// look asks a machine for its agents' states over the connection that the owner
// has already. Without one, or if the machine refuses, ssh would log in anew,
// every few seconds, until the machine locks the owner out. So it gets a program
// that leads nowhere for that.
func (m *Machines) look(machine, path string) map[string]string {
	if _, err := os.Stat(path); err != nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	out, _, err := m.call(ctx, machine, `cd "$HOME/.cache/abgen/tabs" && for f in ./*/state; do [ -f "$f" ] && echo "${f%/state} $(head -c 16 "$f")"; done; true`, nil,
		"ControlPath="+path, "ControlMaster=no", "ProxyCommand=false")
	if err != nil {
		return nil
	}
	tabs := map[string]string{}
	for l := range strings.Lines(out) {
		if f := strings.Fields(l); len(f) == 2 && box.IsAgent(f[1]) {
			tabs[strings.TrimPrefix(f[0], "./")] = f[1]
		}
	}
	return tabs
}
