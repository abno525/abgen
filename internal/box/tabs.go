package box

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/abno525/abgen/internal/catalog"
)

// Tab is a program that runs in an open project, beside others.
type Tab struct {
	ID    string `json:"id"`
	Agent string `json:"agent,omitempty"` // one of agents, or not known

	Machine string `json:"machine,omitempty"` // if it runs on another one
	Kind    string `json:"kind,omitempty"`    // there: "claude" or "shell"
}

// kinds are the tabs that every project has. There can be more of each: the
// second Claude is "claude-2". "deepseek" is a Claude Code too, but DeepSeek's
// models answer it. The preview's server is a tab as well, but only one.
var kinds = []string{"claude", "deepseek", "shell"}

const most = 9 // tabs of one kind

// Each tab has a folder of its own in here, in the project's home folder. An
// added tab is there as long as its folder is.
const tabsDir = ".abgen/tabs"

// Claude Code asks for its login by itself. A token that the owner made with
// "claude setup-token" spares them that.
var keyFiles = map[string]string{"claude": "claude-token", "deepseek": "deepseek-key"}

// NoKey says that a tab's agent needs a key first.
type NoKey struct{ Tab, File string }

func (e NoKey) Error() string { return "there is no key in " + e.File }

func numbered(kind string, n int) string { return fmt.Sprintf("%s-%d", kind, n) }

// added: the tab is one that the owner added, and can close.
func added(tab string) bool {
	kind, _, _ := strings.Cut(tab, "-")
	for n := 2; n <= most; n++ {
		if slices.Contains(kinds, kind) && tab == numbered(kind, n) {
			return true
		}
	}
	return false
}

// home opens a project's home folder. Its files are the container's, where an
// agent can put links and pipes: nothing reached through it leads out.
func (b *Boxes) home(name string) (*os.Root, error) {
	if !catalog.ValidName(name) {
		return nil, fmt.Errorf("%q can't be a project name", name)
	}
	root, err := os.OpenRoot(filepath.Join(b.Data, "homes", name))
	if errors.Is(err, fs.ErrNotExist) {
		err = fmt.Errorf("%s isn't open, and never was", name)
	}
	return root, err
}

// tabs returns a project's tabs, those of one kind beside each other.
func (b *Boxes) tabs(name string) []Tab {
	var found []string
	root, err := b.home(name)
	if err == nil {
		defer root.Close()
		if d, err := root.OpenFile(tabsDir, os.O_RDONLY|syscall.O_DIRECTORY|syscall.O_NONBLOCK, 0); err == nil {
			all, _ := d.ReadDir(1000)
			d.Close()
			for _, e := range all {
				if e.IsDir() && added(e.Name()) {
					found = append(found, e.Name())
				}
			}
		}
	}
	slices.Sort(found) // by number: they have one digit
	var out []Tab
	for _, kind := range kinds {
		for _, id := range append([]string{kind}, found...) {
			if id == kind || strings.HasPrefix(id, kind+"-") {
				out = append(out, Tab{ID: id, Agent: agent(root, id)})
			}
		}
	}
	return out
}

// Agents returns every project's tabs as their agents left them, without asking
// podman: a closed project's don't change.
func (b *Boxes) Agents() []State {
	homes, _ := os.ReadDir(filepath.Join(b.Data, "homes"))
	var out []State
	for _, h := range homes {
		if n := h.Name(); h.IsDir() && n[0] != '.' {
			out = append(out, State{Name: n, Tabs: b.tabs(n)})
		}
	}
	return out
}

// agents is what an agent can be doing, by how much the owner should know it:
// "asking" has a question or needs a permission, "waiting" is done, so that it is
// the owner's turn.
var agents = []string{"asking", "waiting", "working"}

// IsAgent: the word is one of what an agent can be doing.
func IsAgent(word string) bool { return slices.Contains(agents, word) }

// agent reads the word that Claude Code's hooks left.
func agent(root *os.Root, tab string) string {
	if root == nil {
		return ""
	}
	f, err := root.OpenFile(path.Join(tabsDir, tab, "state"), os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return ""
	}
	defer f.Close()
	if fi, err := f.Stat(); err != nil || !fi.Mode().IsRegular() {
		return ""
	}
	s, _ := io.ReadAll(io.LimitReader(f, 16))
	if w := strings.TrimSpace(string(s)); IsAgent(w) {
		return w
	}
	return ""
}

