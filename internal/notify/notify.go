// Package notify tells the owner on the desktop when an agent has a question or
// is done, whether the panel's page is open or not.
package notify

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"strings"
	"sync"
	"time"

	"github.com/abno525/abgen/internal/box"
)

const (
	every  = 2 * time.Second
	recent = 5 * time.Second // the page says every 3 seconds what the owner looks at
)

// Note is one notification.
type Note struct {
	Title, Text, Icon string
	Stays             bool // on the screen, until it is clicked or not true any more
}

// Watcher looks at what the agents do.
type Watcher struct {
	Agents func() []box.State
	Show   func(ctx context.Context, n Note) (token string, clicked bool) // returns when the note is gone
	Open   func(project, token string)                                    // shows the project's page
	File   string                                                         // is there if the owner wants no notes

	notes sync.WaitGroup // on the screen

	mu    sync.Mutex
	tabs  map[string]*tab // by project and tab
	seen  string          // the project that the owner looks at
	since time.Time
}

type tab struct {
	last   string             // what the agent did the last time
	told   string             // what the owner knows
	remove context.CancelFunc // the note about that
	gone   bool               // the last time
}

// Run looks again and again until ctx is done, and takes all notes away then:
// nobody would be there for a click.
func (w *Watcher) Run(ctx context.Context) {
	defer w.notes.Wait()
	for ctx.Err() == nil {
		w.step(ctx)
		select {
		case <-ctx.Done():
		case <-time.After(every):
		}
	}
}

// Looks: the owner looks at this project now.
func (w *Watcher) Looks(project string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.seen, w.since = project, time.Now()
}

// On: the owner wants notes.
func (w *Watcher) On() bool {
	_, err := os.Lstat(w.File)
	return errors.Is(err, fs.ErrNotExist)
}

// Turn switches the notes on or off, and shows what one looks like.
func (w *Watcher) Turn(on bool) error {
	if !on {
		return os.WriteFile(w.File, nil, 0o600)
	}
	if err := os.Remove(w.File); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	go w.Show(context.Background(), Note{Title: "Notifications are on", Text: "abgen tells you here when an agent has a question or is done.", Icon: "dialog-information"})
	return nil
}

func (w *Watcher) step(ctx context.Context) {
	all := w.Agents()
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.tabs == nil {
		w.tabs = map[string]*tab{}
	}
	there := map[string]bool{}
	for _, s := range all {
		for _, t := range s.Tabs {
			key := s.Name + "/" + t.ID
			there[key] = true
			k := w.tabs[key]
			if k == nil { // what is so already is no news
				w.tabs[key] = &tab{last: t.Agent, told: t.Agent}
				continue
			}
			k.gone = false
			// Only what is still so the second time: an agent can go on by itself.
			still := k.last == t.Agent
			k.last = t.Agent
			if !still || t.Agent == k.told {
				continue
			}
			if k.remove != nil {
				k.remove()
				k.remove = nil
			}
			if t.Agent == "" { // it has ended, or its machine can't be reached now
				continue
			}
			k.told = t.Agent
			if t.Agent == "working" || !w.On() || s.Name == w.seen && time.Since(w.since) < recent {
				continue
			}
			n := Note{Title: s.Name + ": " + label(t) + " is done", Text: "It's your turn.", Icon: "dialog-ok-apply"}
			if t.Agent == "asking" {
				n = Note{Title: s.Name + ": " + label(t) + " has a question", Text: "It waits for your answer.", Icon: "dialog-question", Stays: true}
			}
			about, remove := context.WithCancel(ctx)
			k.remove = remove
			w.notes.Go(func() {
				defer remove()
				if token, clicked := w.Show(about, n); clicked {
					w.Open(s.Name, token)
				}
			})
		}
	}
	for key, k := range w.tabs {
		if there[key] {
			continue
		} else if !k.gone { // or it couldn't be seen for a moment
			k.gone = true
			continue
		}
		if k.remove != nil {
			k.remove()
		}
		delete(w.tabs, key)
	}
}

// label is the agent's name, as its tab has it.
func label(t box.Tab) string {
	kind, n, _ := strings.Cut(t.ID, "-")
	if t.Machine != "" {
		kind, n = t.Kind, ""
	}
	out := map[string]string{"claude": "Claude", "deepseek": "DeepSeek"}[kind]
	if n != "" {
		out += " " + n
	}
	if t.Machine != "" {
		out += " on " + t.Machine
	}
	return out
}

// Desktop shows a note with the desktop's own notifications. A click gives a
// token, with which a program may come to the front.
func Desktop(ctx context.Context, n Note) (token string, clicked bool) {
	r, w, err := os.Pipe()
	if err != nil {
		return "", false
	}
	defer r.Close()
	args := []string{"--app-name=abgen", "--icon=" + n.Icon, "--action=default=Open", "--activation-token-fd=3"}
	if n.Stays {
		args = append(args, "--expire-time=0")
	}
	cmd := exec.CommandContext(ctx, "notify-send", append(args, "--", n.Title, n.Text)...)
	cmd.ExtraFiles = []*os.File{w}
	cmd.Cancel = func() error { return cmd.Process.Signal(os.Interrupt) } // it takes the note away then
	cmd.WaitDelay = 2 * time.Second
	out, err := cmd.Output()
	w.Close()
	if err != nil || strings.TrimSpace(string(out)) != "default" {
		return "", false
	}
	b := make([]byte, 1000)
	r.SetReadDeadline(time.Now().Add(time.Second))
	k, _ := r.Read(b)
	return strings.TrimSpace(string(b[:k])), true
}

// Browser opens a page in the owner's browser. It doesn't wait: some browsers
// run on from here until they are closed.
func Browser(url, token string) {
	cmd := exec.Command("xdg-open", url)
	cmd.Env = append(os.Environ(), "XDG_ACTIVATION_TOKEN="+token)
	if cmd.Start() == nil {
		go cmd.Wait()
	}
}
