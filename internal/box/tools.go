package box

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"net/http"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/abno525/abgen/internal/catalog"
	"github.com/abno525/abgen/internal/github"
	"github.com/abno525/abgen/internal/hindsight"
)

// deepSeek is where the Claude Code that works with DeepSeek has its settings and
// conversations, in a project's home folder. The other one has them in .claude.
const deepSeek = ".claude-deepseek"

const bashrc = `PS1='\[\e[2m\]\w\[\e[0m\] \$ '
HISTSIZE=10000
. /usr/share/bash-completion/bash_completion
`

// Hooks tell the panel about a Claude. They leave two things in the tab's folder:
// whether it is Claude's turn or the owner's, and which conversation it is, so
// that the tab goes on with it next time. Containers from before there were tabs
// use them too, and other machines, where jq may be missing. interrupt is for a
// Claude Code that knows this event.
//
// Claude's helpers cause the same events, also in the background after Claude
// itself is done. They only count when they ask something. Until that is
// answered, state.was has what the word goes back to.
func Hooks(interrupt bool) map[string]any {
	type m = map[string]any
	run := func(matcher, command string) []m {
		return []m{{"matcher": matcher, "hooks": []m{{"type": "command", "command": command}}}}
	}
	do := func(matcher, command string) []m {
		return run(matcher, `s="${ABGEN_TAB:-$HOME/.abgen}/state"; `+command)
	}
	turn := func(word, matcher string) []m { return do(matcher, `rm -f "$s.was"; echo `+word+` >"$s"`) }
	const helper, back = `grep -q '"agent_id" *:'`, `[ ! -e "$s.was" ] || mv "$s.was" "$s"`
	asks := func(matcher string) []m {
		return do(matcher, `if ! `+helper+`; then rm -f "$s.was"; elif [ ! -e "$s.was" ]; then cp "$s" "$s.was" 2>/dev/null; fi; echo asking >"$s"`)
	}
	all := m{
		"SessionStart":      run("", `sed -n 's/.*"session_id" *: *"\([^"]*\)".*/\1/p' >"${ABGEN_TAB:-$HOME/.abgen}/talk"`),
		"UserPromptSubmit":  turn("working", ""),
		"PostToolUse":       do("", `if `+helper+`; then `+back+`; elif [ -e "$s.was" ]; then echo working >"$s.was"; else echo working >"$s"; fi`),
		"SubagentStop":      do("", back),
		"PreToolUse":        asks("AskUserQuestion|ExitPlanMode"),
		"PermissionRequest": asks(""),
		"Notification":      append(asks("elicitation_dialog|elicitation_url_dialog"), turn("waiting", "idle_prompt")...),
		"Stop":              turn("waiting", ""),
		"StopFailure":       turn("waiting", ""), // an error, or the limit was reached
	}
	if interrupt {
		all["Interrupt"] = turn("waiting", "") // Esc
	}
	return all
}

// knowsInterrupt: this Claude Code is 2.1.335 or newer. Its installer names the
// file after the version.
func knowsInterrupt(claude string) bool {
	file, _ := filepath.EvalSymlinks(claude)
	var v [3]int
	if n, _ := fmt.Sscanf(filepath.Base(file), "%d.%d.%d", &v[0], &v[1], &v[2]); n < 3 {
		return false
	}
	return slices.Compare(v[:], []int{2, 1, 335}) >= 0
}

// plugin is where Hindsight's plugin is inside.
const plugin = "/opt/abgen/hindsight/plugin"

// claudeSettings go to every Claude inside. The container keeps it apart, so its
// own sandbox is off. If the owner's Claude has a memory, it may be used without a
// question each time: it is the project's own.
func claudeSettings(interrupt, memory bool) []byte {
	hooks, all := Hooks(interrupt), map[string]any{"sandbox": map[string]any{"enabled": false}}
	if memory {
		for event, more := range hindsight.Hooks(plugin) {
			hooks[event] = append(hooks[event].([]map[string]any), more...)
		}
		all["permissions"] = map[string]any{"allow": []string{"mcp__hindsight"}}
	}
	all["hooks"] = hooks
	b, _ := json.Marshal(all)
	return b
}

