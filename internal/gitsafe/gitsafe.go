// Package gitsafe says whether running git in a project folder could start a
// program from that folder. An agent can write everything in the folder, .git
// included, and git runs the hooks and some of the settings it finds there.
//
// It never follows a link and never runs anything from the folder.
package gitsafe

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
)

const maxConfig = 1 << 20

// Check returns the reasons not to run git in dir. None means go ahead.
func Check(dir string) []string {
	git := filepath.Join(dir, ".git")
	fi, err := os.Lstat(git)
	if os.IsNotExist(err) {
		return nil // no repository, nothing to run
	}
	if err != nil || !fi.IsDir() {
		return []string{".git points to somewhere else"}
	}
	var out []string
	if fi, err := os.Lstat(filepath.Join(git, "hooks")); err == nil {
		entries, err := os.ReadDir(filepath.Join(git, "hooks"))
		if !fi.IsDir() || err != nil {
			out = append(out, ".git/hooks points to somewhere else")
			entries = nil
		}
		for _, e := range entries {
			if !strings.HasSuffix(e.Name(), ".sample") {
				out = append(out, "git would run the hook "+strconv.Quote(e.Name()))
			}
		}
	}
	for _, f := range []string{"objects/info/alternates", "commondir"} {
		// Claude Code's sandbox leaves an empty alternates file in many
		// repositories. It points nowhere.
		if fi, err := os.Lstat(filepath.Join(git, f)); err == nil && !(fi.Mode().IsRegular() && fi.Size() == 0) {
			out = append(out, ".git/"+f+" makes git read another folder")
		}
	}
	for _, d := range []string{"objects", "refs"} {
		if fi, err := os.Lstat(filepath.Join(git, d)); err == nil && !fi.IsDir() {
			out = append(out, ".git/"+d+" points to somewhere else")
		}
	}
	for _, f := range []string{"config", "config.worktree"} {
		names, err := settings(filepath.Join(git, f))
		if err != nil && (f == "config" || !os.IsNotExist(err)) {
			out = append(out, ".git/"+f+" can't be read")
		}
		for _, n := range names {
			if !isHarmless(n) {
				out = append(out, ".git/"+f+" sets "+strconv.Quote(n)+", which might start a program")
			}
		}
	}
	return out
}

// settings returns the names of all settings in the git config file p, read by
// git itself: a reader of our own would disagree with it somewhere. Git is
// started outside the folder and told not to follow includes.
func settings(p string) ([]string, error) {
	fi, err := os.Lstat(p)
	if err != nil {
		return nil, err
	}
	if !fi.Mode().IsRegular() || fi.Size() > maxConfig {
		return nil, os.ErrInvalid
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "git", "config", "--file", p, "--no-includes", "--name-only", "-z", "--list")
	cmd.Dir = "/"
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "LC_ALL=C", "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null"}
	out, err := cmd.Output()
	if err != nil {
		return nil, err
	}
	return strings.FieldsFunc(string(out), func(r rune) bool { return r == 0 }), nil
}

// harmless settings only change what git shows or where it looks for branches.
// Everything else is refused: a list of the dangerous ones would miss some.
var harmless = map[string]string{
	"core":       "repositoryformatversion filemode bare logallrefupdates ignorecase precomposeunicode symlinks autocrlf safecrlf eol quotepath",
	"extensions": "objectformat refstorage worktreeconfig partialclone",
	"remote":     "url pushurl fetch push tagopt prune mirror promisor partialclonefilter gh-resolved",
	"branch":     "remote merge rebase pushremote description vscode-merge-base gh-merge-base",
	"user":       "name email",
	"init":       "defaultbranch",
	"pull":       "rebase ff",
	"push":       "default autosetupremote",
	"fetch":      "prune",
	"submodule":  "url active",
	"lfs":        "repositoryformatversion access",
}

func isHarmless(name string) bool {
	section, rest, _ := strings.Cut(name, ".")
	key := rest[strings.LastIndexByte(rest, '.')+1:]
	return slices.Contains(strings.Fields(harmless[section]), key)
}
