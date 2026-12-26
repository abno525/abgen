package box

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/abno525/abgen/image"
)

// running makes podman say that every project is open, and keeps what it was asked.
func running(t *testing.T) (log string) {
	t.Helper()
	bin := t.TempDir()
	log = filepath.Join(bin, "log")
	put(t, bin, map[string]string{"podman": "#!/bin/sh\necho \"$*\" >>" + log + "\ncase \"$*\" in *inspect*abgen-closed) exit 1 ;; *inspect*) echo true ;; esac\n"})
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	return log
}

func ids(tabs []Tab) string {
	var out []string
	for _, t := range tabs {
		out = append(out, strings.TrimSuffix(t.ID+":"+t.Agent, ":"))
	}
	return strings.Join(out, " ")
}

func TestTabs(t *testing.T) {
	log := running(t)
	ctx, b := context.Background(), pc(t)
	if err := b.prepareHome("zeta"); err != nil {
		t.Fatal(err)
	}
	add := func(kind, want string) {
		t.Helper()
		if got, err := b.New(ctx, "zeta", kind); got != want || err != nil {
			t.Errorf("a new %s: %q, %v; want %s", kind, got, err, want)
		}
	}
	see := func(want string) {
		t.Helper()
		if got := ids(b.tabs("zeta")); got != want {
			t.Errorf("tabs: %s\nwant: %s", got, want)
		}
	}
	see("claude deepseek shell")
	add("shell", "shell-2")
	add("claude", "claude-2")
	add("claude", "claude-3")
	add("deepseek", "deepseek-2")
	home := filepath.Join(b.Data, "homes/zeta")
	put(t, home, map[string]string{
		".abgen/tabs/claude-2/state": "working\n", ".abgen/tabs/claude-2/talk": "a conversation",
		".abgen/tabs/claude-1/x": "", ".abgen/tabs/claude-10/x": "", ".abgen/tabs/preview-2/x": "", ".abgen/tabs/<b>/x": "", ".abgen/tabs/shell-9": "a file",
	})
	see("claude claude-2:working claude-3 deepseek deepseek-2 shell shell-2")

	if err := b.Close(ctx, "zeta", "claude-2"); err != nil {
		t.Error(err)
	}
	if s := read(t, log); !strings.Contains(s, "exec abgen-zeta tmux -L claude-2 kill-server\n") {
		t.Errorf("its program goes on: %s", s)
	}
	see("claude claude-3 deepseek deepseek-2 shell shell-2")
	if _, err := b.Attach(ctx, "zeta", "claude-2"); err == nil || !strings.Contains(err.Error(), "closed") {
		t.Errorf("a window that still shows the tab starts it again: %v", err)
	}
	add("claude", "claude-2")
	if _, err := os.Stat(filepath.Join(home, ".abgen/tabs/claude-2/talk")); err == nil {
		t.Error("the conversation of the tab before goes on in the new one")
	}

	for _, kind := range []string{"", "preview", "root", "claude-2", "../x"} {
		if got, err := b.New(ctx, "zeta", kind); err == nil {
			t.Errorf("a new %q: %s", kind, got)
		}
	}
	for _, tab := range []string{"claude", "preview", "", "..", "../first", "claude-2/..", "claude-22"} {
		if b.Close(ctx, "zeta", tab) == nil {
			t.Errorf("closed %q", tab)
		}
	}
	if _, err := b.New(ctx, "closed", "shell"); err == nil || !strings.Contains(err.Error(), "isn't open") {
		t.Errorf("a tab in a closed project: %v", err)
	}
	if _, err := b.New(ctx, "../homes/zeta", "shell"); err == nil {
		t.Error("a tab in something that isn't a project")
	}
	for range 5 {
		b.New(ctx, "zeta", "claude")
	}
	add("claude", "claude-9")
	if _, err := b.New(ctx, "zeta", "claude"); err == nil || !strings.Contains(err.Error(), "close one") {
		t.Errorf("no limit: %v", err)
	}

	// What was open is there again next time, but nobody works or waits yet.
	put(t, home, map[string]string{".abgen/tabs/claude-9/state": "waiting\n", ".abgen/tabs/claude/state": "working\n"})
	if err := b.prepareHome("zeta"); err != nil {
		t.Fatal(err)
	}
	see("claude claude-2 claude-3 claude-4 claude-5 claude-6 claude-7 claude-8 claude-9 deepseek deepseek-2 shell shell-2")
}