// syncTools copies the owner's Claude, skills and plugins to the folder that
// every container sees read-only, so that the versions are the same as outside.
func (b *Boxes) syncTools() error {
	dir := filepath.Join(b.Data, "tools")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	claude, memory := filepath.Join(b.Home, ".local/bin/claude"), b.memory().There()
	if err := copyFile(claude, filepath.Join(dir, "claude")); err != nil {
		return fmt.Errorf("Claude Code isn't where it should be: %w", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "claude.json"), claudeSettings(knowsInterrupt(claude), memory), 0o644); err != nil {
		return err
	}
	for _, old := range []string{"omp", "omp.ts"} { // the second agent until abgen had Claude Code for DeepSeek too
		os.Remove(filepath.Join(dir, old))
	}
	skills := map[string]string{}
	found, _ := os.ReadDir(filepath.Join(b.Home, ".claude/skills"))
	for _, d := range found { // the other one of Hindsight is about setting it up, which is done outside
		if n := d.Name(); d.IsDir() && n[0] != '.' && n != "synced" && (!strings.HasPrefix(n, "hindsight-") || memory && n == "hindsight-coding-agent") {
			skills[n] = filepath.Join(b.Home, ".claude/skills", n)
		}
	}
	mind := map[string]string{}
	if memory {
		mind["plugin"] = b.memory().Plugin()
		if err := os.WriteFile(filepath.Join(dir, "mind.json"), hindsight.Server(plugin), 0o644); err != nil {
			return err
		}
	}
	return errors.Join(mirror(skills, filepath.Join(dir, "skills")), mirror(b.plugins(), filepath.Join(dir, "plugins")), mirror(mind, filepath.Join(dir, "hindsight")))
}

// plugins finds the folders of the plugins that are switched on, without those
// that need an MCP server.
func (b *Boxes) plugins() map[string]string {
	var set struct{ EnabledPlugins map[string]bool }
	var have struct {
		Plugins map[string][]struct{ InstallPath string }
	}
	base := filepath.Join(b.Home, ".claude/plugins")
	readJSON(filepath.Join(b.Home, ".claude/settings.json"), &set)
	readJSON(filepath.Join(base, "installed_plugins.json"), &have)
	out := map[string]string{}
	for id, on := range set.EnabledPlugins {
		name, _, _ := strings.Cut(id, "@")
		if !on || len(have.Plugins[id]) == 0 || name == "" || strings.ContainsAny(name, "/.") {
			continue
		}
		dir := have.Plugins[id][0].InstallPath
		var manifest struct{ McpServers any }
		_, mcp := os.Stat(filepath.Join(dir, ".mcp.json"))
		if !strings.HasPrefix(dir, base+"/") || mcp == nil || readJSON(filepath.Join(dir, ".claude-plugin/plugin.json"), &manifest) != nil || manifest.McpServers != nil {
			continue
		}
		out[name] = dir
	}
	return out
}

// mindFile has the settings for Hindsight, in a project's home folder.
const mindFile = ".hindsight/coding-agent.json"

func (b *Boxes) memory() *hindsight.Memory {
	b.know.Do(func() { b.mind.Home = b.Home })
	return &b.mind
}

// lead opens a project's relay. It returns the port, and whether that leads to a
// memory. Without a relay, everything else works.
func (b *Boxes) lead(name string) (port int, mind bool) {
	port, err := b.ways.Open(name, 0, b.beyond(name))
	if err == nil {
		err = b.Repos(name)
	}
	if err != nil {
		log.Printf("%s: its agents can't read private repos: %v", name, err)
	}
	return port, port != 0 && b.remember(name, port)
}

// beyond is what a project's relay leads to.
func (b *Boxes) beyond(name string) http.Handler {
	mind, hub := b.memory().Handler(filepath.Join(b.Root, name)), b.hub.Handler(func() string { return b.reads(name) })
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, github.Path) {
			hub.ServeHTTP(w, r)
		} else {
			mind.ServeHTTP(w, r)
		}
	})
}

// reads: the private repos that a project's agents may read.
func (b *Boxes) reads(name string) string {
	if b.GitHub == nil {
		return ""
	}
	return b.GitHub(name)
}

// Repos tells an open project's git which repos the relay reads for it. The relay
// asks the owner's list itself, so this is no more than the way there.
func (b *Boxes) Repos(name string) error {
	port := b.ways.Port(name)
	if port == 0 {
		return nil // it is told when the project is opened
	}
	return b.put(name, github.File, github.Config(b.reads(name), port))
}

// remember gives a project's agents the memory that the owner's own Claude has of
// it, if there is one. The relay on this port leads there.
func (b *Boxes) remember(name string, port int) bool {
	project := filepath.Join(b.Root, name)
	conf, err := b.memory().Config(project, port)
	if err == nil && conf != nil {
		err = b.put(name, mindFile, conf)
	}
	if err != nil {
		log.Printf("%s has no memory: %v", name, err)
	}
	if err != nil || conf == nil {
		return false
	}
	go b.memory().Wake(project)
	return true
}

