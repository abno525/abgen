package notify

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/abno525/abgen/internal/box"
)

type bench struct {
	*Watcher
	mu    sync.Mutex
	now   map[string]string // by project and tab: what the agent does
	shown []string
	gone  []string
	click bool
	open  []string
}

func setup(t *testing.T) *bench {
	b := &bench{now: map[string]string{}}
	b.Watcher = &Watcher{
		File: filepath.Join(t.TempDir(), "quiet"),
		Agents: func() []box.State {
			b.mu.Lock()
			defer b.mu.Unlock()
			var out []box.State
			for _, k := range []string{"zeta/claude", "zeta/claude-2", "zeta/deepseek", "yeti/ssh-1"} {
				name, id, _ := strings.Cut(k, "/")
				if b.now[k] == "closed" {
					continue
				}
				one := box.Tab{ID: id, Agent: b.now[k]}
				if id == "ssh-1" {
					one.Machine, one.Kind = "workbox", "claude"
				}
				out = append(out, box.State{Name: name, Tabs: []box.Tab{one}})
			}
			return out
		},
		Show: func(ctx context.Context, n Note) (string, bool) {
			if n.Stays != (n.Icon == "dialog-question") {
				t.Errorf("%+v", n)
			}
			b.mu.Lock()
			b.shown = append(b.shown, n.Title)
			click := b.click
			b.mu.Unlock()
			if click {
				return "token", true
			}
			<-ctx.Done()
			time.Sleep(time.Millisecond)
			b.mu.Lock()
			defer b.mu.Unlock()
			b.gone = append(b.gone, n.Title)
			return "", false
		},
		Open: func(project, token string) { b.open = append(b.open, project+" "+token) },
	}
	return b
}

func (b *bench) does(key, word string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.now[key], b.shown = word, nil
}

// sees makes an agent do something for three looks, and checks what is said.
func (b *bench) sees(t *testing.T, what string, want ...string) {
	t.Helper()
	key, word, _ := strings.Cut(what, " ")
	b.does(key, word)
	time.Sleep(3 * every)
	synctest.Wait()
	b.mu.Lock()
	defer b.mu.Unlock()
	if got := strings.Join(b.shown, "; "); got != strings.Join(want, "; ") {
		t.Errorf("%s: said %q, want %q", what, got, want)
	}
}

func TestWatcher(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := setup(t)
		ctx, stop := context.WithCancel(t.Context())
		defer synctest.Wait()
		defer stop()
		b.now["zeta/claude"] = "waiting" // since before the panel was started
		ended := make(chan bool)
		go func() { b.Run(ctx); close(ended) }()
		b.sees(t, "zeta/deepseek ")
		b.sees(t, "zeta/claude working")
		b.sees(t, "zeta/claude waiting", "zeta: Claude is done")
		b.sees(t, "zeta/claude waiting")
		b.sees(t, "zeta/claude working")
		if strings.Join(b.gone, "") != "zeta: Claude is done" {
			t.Errorf("it stays when it isn't true any more: %q", b.gone)
		}
		b.sees(t, "zeta/claude asking", "zeta: Claude has a question")
		b.sees(t, "zeta/claude waiting", "zeta: Claude is done") // it was allowed something that took long
		b.sees(t, "zeta/claude-2 asking", "zeta: Claude 2 has a question")
		b.sees(t, "zeta/deepseek waiting", "zeta: DeepSeek is done")
		b.sees(t, "yeti/ssh-1 waiting", "yeti: Claude on workbox is done")
		b.sees(t, "yeti/ssh-1 ") // the connection is gone for a while
		b.sees(t, "yeti/ssh-1 waiting")

		// Only for a moment: it goes on by itself.
		b.does("zeta/deepseek", "asking")
		time.Sleep(every)
		synctest.Wait()
		b.mu.Lock()
		if len(b.shown) != 0 {
			t.Errorf("too soon: %q", b.shown)
		}
		b.mu.Unlock()
		b.sees(t, "zeta/deepseek working")

		// The owner looks at it, and then leaves.
		b.Looks("zeta")
		b.does("zeta/deepseek", "waiting")
		time.Sleep(2 * every)
		b.mu.Lock()
		if len(b.shown) != 0 {
			t.Errorf("the owner looks at it: %q", b.shown)
		}
		b.mu.Unlock()
		b.sees(t, "zeta/deepseek waiting")
		b.sees(t, "zeta/deepseek working")
		b.sees(t, "zeta/deepseek waiting", "zeta: DeepSeek is done")

		b.mu.Lock()
		b.click = true
		b.mu.Unlock()
		b.sees(t, "zeta/deepseek asking", "zeta: DeepSeek has a question")
		if strings.Join(b.open, ";") != "zeta token" {
			t.Errorf("a click opened %q", b.open)
		}

		// The tab is closed, and there is a new one of its name.
		b.does("zeta/deepseek", "asking")
		b.mu.Lock()
		b.click, b.gone = false, nil
		b.mu.Unlock()
		b.sees(t, "zeta/deepseek working")
		b.sees(t, "zeta/deepseek asking", "zeta: DeepSeek has a question")
		b.sees(t, "zeta/deepseek closed")
		b.mu.Lock()
		if strings.Join(b.gone, "") != "zeta: DeepSeek has a question" {
			t.Errorf("a question of a tab that isn't there: %q", b.gone)
		}
		b.mu.Unlock()
		b.sees(t, "zeta/deepseek waiting") // what it says from the start is no news
		b.sees(t, "zeta/deepseek working")
		b.sees(t, "zeta/deepseek waiting", "zeta: DeepSeek is done")
		b.mu.Lock()
		b.gone = nil
		b.mu.Unlock()
		b.does("zeta/deepseek", "closed")
		time.Sleep(every)
		b.sees(t, "zeta/deepseek waiting")
		b.mu.Lock()
		if len(b.gone) != 0 {
			t.Errorf("it couldn't be seen for a moment, and the note is gone: %q", b.gone)
		}
		b.mu.Unlock()
		b.sees(t, "zeta/deepseek working")

		// "yeti: Claude on workbox is done" and Claude 2's question are still there.
		b.gone = nil
		stop()
		<-ended
		if len(b.gone) != 2 {
			t.Errorf("after the end: %q", b.gone)
		}
	})
}