func TestAgentState(t *testing.T) {
	t.Parallel()
	b := pc(t)
	if err := b.prepareHome("zeta"); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(b.Data, "homes/zeta/.abgen/tabs")
	file := filepath.Join(dir, "claude/state")
	agent := func() string { return b.tabs("zeta")[0].Agent }
	for s, want := range map[string]string{"working\n": "working", "waiting\n": "waiting", "asking\n": "asking", "": "", "<b>": "", strings.Repeat("waiting\n", 9999): ""} {
		put(t, dir, map[string]string{"claude/state": s})
		if got := agent(); got != want {
			t.Errorf("%.9q: got %q", s, got)
		}
	}
	// The files are the container's. A link must not lead out, and a pipe not
	// hold up the list.
	outside := t.TempDir()
	put(t, outside, map[string]string{"state": "waiting\n", "claude/state": "waiting\n", "claude-2/state": "waiting\n"})
	plain := func(what string) {
		t.Helper()
		done := make(chan string, 1)
		go func() { done <- ids(b.tabs("zeta")) }()
		select {
		case got := <-done:
			if got != "claude deepseek shell" {
				t.Errorf("%s: %s", what, got)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("waits for ", what)
		}
	}
	pipe := func(at string) {
		if err := syscall.Mkfifo(at, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	os.Remove(file)
	link(t, filepath.Join(outside, "state"), file)
	plain("a link to a state")
	os.Remove(file)
	pipe(file)
	plain("a pipe as a state")
	os.RemoveAll(dir)
	link(t, outside, dir)
	plain("a link to other tabs")
	os.Remove(dir)
	pipe(dir)
	plain("a pipe instead of the tabs")
	os.Remove(dir)
	plain("no tabs")
}

func TestAgents(t *testing.T) {
	t.Parallel()
	b := pc(t)
	if got := b.Agents(); len(got) != 0 {
		t.Errorf("before anything was open: %+v", got)
	}
	for _, n := range []string{"zeta", "yeti"} {
		if err := b.prepareHome(n); err != nil {
			t.Fatal(err)
		}
	}
	put(t, b.Data, map[string]string{"homes/zeta/.abgen/tabs/deepseek-2/state": "asking\n", "homes/.old-20261223/.abgen/tabs/claude/state": "waiting\n", "homes/file": ""})
	got := b.Agents()
	if len(got) != 2 || got[0].Name != "yeti" || ids(got[0].Tabs) != "claude deepseek shell" || ids(got[1].Tabs) != "claude deepseek deepseek-2:asking shell" {
		t.Errorf("%+v", got)
	}
}

func TestSummary(t *testing.T) {
	t.Parallel()
	for want, all := range map[string][][]Tab{
		"":        {nil, {{ID: "claude", Agent: ""}}},
		"working": {{{ID: "claude", Agent: "working"}, {ID: "claude-2", Agent: ""}}, {{ID: "claude", Agent: ""}, {ID: "claude-2", Agent: "working"}}},
		"asking":  {{{ID: "claude", Agent: "waiting"}, {ID: "deepseek", Agent: "asking"}, {ID: "deepseek-2", Agent: "working"}}},
		"waiting": {{{ID: "claude", Agent: "waiting"}, {ID: "claude-2", Agent: "working"}}, {{ID: "claude", Agent: "working"}, {ID: "claude-2", Agent: "waiting"}}},
	} {
		for _, tabs := range all {
			if got := Summary(tabs); got != want {
				t.Errorf("%v: %q, want %q", tabs, got, want)
			}
		}
	}
}

func TestPaste(t *testing.T) {
	t.Parallel()
	b := pc(t)
	if err := b.prepareHome("zeta"); err != nil {
		t.Fatal(err)
	}
	png, jpg := []byte("\x89PNG\r\n\x1a\nrest"), []byte("\xff\xd8\xff\xe0rest")
	var got []string
	for _, pic := range [][]byte{png, png, jpg} {
		at, err := b.Paste("zeta", pic)
		if err != nil {
			t.Fatal(err)
		}
		in, ok := strings.CutPrefix(at, b.Home+"/") // where it is inside
		if !ok || read(t, b.Data, "homes/zeta", in) != string(pic) {
			t.Errorf("%s doesn't hold the picture", at)
		}
		got = append(got, at)
	}
	if got[0] == got[1] || filepath.Ext(got[0]) != ".png" || filepath.Ext(got[2]) != ".jpg" || strings.ContainsAny(got[0], " ()'") {
		t.Errorf("names: %q", got)
	}
	for name, pic := range map[string][]byte{"zeta": []byte("<svg onload=x>"), "nobody": png, "../homes/zeta": png, "": png} {
		if at, err := b.Paste(name, pic); err == nil {
			t.Errorf("%q took %.9q as %s", name, pic, at)
		}
	}
	dir, outside := filepath.Join(b.Data, "homes/zeta/.abgen/pasted"), t.TempDir()
	os.RemoveAll(dir)
	link(t, outside, dir)
	if _, err := b.Paste("zeta", png); err == nil || len(tree(t, outside)) != 0 {
		t.Errorf("followed a link out: %v", err)
	}
}

// A project that is open while abgen gets a new image keeps the old one.
func TestListOld(t *testing.T) {
	bin := t.TempDir()
	put(t, bin, map[string]string{"podman": `#!/bin/sh
echo '[{"Image":"localhost/abgen:before","Labels":{"abgen":"a","abgen.port":"1"}},{"Image":"` + image.Main.Tag() + `","Labels":{"abgen":"b","abgen.port":"1"},"Ports":[{"host_ip":"127.0.0.1","container_port":1,"host_port":1},{"container_port":17490,"host_port":40123}]}]'
`})
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	all, err := pc(t).List(context.Background())
	if err != nil || len(all) != 2 || !all[0].Old || all[1].Old || ids(all[0].Tabs) != "claude deepseek shell" || all[0].Gate != 0 || all[1].Gate != 40123 {
		t.Errorf("%+v, %v", all, err)
	}
}

// The hooks also serve a Claude in a container from before there were tabs.
// An older Claude Code shows a warning about an event that it doesn't know.
func TestKnowsInterrupt(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	for name, want := range map[string]bool{"2.1.335": true, "2.1.358": true, "2.2.0": true, "3.0.1": true, "2.1.334": false, "2.0.999": false, "1.9.400": false, "claude": false, "2.1": false} {
		link := filepath.Join(dir, "to-"+name)
		put(t, dir, map[string]string{"versions/" + name: "x"})
		if err := os.Symlink("versions/"+name, link); err != nil {
			t.Fatal(err)
		}
		if got := knowsInterrupt(link); got != want {
			t.Errorf("%s: %v", name, got)
		}
	}
	if _, there := Hooks(false)["Interrupt"]; there || knowsInterrupt(filepath.Join(dir, "nothing")) {
		t.Error("an older one gets it")
	}
}

func TestHooks(t *testing.T) {
	t.Parallel()
	var set struct {
		Hooks map[string][]struct{ Hooks []struct{ Command string } }
	}
	if err := json.Unmarshal(claudeSettings(true, false), &set); err != nil {
		t.Fatal(err)
	}
	tell := func(event, env, in string) {
		t.Helper()
		if len(set.Hooks[event]) == 0 {
			t.Fatalf("there is nothing for %s", event)
		}
		cmd := exec.Command("sh", "-c", set.Hooks[event][0].Hooks[0].Command)
		cmd.Env = append(os.Environ(), env)
		cmd.Stdin = strings.NewReader(in)
		if out, err := cmd.CombinedOutput(); err != nil || len(out) != 0 {
			t.Errorf("%s: %s %v", event, out, err)
		}
	}
	run := func(event, env string) { t.Helper(); tell(event, env, `{"session_id":"abc-1"}`) }
	home := t.TempDir()
	put(t, home, map[string]string{".abgen/tabs/claude-2/x": ""})
	t.Run("tab", func(t *testing.T) {
		for _, event := range []string{"PreToolUse", "PermissionRequest", "Notification"} {
			run("PostToolUse", "ABGEN_TAB="+home+"/.abgen/tabs/claude-2")
			run(event, "ABGEN_TAB="+home+"/.abgen/tabs/claude-2")
			if got := read(t, home, ".abgen/tabs/claude-2/state"); got != "asking\n" {
				t.Errorf("%s: %q", event, got)
			}
		}
		run("Stop", "ABGEN_TAB="+home+"/.abgen/tabs/claude-2")
		run("SessionStart", "ABGEN_TAB="+home+"/.abgen/tabs/claude-2")
		if got := read(t, home, ".abgen/tabs/claude-2/state") + read(t, home, ".abgen/tabs/claude-2/talk"); got != "waiting\nabc-1" {
			t.Errorf("%q", got)
		}
	})
	t.Run("helpers", func(t *testing.T) {
		dir := t.TempDir()
		steps := func(want string, events ...string) {
			t.Helper()
			for _, e := range events {
				in := `{"session_id":"abc-1","tool_response":"{\"agent_id\":1}"}`
				e, helper := strings.CutPrefix(e, "helper:")
				if helper {
					in = `{"session_id":"abc-1", "agent_id": "a-1"}`
				}
				tell(e, "ABGEN_TAB="+dir, in)
			}
			if got := read(t, dir, "state"); got != want+"\n" {
				t.Errorf("%v: %q, want %s", events, got, want)
			}
		}
		steps("working", "UserPromptSubmit", "helper:PostToolUse", "PostToolUse")
		steps("waiting", "Stop", "helper:PostToolUse", "helper:SubagentStop") // it worked on in the background: that isn't Claude's turn
		steps("asking", "helper:PermissionRequest")
		steps("waiting", "helper:PostToolUse")
		steps("asking", "UserPromptSubmit", "helper:PermissionRequest", "PostToolUse") // the question is still there
		steps("working", "helper:SubagentStop")                                        // the answer was no
		steps("asking", "PermissionRequest", "helper:PostToolUse")                     // nor does a helper answer Claude's own
		steps("asking", "helper:PermissionRequest", "helper:PostToolUse")
		steps("working", "PostToolUse")
		steps("waiting", "helper:PermissionRequest", "Stop", "helper:PostToolUse")
		for _, event := range []string{"StopFailure", "Interrupt"} {
			steps("waiting", "UserPromptSubmit", event)
		}
	})
	t.Run("before tabs", func(t *testing.T) {
		run("UserPromptSubmit", "HOME="+home)
		if got := read(t, home, ".abgen/state"); got != "working\n" {
			t.Errorf("%q", got)
		}
	})
}

// Ideas can be written down before Podman is there, and deleted again.
func TestRemoveWithoutPodman(t *testing.T) {
	b := pc(t)
	t.Setenv("PATH", t.TempDir())
	var went []string
	if err := b.Remove(t.Context(), "zeta", func(p string) error { went = append(went, p); return nil }); err != nil || len(went) != 2 {
		t.Errorf("%v %q", err, went)
	}
}

func TestRemove(t *testing.T) {
	b, log := pc(t), running(t)
	b.Catalog = filepath.Join(b.Root, "abgen", "catalog")
	put(t, b.Root, map[string]string{"zeta/a": "", "abgen/catalog/zeta.toml": "", "abgen-2/a": ""})
	login := filepath.Join(b.Data, "homes/zeta/.claude/.credentials.json")
	put(t, b.Data, map[string]string{"homes/zeta/talk": "", "homes/zeta/.claude/.credentials.json": "a login"})
	var went []string
	var fails error
	away := func(path string) error {
		if _, err := os.Stat(login); err == nil {
			t.Errorf("Claude still has its login, and %s goes to the trash", path)
		}
		if !b.Busy() {
			t.Error("nobody may change the folder meanwhile")
		}
		went = append(went, path)
		return fails
	}
	for _, name := range []string{"abgen", "..", "", "a/b"} {
		if err := b.Remove(t.Context(), name, away); err == nil || b.MayRemove(name) == nil {
			t.Errorf("%q: %v", name, err)
		}
	}
	if b.MayRemove("abgen-2") != nil || len(went) != 0 {
		t.Errorf("went: %q", went)
	}
	// The login is where abgen doesn't reach it: nothing goes with it.
	os.RemoveAll(filepath.Join(b.Data, "homes/zeta/.claude"))
	os.Symlink(filepath.Join(b.Root, "zeta"), filepath.Join(b.Data, "homes/zeta/.claude"))
	if err := b.Remove(t.Context(), "zeta", away); err == nil || !strings.Contains(err.Error(), "/logout") || len(went) != 0 {
		t.Errorf("%v %q", err, went)
	}
	os.Remove(filepath.Join(b.Data, "homes/zeta/.claude"))
	put(t, b.Data, map[string]string{"homes/zeta/.claude/.credentials.json": "a login", "caches/zeta/go-mod/x@v1/x.go": "x", "caches/abgen-2/a": "x"})
	os.Chmod(filepath.Join(b.Data, "caches/zeta/go-mod/x@v1"), 0o555)
	fails = errors.New("another disk")
	if err := b.Remove(t.Context(), "zeta", away); !errors.Is(err, fails) || len(went) != 1 {
		t.Errorf("%v: its conversations went without it: %q", err, went)
	}
	went, fails = nil, nil
	if err := b.Remove(t.Context(), "zeta", away); err != nil || !slices.Equal(went, []string{filepath.Join(b.Root, "zeta"), filepath.Join(b.Data, "homes", "zeta")}) {
		t.Errorf("%v %q", err, went)
	}
	if left, _ := os.ReadDir(filepath.Join(b.Data, "caches")); len(left) != 1 || left[0].Name() != "abgen-2" {
		t.Errorf("downloads: %v", left)
	}
	if b.Busy() {
		t.Error("it is over")
	}
	if s := read(t, log); strings.Count(s, "stop --ignore --time=3 abgen-zeta\n") != 3 {
		t.Errorf("it still runs: %s", s)
	}
}