// put writes a file into a project's home folder, never through a link.
func (b *Boxes) put(name, file string, text []byte) error {
	root, err := b.home(name)
	if err != nil {
		return err
	}
	defer root.Close()
	if err := root.MkdirAll(path.Dir(file), 0o755); err != nil {
		return err
	}
	if err := root.Remove(file); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	f, err := root.OpenFile(file, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		return err
	}
	_, err = f.Write(text)
	return errors.Join(err, f.Close())
}

func readJSON(file string, v any) error {
	b, err := os.ReadFile(file)
	if err != nil {
		return err
	}
	return json.Unmarshal(b, v)
}

// mirror makes dst hold a copy of each folder in from, under its name, and
// nothing else. Links are left out.
func mirror(from map[string]string, dst string) error {
	keep := map[string]bool{dst: true}
	for name, src := range from {
		err := filepath.WalkDir(src, func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			rel, _ := filepath.Rel(src, p)
			to := filepath.Join(dst, name, rel)
			switch {
			case d.IsDir():
				keep[to] = true
				if was, err := os.Lstat(to); err == nil && !was.IsDir() {
					os.Remove(to)
				}
				return os.MkdirAll(to, 0o755)
			case d.Type().IsRegular():
				keep[to] = true
				if was, err := os.Lstat(to); err == nil && was.IsDir() {
					os.RemoveAll(to)
				}
				return copyFile(p, to)
			}
			return nil
		})
		if err != nil {
			return err
		}
	}
	if err := os.MkdirAll(dst, 0o755); err != nil {
		return err
	}
	return filepath.WalkDir(dst, func(p string, d fs.DirEntry, err error) error {
		if err != nil || keep[p] {
			return err
		}
		if err := os.RemoveAll(p); err != nil {
			return err
		}
		if d.IsDir() {
			return filepath.SkipDir
		}
		return nil
	})
}

// copyFile copies src unless dst has its size and time. A program that runs from
// dst keeps the old file. On btrfs the copy takes no space.
func copyFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	is, err := in.Stat()
	if err != nil {
		return err
	}
	if was, err := os.Lstat(dst); err == nil && was.Mode().IsRegular() && was.Size() == is.Size() && was.ModTime().Equal(is.ModTime()) {
		return nil
	}
	out, err := os.CreateTemp(filepath.Dir(dst), ".copy-*")
	if err != nil {
		return err
	}
	defer os.Remove(out.Name()) // does nothing after the rename
	_, err = io.Copy(out, in)
	err = errors.Join(err, out.Chmod(is.Mode().Perm()|0o444), out.Close(), os.Chtimes(out.Name(), is.ModTime(), is.ModTime()))
	if err != nil {
		return err
	}
	return os.Rename(out.Name(), dst)
}

// Begin prepares the home folder of a project that was just made: Claude is told
// first what the owner wants, and the preview installs the template's packages,
// or tests a Go program, without asking. The folder holds nothing but the template, so Claude doesn't
// ask whether to trust it either.
func (b *Boxes) Begin(name, first string) error {
	if !catalog.ValidName(name) {
		return fmt.Errorf("%q can't be a project name", name)
	}
	defer b.lock(name)()
	homes := filepath.Join(b.Data, "homes")
	if _, err := os.Lstat(filepath.Join(homes, name)); err == nil {
		// Of an older project with this name. Its conversations must not go on here.
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		if b.running(ctx, name) {
			podman(ctx, nil, "stop", "--ignore", "--time=3", container(name))
		}
		if err := logout(filepath.Join(homes, name)); err != nil {
			return err
		}
		if err := errors.Join(os.Rename(filepath.Join(homes, name), filepath.Join(homes, "."+name+time.Now().Format("-20060102-150405"))), b.dropCache(name)); err != nil {
			return err
		}
	}
	if err := b.prepareHome(name); err != nil {
		return err
	}
	root, err := os.OpenRoot(filepath.Join(homes, name))
	if err != nil {
		return err
	}
	defer root.Close()
	known, err := json.Marshal(map[string]any{
		"hasCompletedOnboarding": true,
		"projects":               map[string]any{filepath.Join(b.Root, name): map[string]any{"hasTrustDialogAccepted": true}},
	})
	if err != nil {
		return err
	}
	err = errors.Join(root.WriteFile(".claude.json", known, 0o644), root.WriteFile(deepSeek+"/.claude.json", known, 0o644))
	if _, no := os.Lstat(filepath.Join(b.Root, name, "package.json")); no == nil {
		err = errors.Join(err, root.WriteFile(".abgen/install", nil, 0o644))
	}
	if _, no := os.Lstat(filepath.Join(b.Root, name, "go.mod")); no == nil {
		err = errors.Join(err, root.WriteFile(".abgen/watch", nil, 0o644))
	}
	if first != "" {
		err = errors.Join(err, root.WriteFile(".abgen/first", []byte(first), 0o644))
	}
	return err
}

