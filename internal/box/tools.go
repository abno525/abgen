package box

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/abno525/abgen/internal/catalog"
)

// models is DeepSeek's own configuration for omp, from
// https://github.com/deepseek-ai/awesome-deepseek-agent/blob/main/docs/oh-my-pi.md
//
//go:embed models.yml
var models string

const ompConfig = `setupVersion: 3
theme:
  dark: titanium
update:
  auto: false
modelRoles:
  default: deepseek/deepseek-flash:high
`

const bashrc = `PS1='\[\e[2m\]\w\[\e[0m\] \$ '
HISTSIZE=10000
. /usr/share/bash-completion/bash_completion
`

// OmpExtension tells the panel what an omp is doing, as Hooks does for a Claude.
//
//go:embed omp.ts
var OmpExtension []byte

// Hooks tell the panel about a Claude. They leave two things in the tab's folder:
// whether it is Claude's turn or the owner's, and which conversation it is, so
// that the tab goes on with it next time. Containers from before there were tabs
// use them too, and other machines, where jq may be missing.
func Hooks() map[string]any {
	type m = map[string]any
	run := func(matcher, command string) []m {
		return []m{{"matcher": matcher, "hooks": []m{{"type": "command", "command": command}}}}
	}
	say := func(word, matcher string) []m {
		return run(matcher, "echo "+word+` >"${ABGEN_TAB:-$HOME/.abgen}/state"`)
	}
	return m{
		"SessionStart":      run("", `sed -n 's/.*"session_id" *: *"\([^"]*\)".*/\1/p' >"${ABGEN_TAB:-$HOME/.abgen}/talk"`),
		"UserPromptSubmit":  say("working", ""),
		"PostToolUse":       say("working", ""),
		"PreToolUse":        say("asking", "AskUserQuestion|ExitPlanMode"),
		"PermissionRequest": say("asking", ""),
		"Notification":      append(say("asking", "elicitation_dialog|elicitation_url_dialog"), say("waiting", "idle_prompt")...), // idle: also after Esc
		"Stop":              say("waiting", ""),
	}
}

// claudeSettings go to every Claude inside. The container keeps it apart, so its
// own sandbox is off.
func claudeSettings() []byte {
	b, _ := json.Marshal(map[string]any{"sandbox": map[string]any{"enabled": false}, "hooks": Hooks()})
	return b
}

// syncTools copies the owner's Claude, omp, skills and plugins to the folder that
// every container sees read-only, so that the versions are the same as outside.
func (b *Boxes) syncTools() error {
	dir := filepath.Join(b.Data, "tools")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	if err := copyFile(filepath.Join(b.Home, ".local/bin/claude"), filepath.Join(dir, "claude")); err != nil {
		return fmt.Errorf("Claude Code isn't where it should be: %w", err)
	}
	if err := copyFile(filepath.Join(b.Home, ".local/bin/omp"), filepath.Join(dir, "omp")); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	if err := os.WriteFile(filepath.Join(dir, "claude.json"), claudeSettings(), 0o644); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(dir, "omp.ts"), OmpExtension, 0o644); err != nil {
		return err
	}
	skills := map[string]string{}
	found, _ := os.ReadDir(filepath.Join(b.Home, ".claude/skills"))
	for _, d := range found { // Hindsight's need its server, which stays outside
		if n := d.Name(); d.IsDir() && n[0] != '.' && n != "synced" && !strings.HasPrefix(n, "hindsight-") {
			skills[n] = filepath.Join(b.Home, ".claude/skills", n)
		}
	}
	return errors.Join(mirror(skills, filepath.Join(dir, "skills")), mirror(b.plugins(), filepath.Join(dir, "plugins")))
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
	err = root.WriteFile(".claude.json", known, 0o644)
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

	all, taste := map[string]any{}, map[string]any{}
	readJSON(filepath.Join(b.Home, ".claude/settings.json"), &all)
	for _, k := range []string{"theme", "model", "effortLevel", "tui", "verbose", "awaySummaryEnabled"} {
		if v, ok := all[k]; ok {
			taste[k] = v
		}
	}
	settings, err := json.MarshalIndent(taste, "", "  ")
	if err != nil {
		return err
	}
	dirs := []string{".claude", ".omp/agent"}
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
		if err := root.Remove(path.Join(tabsDir, t.ID, "state")); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
	}
	for file, s := range map[string]string{
		".claude.json":          `{"hasCompletedOnboarding":true}`,
		".claude/settings.json": string(settings),
		".omp/agent/config.yml": ompConfig,
		".omp/agent/models.yml": models,
		".bashrc":               bashrc,
		".gitconfig":            b.identity() + nobody,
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
	if err := root.Symlink("/opt/abgen/skills", ".claude/skills"); err != nil && !errors.Is(err, fs.ErrExist) {
		return err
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
