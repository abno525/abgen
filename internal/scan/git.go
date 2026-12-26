package scan

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/abno525/abgen/internal/github"
	"github.com/abno525/abgen/internal/gitsafe"
)

const gitTimeout = 10 * time.Second // per command

// Git is what git says about one folder.
type Git struct {
	Repo       bool      `json:"repo"`
	Branch     string    `json:"branch,omitempty"`
	Remotes    int       `json:"remotes"`
	GitHub     string    `json:"github,omitempty"` // its repo there, as OWNER/NAME
	Dirty      int       `json:"dirty"`            // changed or new files
	Unpushed   int       `json:"unpushed"`         // commits on this branch that are on no remote
	OldestOut  time.Time `json:"oldestOut,omitzero"`
	LastCommit time.Time `json:"lastCommit,omitzero"`
	Leftover   []Branch  `json:"leftover,omitempty"`

	LeftoverErr string   `json:"leftoverError,omitempty"`
	Unsafe      []string `json:"unsafe,omitempty"` // why git wasn't run; the rest is empty then
	Err         string   `json:"error,omitempty"`
}

// Branch is a local branch with commits that are on no remote and not in the main
// branch. Commits that were squashed into one there still count: git can't tell.
type Branch struct {
	Name    string    `json:"name"`
	Commits int       `json:"commits"`
	Last    time.Time `json:"last"` // the newest commit
}

func git(ctx context.Context, r *gitsafe.Repo, args ...string) ([]string, error) {
	ctx, cancel := context.WithTimeout(ctx, gitTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, "git", append([]string{"-c", "core.fsmonitor=false", "-c", "core.hooksPath=/dev/null"}, args...)...)
	cmd.Dir = r.Dir
	cmd.Env = append(r.Env(), "PATH="+os.Getenv("PATH"), "HOME="+os.Getenv("HOME"), "LC_ALL=C", "GIT_CONFIG_NOSYSTEM=1",
		"GIT_TERMINAL_PROMPT=0", "GIT_OPTIONAL_LOCKS=0")
	cmd.WaitDelay = time.Second
	out, err := cmd.Output()
	if ctx.Err() == context.DeadlineExceeded {
		return nil, fmt.Errorf("git %s took too long", args[0])
	}
	if exit := (*exec.ExitError)(nil); errors.As(err, &exit) {
		first, _, _ := strings.Cut(strings.TrimSpace(string(exit.Stderr)), "\n")
		return nil, fmt.Errorf("git %s: %s", args[0], first)
	}
	if s := strings.TrimRight(string(out), "\n"); s != "" {
		return strings.Split(s, "\n"), err
	}
	return nil, err
}

// ReadGit reads the state of the repository in dir.
func ReadGit(ctx context.Context, dir string) Git {
	var g Git
	if _, err := os.Lstat(filepath.Join(dir, ".git")); err != nil {
		return g
	}
	g.Repo = true
	r, why, err := gitsafe.Open(dir)
	defer r.Close()
	if g.Unsafe = why; err == nil && len(why) == 0 {
		err = g.read(ctx, r)
	}
	if err != nil {
		g.Err = err.Error()
	}
	return g
}

// Head is the newest commit in dir, as its short number and its first line. It
// is empty if there is none, or if git can't be run there.
func Head(ctx context.Context, dir string) string {
	if _, err := os.Lstat(filepath.Join(dir, ".git")); err != nil {
		return ""
	}
	r, why, err := gitsafe.Open(dir)
	defer r.Close()
	if err != nil || len(why) > 0 {
		return ""
	}
	if l, err := git(ctx, r, "log", "-1", "--no-show-signature", "--format=%h %s"); err == nil && len(l) == 1 {
		return l[0]
	}
	return ""
}