// prepareHome gives a project its own home folder with the owner's taste in it,
// and none of the owner's secrets. What is there already stays: it may have been
// changed inside. An agent can put links there, so nothing here follows one out.
func (b *Boxes) prepareHome(name string) error {
	dir := filepath.Join(b.Data, "homes", name)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer root.Close()

	all := map[string]any{}
	readJSON(filepath.Join(b.Home, ".claude/settings.json"), &all)
	taste := func(some map[string]any, keys ...string) string {
		for _, k := range keys {
			if v, ok := all[k]; ok {
				some[k] = v
			}
		}
		s, _ := json.MarshalIndent(some, "", "  ")
		return string(s)
	}
	// In auto mode, Anthropic's servers check what Claude wants to do. DeepSeek's
	// don't, and every action would end in a long question about that.
	asks := map[string]any{"permissions": map[string]any{"disableAutoMode": "disable"}}
	dirs := []string{".claude", deepSeek}
	for _, t := range b.tabs(name) {
		dirs = append(dirs, path.Join(tabsDir, t.ID))
	}
	if in, err := filepath.Rel(b.Home, filepath.Join(b.Root, name)); err == nil && filepath.IsLocal(in) {
		dirs = append(dirs, in) // the project goes here. Podman would make it as another user.
	}
	for _, d := range dirs {
		if err := root.MkdirAll(d, 0o755); err != nil {
			return err
		}
	}
	for _, t := range b.tabs(name) { // what they say is from the last time
		for _, f := range []string{"state", "state.was"} {
			if err := root.Remove(path.Join(tabsDir, t.ID, f)); err != nil && !errors.Is(err, fs.ErrNotExist) {
				return err
			}
		}
	}
	for file, s := range map[string]string{
		".claude.json":              `{"hasCompletedOnboarding":true}`,
		deepSeek + "/.claude.json":  `{"hasCompletedOnboarding":true}`,
		".claude/settings.json":     taste(map[string]any{}, "theme", "tui", "verbose", "awaySummaryEnabled", "model", "effortLevel"),
		deepSeek + "/settings.json": taste(asks, "theme", "tui", "verbose", "awaySummaryEnabled"),
		".bashrc":                   bashrc,
		".gitconfig":                b.identity() + nobody,
	} {
		if file == ".gitconfig" && s != nobody { // it was made before the PC's git knew the owner
			if was, err := root.ReadFile(file); err == nil && (string(was) == nobody || string(was) == empty) {
				root.Remove(file)
			}
		}
		f, err := root.OpenFile(file, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
		if errors.Is(err, fs.ErrExist) {
			continue
		} else if err != nil {
			return err
		}
		_, err = f.WriteString(s)
		if err := errors.Join(err, f.Close()); err != nil {
			return err
		}
	}
	for _, at := range []string{".claude", deepSeek} {
		if err := root.Symlink("/opt/abgen/skills", at+"/skills"); err != nil && !errors.Is(err, fs.ErrExist) {
			return err
		}
	}
	return nil
}

// What a project's git knows without a name. empty is from earlier versions.
const (
	nobody = "[init]\n\tdefaultBranch = main\n"
	empty  = "[user]\n\tname = \"\"\n\temail = \"\"\n" + nobody
)

// identity is the owner's name and email for git. With empty ones, git would
// refuse every commit instead of saying what is missing.
func (b *Boxes) identity() string {
	name, email := b.git("user.name"), b.git("user.email")
	if name == "" || email == "" {
		return ""
	}
	return fmt.Sprintf("[user]\n\tname = %s\n\temail = %s\n", strconv.Quote(name), strconv.Quote(email))
}

// git reads one of the owner's git settings, which can be in a file that the
// usual one includes.
func (b *Boxes) git(key string) string {
	cmd := exec.Command("git", "config", "--global", "--includes", "--get", key)
	cmd.Env = []string{"HOME=" + b.Home, "PATH=" + os.Getenv("PATH")}
	out, _ := cmd.Output()
	return strings.TrimSpace(string(out))
}