// Summary is what the owner should know first about all the agents.
func Summary(tabs []Tab) string {
	for _, s := range agents {
		if slices.ContainsFunc(tabs, func(t Tab) bool { return t.Agent == s }) {
			return s
		}
	}
	return ""
}

// New adds a tab to an open project and returns its name. Its program starts
// when somebody looks at it.
func (b *Boxes) New(ctx context.Context, name, kind string) (string, error) {
	if !slices.Contains(kinds, kind) {
		return "", fmt.Errorf("there can't be more tabs of the kind %q", kind)
	}
	root, err := b.home(name)
	if err != nil {
		return "", err
	}
	defer root.Close()
	if !b.running(ctx, name) {
		return "", fmt.Errorf("%s isn't open", name)
	}
	if err := root.MkdirAll(tabsDir, 0o755); err != nil {
		return "", err
	}
	for n := 2; n <= most; n++ {
		err := root.Mkdir(path.Join(tabsDir, numbered(kind, n)), 0o755)
		if err == nil {
			return numbered(kind, n), nil
		} else if !errors.Is(err, fs.ErrExist) {
			return "", err
		}
	}
	return "", fmt.Errorf("there are %d of these already: close one first", most)
}

// Close ends an added tab and its program. Conversations stay in the project's
// home folder.
func (b *Boxes) Close(ctx context.Context, name, tab string) error {
	if !added(tab) {
		return fmt.Errorf("the tab %q can't be closed", tab)
	}
	root, err := b.home(name)
	if err != nil {
		return err
	}
	defer root.Close()
	// The folder first, so that a window which still shows the tab can't start
	// it again.
	if err := root.RemoveAll(path.Join(tabsDir, tab)); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	if b.running(ctx, name) {
		podman(ctx, nil, "exec", container(name), "tmux", "-L", tab, "kill-server") // fails if it never started
	}
	return nil
}

// Attach starts the tab's program, unless it runs already, and returns the
// command that shows it. Run that on a terminal. Whoever looked at the same tab
// before is sent away.
func (b *Boxes) Attach(ctx context.Context, name, tab string) (*exec.Cmd, error) {
	if !slices.Contains(kinds, tab) && tab != "preview" {
		root, err := b.home(name)
		if !added(tab) || err != nil {
			return nil, fmt.Errorf("there is no tab %q", tab)
		}
		_, err = root.Stat(path.Join(tabsDir, tab))
		root.Close()
		if err != nil {
			return nil, errors.New("this tab was closed")
		}
	}
	var key []byte
	kind, _, _ := strings.Cut(tab, "-")
	if f := keyFiles[kind]; f != "" {
		file := filepath.Join(b.Keys, f)
		raw, err := os.ReadFile(file)
		if key = bytes.TrimSpace(raw); (err != nil || len(key) == 0) && kind != "claude" {
			return nil, NoKey{kind, file}
		}
	}
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	if !b.running(ctx, name) {
		return nil, fmt.Errorf("%s isn't open", name)
	}
	if _, err := podman(ctx, append(key, '\n'), "exec", "--interactive", container(name), "session", tab); err != nil {
		return nil, err
	}
	return exec.Command("podman", "exec", "--interactive", "--tty", "--env=TERM=xterm-256color", container(name),
		"tmux", "-L", tab, "attach", "-d", "-t", "=x"), nil
}

var pictures = map[string]string{"image/png": ".png", "image/jpeg": ".jpg", "image/gif": ".gif", "image/webp": ".webp"}

// PictureName checks that it is a picture, and gives it a name.
func PictureName(picture []byte) (string, error) {
	ext := pictures[http.DetectContentType(picture)]
	if ext == "" {
		return "", errors.New("that isn't a PNG, JPEG, GIF or WebP picture")
	}
	return time.Now().Format("20060102-150405.000000") + ext, nil
}

// Paste keeps a picture for the project's agents, who can't see the PC's
// clipboard, and returns where it is inside.
func (b *Boxes) Paste(name string, picture []byte) (string, error) {
	file, err := PictureName(picture)
	if err != nil {
		return "", err
	}
	root, err := b.home(name)
	if err != nil {
		return "", err
	}
	defer root.Close()
	if err := root.MkdirAll(".abgen/pasted", 0o755); err != nil {
		return "", err
	}
	at := path.Join(".abgen/pasted", file)
	f, err := root.OpenFile(at, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		return "", err
	}
	_, err = f.Write(picture)
	return filepath.Join(b.Home, at), errors.Join(err, f.Close())
}