func (g *Git) read(ctx context.Context, r *gitsafe.Repo) error {
	status, err := git(ctx, r, "status", "--porcelain=v2", "--branch", "--ignore-submodules=all")
	if err != nil {
		return err
	}
	commits := true
	for _, l := range status {
		switch {
		case l == "# branch.oid (initial)":
			commits = false
		case strings.HasPrefix(l, "# branch.head "):
			g.Branch = strings.TrimPrefix(l, "# branch.head ")
		case !strings.HasPrefix(l, "#"):
			g.Dirty++
		}
	}
	remotes, err := git(ctx, r, "remote")
	if err != nil {
		return err
	}
	g.Remotes = len(remotes)
	for _, name := range remotes {
		if name == "origin" || len(remotes) == 1 {
			if at, err := git(ctx, r, "config", "--get", "remote."+name+".url"); err == nil && len(at) == 1 {
				g.GitHub = github.Repo(at[0])
			}
		}
	}
	if !commits {
		return nil
	}
	last, err := git(ctx, r, "rev-list", "--timestamp", "-1", "HEAD")
	if err != nil {
		return err
	}
	g.LastCommit = oldest(last)
	if g.Remotes == 0 {
		return nil // everything is only here; a count says nothing more
	}
	out, err := git(ctx, r, "rev-list", "--timestamp", "HEAD", "--not", "--remotes")
	if err != nil {
		return err
	}
	g.Unpushed, g.OldestOut = len(out), oldest(out)
	if g.Leftover, err = leftover(ctx, r); err != nil {
		first, _, _ := strings.Cut(err.Error(), "\n")
		g.LeftoverErr = first // what is known about this branch still counts
	}
	return nil
}

// oldest reads lines of `rev-list --timestamp`.
func oldest(lines []string) (t time.Time) {
	for _, l := range lines {
		stamp, _, _ := strings.Cut(l, " ")
		if sec, err := strconv.ParseInt(stamp, 10, 64); err == nil {
			if c := time.Unix(sec, 0); t.IsZero() || c.Before(t) {
				t = c
			}
		}
	}
	return t
}

func leftover(ctx context.Context, r *gitsafe.Repo) ([]Branch, error) {
	any, err := git(ctx, r, "rev-list", "-1", "--branches", "--not", "--remotes", "HEAD")
	if err != nil || len(any) == 0 {
		return nil, err
	}
	base := "HEAD"
	for _, b := range []string{"origin/HEAD", "origin/main", "origin/master"} {
		if c, err := git(ctx, r, "rev-parse", "-q", "--verify", "refs/remotes/"+b+"^{commit}"); err == nil && len(c) == 1 {
			base = c[0]
			break
		}
	}
	refs, err := git(ctx, r, "for-each-ref", "--format=%(committerdate:unix) %(refname)", "refs/heads")
	if err != nil {
		return nil, err
	}
	counts, errs := make([]int, len(refs)), make([]error, len(refs))
	var wg sync.WaitGroup
	slots := make(chan struct{}, 4)
	for i, ref := range refs {
		wg.Go(func() {
			slots <- struct{}{}
			defer func() { <-slots }()
			_, ref, _ := strings.Cut(ref, " ")
			counts[i], errs[i] = missing(ctx, r, base, ref)
		})
	}
	wg.Wait()
	var found []Branch
	for i, ref := range refs {
		if counts[i] > 0 {
			at, ref, _ := strings.Cut(ref, " ")
			sec, _ := strconv.ParseInt(at, 10, 64)
			found = append(found, Branch{strings.TrimPrefix(ref, "refs/heads/"), counts[i], time.Unix(sec, 0)})
		}
	}
	return found, errors.Join(errs...)
}

// missing counts the commits of ref that exist only here and whose change isn't
// in base. `git cherry` compares the changes, so a commit that was picked or
// rebased into base doesn't count.
func missing(ctx context.Context, r *gitsafe.Repo, base, ref string) (int, error) {
	own, err := git(ctx, r, "rev-list", "--no-merges", ref, "--not", "--remotes", "HEAD")
	if err != nil || len(own) == 0 {
		return 0, err
	}
	local := map[string]bool{}
	for _, c := range own {
		local[c] = true
	}
	cherry, err := git(ctx, r, "cherry", base, ref)
	n := 0
	for _, l := range cherry {
		if c, ok := strings.CutPrefix(l, "+ "); ok && local[c] {
			n++
		}
	}
	return n, err
}