func TestQuiet(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := setup(t)
		ctx, stop := context.WithCancel(t.Context())
		defer synctest.Wait()
		defer stop()
		if !b.On() {
			t.Error("off from the start")
		}
		if err := b.Turn(false); err != nil || b.On() {
			t.Errorf("still on: %v", err)
		}
		go b.Run(ctx)
		b.sees(t, "zeta/claude working")
		b.sees(t, "zeta/claude waiting")
		b.mu.Lock()
		b.click = true // or the example stays
		b.mu.Unlock()
		b.does("zeta/claude", "waiting")
		if err := b.Turn(true); err != nil || !b.On() {
			t.Errorf("still off: %v", err)
		}
		synctest.Wait()
		b.mu.Lock()
		if strings.Join(b.shown, "") != "Notifications are on" {
			t.Errorf("no example: %q", b.shown)
		}
		b.mu.Unlock()
		b.sees(t, "zeta/claude waiting")
		b.sees(t, "zeta/claude asking", "zeta: Claude has a question")
	})
}

// Some browsers run until they are closed.
func TestBrowser(t *testing.T) {
	bin := t.TempDir()
	os.WriteFile(filepath.Join(bin, "xdg-open"), []byte("#!/bin/sh\necho \"$1 $XDG_ACTIVATION_TOKEN\" >"+bin+"/new; mv "+bin+"/new "+bin+"/asked; exec sleep 3\n"), 0o755)
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	began := time.Now()
	Browser("http://x/", "token")
	if time.Since(began) > 2*time.Second {
		t.Error("it waits for the browser's end")
	}
	for range 200 {
		if b, err := os.ReadFile(bin + "/asked"); err == nil {
			if string(b) != "http://x/ token\n" {
				t.Errorf("%s", b)
			}
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Error("no browser")
}

// A stand-in for the desktop's program.
func TestDesktop(t *testing.T) {
	bin := t.TempDir()
	put := func(script string) {
		if err := os.WriteFile(filepath.Join(bin, "notify-send"), []byte("#!/bin/bash\nprintf '%s|' \"$@\" >"+bin+"/args\n"+script), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	put("echo a-token >&3; echo default\n")
	if token, clicked := Desktop(t.Context(), Note{Title: "-x: Claude has a question", Text: "b", Icon: "i", Stays: true}); token != "a-token" || !clicked {
		t.Errorf("%q %v", token, clicked)
	}
	if s, _ := os.ReadFile(bin + "/args"); !strings.HasSuffix(string(s), "|--expire-time=0|--|-x: Claude has a question|b|") {
		t.Errorf("%s", s)
	}
	put("")
	if _, clicked := Desktop(t.Context(), Note{Title: "a"}); clicked {
		t.Error("it wasn't clicked")
	}
	put("trap 'touch " + bin + "/removed; exit' INT; while :; do sleep .02; done\n")
	ctx, cancel := context.WithTimeout(t.Context(), 300*time.Millisecond)
	defer cancel()
	if _, clicked := Desktop(ctx, Note{Title: "a"}); clicked {
		t.Error("it wasn't clicked")
	}
	if _, err := os.Stat(bin + "/removed"); err != nil {
		t.Error("the note stays on the screen")
	}
}
