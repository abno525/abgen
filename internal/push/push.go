// Package push brings projects to GitHub: it says first what would go there,
// and pushes exactly that. New repos are private, and nothing is ever forced.
package push

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/abno525/abgen/internal/catalog"
	"github.com/abno525/abgen/internal/gitsafe"
)

const (
	looking = time.Minute
	sending = 10 * time.Minute
	shown   = 50        // commits and files in a list
	largest = 100 << 20 // that GitHub takes, for one file
)

type Pusher struct {
	Root string // the folder with the projects
	Keys string // the folder with the owner's keys, none of which may go out

	mu    sync.Mutex // one push at a time
	ask   sync.Mutex
	login string // on GitHub
	asked time.Time
	allow string // the ways git may take, if not only to GitHub: for tests
}

// Look is what would go to GitHub.
type Look struct {
	ID       string   `json:"id"`                 // of just this
	Repo     string   `json:"repo"`               // as OWNER/NAME
	New      bool     `json:"new,omitempty"`      // it will be made, and be private
	Start    bool     `json:"start,omitempty"`    // git starts here, with a first commit
	Public   bool     `json:"public,omitempty"`   // everybody can read it
	Unknown  bool     `json:"unknown,omitempty"`  // it couldn't be asked who can
	Branches []Branch `json:"branches,omitempty"` // with commits that aren't there
	Files    []string `json:"files,omitempty"`    // of the first commit, the first ones
	Count    int      `json:"count,omitempty"`    // of all of them
	Ignore   []string `json:"ignore,omitempty"`   // lines that .gitignore gets
	Dirty    int      `json:"dirty,omitempty"`    // files with changes that aren't committed
	Loose    int      `json:"loose,omitempty"`    // commits that are on no branch
	Secrets  []string `json:"secrets,omitempty"`  // what looks like one

	remote string
	all    []string // the files of the first commit
}

type Branch struct {
	Name    string   `json:"name"`
	Current bool     `json:"current,omitempty"`
	Count   int      `json:"count"`
	Commits []string `json:"commits"` // the newest ones
	Tip     string   `json:"tip"`
	Behind  bool     `json:"behind,omitempty"` // GitHub has commits of it that aren't here
}

// Order is the owner's yes to a Look.
type Order struct {
	Seen     string   `json:"seen"`
	Branches []string `json:"branches"`
}

// Changed: what the owner saw isn't what is there now.
var Changed = errors.New("something has changed since you looked. Look again")

var (
	atGitHub = regexp.MustCompile(`^(?:https://github\.com/|git@github\.com:|ssh://git@github\.com/)([\w-][\w.-]*)/([\w.-]+?)(?:\.git)?/?$`)
	unfit    = regexp.MustCompile(`[^A-Za-z0-9._-]+`)
)

// ignored is what no repo should have.
var ignored = []string{".dev.vars", ".dev.vars.*", ".env", ".env.*", "node_modules/", ".wrangler/", ".claude/", ".venv/", "__pycache__/", ".DS_Store"}

func (p *Pusher) open(name string) (*gitsafe.Repo, error) {
	dir := filepath.Join(p.Root, name)
	if fi, err := os.Lstat(dir); !catalog.ValidName(name) || err != nil || !fi.IsDir() {
		return nil, fmt.Errorf("there is no folder %s", name)
	}
	r, why, err := gitsafe.Open(dir)
	if len(why) > 0 {
		return nil, fmt.Errorf("git isn't run in %s: %s", name, why[0])
	}
	return r, err
}

// Look says what a push would do. It changes nothing.
func (p *Pusher) Look(ctx context.Context, name string) (Look, error) {
	r, err := p.open(name)
	if err != nil {
		return Look{}, err
	}
	defer r.Close()
	return p.lookAt(ctx, r, name)
}

func (p *Pusher) lookAt(ctx context.Context, r *gitsafe.Repo, name string) (Look, error) {
	ctx, cancel := context.WithTimeout(ctx, looking)
	defer cancel()
	l, err := p.look(ctx, r, name)
	if err != nil {
		return l, err
	}
	same := l
	same.Dirty = 0 // an agent that goes on working changes nothing about the commits
	b, _ := json.Marshal([]any{same, l.remote, l.all})
	l.ID = fmt.Sprintf("%x", sha256.Sum256(b))[:16]
	return l, nil
}

func (p *Pusher) look(ctx context.Context, r *gitsafe.Repo, name string) (l Look, err error) {
	if _, err := p.git(ctx, r, "rev-parse", "--quiet", "--verify", "HEAD^{commit}"); err != nil {
		l.Start = true
	}
	remotes, err := p.lines(ctx, r, "remote")
	if err != nil {
		return l, err
	}
	switch {
	case len(remotes) == 0:
		l.New, l.remote = true, "origin"
		if l.Repo, err = p.free(ctx, name); err != nil {
			return l, err
		}
	case len(remotes) == 1 || slices.Contains(remotes, "origin"):
		l.remote = "origin"
		if len(remotes) == 1 {
			l.remote = remotes[0]
		}
		if l.Repo, err = p.repo(ctx, r, l.remote); err != nil {
			return l, err
		}
		l.Public, l.Unknown, err = p.visible(ctx, l.Repo)
		if err != nil {
			return l, err
		}
	default:
		return l, fmt.Errorf("it has the remotes %s, and none is called origin. Push it in a terminal", strings.Join(remotes, ", "))
	}
	c := &checker{values: values(p.Keys, r.Dir)}
	if l.Start {
		err = p.first(ctx, r, &l, c)
	} else {
		err = p.outgoing(ctx, r, &l, c)
	}
	l.Secrets = c.list()
	return l, err
}

// repo finds which one at GitHub a remote is. Settings that would send the
// commits elsewhere too are refused.
func (p *Pusher) repo(ctx context.Context, r *gitsafe.Repo, remote string) (string, error) {
	urls, err := p.lines(ctx, r, "config", "--get-all", "remote."+remote+".url")
	if err != nil || len(urls) != 1 {
		return "", fmt.Errorf("its remote %s has %d addresses. Push it in a terminal", remote, len(urls))
	}
	for _, s := range []string{"pushurl", "mirror"} {
		if v, _ := p.lines(ctx, r, "config", "--get-all", "remote."+remote+"."+s); len(v) > 0 {
			return "", fmt.Errorf("its remote %s has the setting %s. Push it in a terminal", remote, s)
		}
	}
	m := atGitHub.FindStringSubmatch(urls[0])
	if m == nil {
		return "", errors.New("its remote isn't at GitHub. Push it in a terminal")
	}
	return m[1] + "/" + m[2], nil
}

func (p *Pusher) visible(ctx context.Context, repo string) (public, unknown bool, err error) {
	out, err := run(ctx, "gh", "api", "repos/"+repo, "--jq", ".visibility")
	if err != nil && strings.Contains(err.Error(), "HTTP 404") {
		return false, false, fmt.Errorf("GitHub has no repo %s, or doesn't show it to you", repo)
	}
	return out == "public", err != nil || out == "", nil
}

// free is the name of a repo that isn't there yet.
func (p *Pusher) free(ctx context.Context, name string) (string, error) {
	who, err := p.user(ctx)
	if err != nil {
		return "", err
	}
	fit := strings.Trim(unfit.ReplaceAllString(name, "-"), "-.")
	if fit == "" {
		return "", fmt.Errorf("GitHub takes only the letters a to z, digits, dashes and dots, and %s has none of them. Make a private repo there yourself, and connect it in a terminal: git remote add origin https://github.com/%s/NAME.git", name, who)
	}
	repo := who + "/" + fit
	_, err = run(ctx, "gh", "api", "repos/"+repo, "--jq", ".name")
	switch {
	case err == nil:
		return "", fmt.Errorf("GitHub already has a repo %s. If it belongs to this project, connect them in a terminal: git remote add origin https://github.com/%s.git", repo, repo)
	case !strings.Contains(err.Error(), "HTTP 404"):
		return "", fmt.Errorf("GitHub can't be asked: %w", err)
	}
	return repo, nil
}

func (p *Pusher) user(ctx context.Context) (string, error) {
	p.ask.Lock()
	defer p.ask.Unlock()
	if p.login == "" || time.Since(p.asked) > time.Minute { // it can change while abgen runs
		who, err := run(ctx, "gh", "api", "user", "--jq", ".login")
		if err != nil {
			return "", fmt.Errorf("GitHub can't be asked: %w", err)
		}
		p.login, p.asked = who, time.Now()
	}
	return p.login, nil
}

// outgoing finds the commits that aren't on the remote. The remote itself is
// asked: what git remembers here may be about another repo or a time before.
func (p *Pusher) outgoing(ctx context.Context, r *gitsafe.Repo, l *Look, c *checker) error {
	current, _ := p.lines(ctx, r, "symbolic-ref", "--quiet", "HEAD") // none if a commit is checked out
	refs, err := p.lines(ctx, r, "for-each-ref", "--format=%(objectname) %(refname)", "refs/heads")
	if err != nil {
		return err
	}
	there, known := map[string]string{}, []string{"--not"}
	if !l.New {
		heads, err := p.lines(ctx, r, "ls-remote", "--heads", l.remote)
		if err != nil {
			return fmt.Errorf("GitHub can't be asked what is there already: %w", err)
		}
		// What isn't here is fetched, but no branch moves. If that fails, more commits
		// than necessary are shown and checked.
		here := []string{"rev-list", "--no-walk=unsorted", "--ignore-missing"}
		get := []string{"fetch", "--quiet", "--no-tags", "--no-write-fetch-head", "--no-auto-maintenance", "--no-recurse-submodules", "--refmap=", l.remote}
		least := len(get)
		for _, h := range heads {
			tip, ref, _ := strings.Cut(h, "\t")
			there[ref], here = tip, append(here, tip)
			if _, err := p.git(ctx, r, "cat-file", "-e", tip+"^{commit}"); err != nil {
				get = append(get, ref)
			}
		}
		if len(get) > least {
			p.git(ctx, r, get...)
		}
		if all, err := p.lines(ctx, r, here...); err == nil { // it fails if there is none
			known = append(known, all...)
		}
	}
	log := []string{"log", "--no-show-signature", "--no-color"}
	var tips []string
	for _, at := range refs {
		tip, ref, _ := strings.Cut(at, " ")
		n, err := p.lines(ctx, r, append([]string{"rev-list", "--count", tip}, known...)...)
		if err != nil {
			return err
		}
		b := Branch{Name: strings.TrimPrefix(ref, "refs/heads/"), Current: slices.Contains(current, ref), Tip: tip}
		if b.Count, _ = strconv.Atoi(strings.Join(n, "")); b.Count == 0 {
			continue
		}
		if at := there[ref]; at != "" {
			_, err := p.git(ctx, r, "merge-base", "--is-ancestor", at, tip)
			b.Behind = err != nil
		}
		if b.Commits, err = p.lines(ctx, r, append(append(log, "--format=%h %s", "-"+strconv.Itoa(shown), tip), known...)...); err != nil {
			return err
		}
		if l.Branches = append(l.Branches, b); !b.Behind { // that one can't be pushed
			tips = append(tips, tip)
		}
	}
	slices.SortStableFunc(l.Branches, func(a, b Branch) int { return cmp.Compare(order(b), order(a)) })
	changed, err := p.lines(ctx, r, "status", "--porcelain", "--ignore-submodules=all")
	if err != nil {
		return err
	}
	l.Dirty = len(changed)
	if len(current) == 0 {
		n, err := p.git(ctx, r, append([]string{"rev-list", "--count", "HEAD", "--not", "--branches"}, known[1:]...)...)
		if err != nil {
			return err
		}
		l.Loose, _ = strconv.Atoi(n)
	}
	if len(tips) == 0 {
		return nil
	}
	// The messages are indented, so that no line of theirs looks like a part of a diff.
	patch := append(append(log, "--format=commit %h%n%w(0,1,1)%B", "--diff-merges=first-parent"), diffs...)
	return p.check(ctx, r, c, append(append(patch, tips...), known...)...)
}

// diffs has every added line in it, whatever the project's settings say.
var diffs = []string{"--patch", "--text", "--unified=0", "--no-renames", "--no-ext-diff", "--no-textconv", "--src-prefix=a/", "--dst-prefix=b/"}

// check reads what git says with these arguments, and looks for secrets.
func (p *Pusher) check(ctx context.Context, r *gitsafe.Repo, c *checker, args ...string) error {
	cmd := p.command(ctx, r, args...)
	out, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	read := c.diffs(out)
	io.Copy(io.Discard, out)
	if err := cmp.Or(cmd.Wait(), read); err != nil {
		if ctx.Err() != nil {
			return errors.New("it took too long to check the commits for secrets. Push them in a terminal")
		}
		return fmt.Errorf("the commits can't be checked for secrets: %w", err)
	}
	return nil
}

func order(b Branch) int {
	if b.Current {
		return 1
	}
	return 0
}

// first finds the files for the first commit.
func (p *Pusher) first(ctx context.Context, r *gitsafe.Repo, l *Look, c *checker) error {
	root, err := os.OpenRoot(r.Dir)
	if err != nil {
		return err
	}
	defer root.Close()
	have, err := root.ReadFile(".gitignore")
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	lines := strings.Fields(string(have))
	for _, i := range ignored {
		if !slices.Contains(lines, i) && !slices.Contains(lines, "/"+i) {
			l.Ignore = append(l.Ignore, i)
		}
	}
	// The new lines count here as they will at the top of .gitignore: anything else
	// there comes first.
	more, err := os.CreateTemp("", "abgen-ignore-")
	if err != nil {
		return err
	}
	defer os.Remove(more.Name())
	_, err = more.WriteString(strings.Join(l.Ignore, "\n") + "\n")
	if err := errors.Join(err, more.Close()); err != nil {
		return err
	}
	// Git would look into a repository that is a part of this one, with its settings.
	staged, err := p.git(ctx, r, "ls-files", "-z", "--stage")
	if err != nil {
		return err
	}
	if f := inner(staged); f != "" {
		return fmt.Errorf("%s is a repository of its own, and git has it as a part of this one. Take it out in a terminal: git rm --cached %s", f, f)
	}
	out, err := output(ctx, p.command(ctx, r, "ls-files", "-z", "--others", "--cached", "--exclude-standard", "--exclude-from="+more.Name()))
	if err != nil {
		return err
	}
	for f := range strings.SplitSeq(strings.TrimRight(out, "\x00"), "\x00") {
		if f == "" {
			continue
		}
		if strings.HasSuffix(f, "/") {
			return fmt.Errorf("%s is a repository of its own. Move it, or put it in .gitignore", f)
		}
		fi, err := root.Lstat(f)
		if err != nil {
			continue // it is gone by now
		}
		if fi.Size() > largest {
			return fmt.Errorf("%s has more than 100 MB, which GitHub doesn't take. Put it in .gitignore", f)
		}
		l.all = append(l.all, f)
		c.name(f, "")
		if fi.Mode().IsRegular() {
			if in, err := root.Open(f); err == nil {
				err = each(in, func(b []byte, _ bool) { c.text(f, b, "") })
				in.Close()
				if err != nil {
					return err
				}
			}
		}
	}
	if len(l.all) == 0 {
		return errors.New("there is nothing to commit yet")
	}
	slices.Sort(l.all)
	l.Count, l.Files = len(l.all), l.all[:min(shown, len(l.all))]
	return nil
}

// inner names a repository in the output of "ls-files --stage" or "ls-tree".
func inner(files string) string {
	for f := range strings.SplitSeq(files, "\x00") {
		if what, name, _ := strings.Cut(f, "\t"); strings.HasPrefix(what, "160000 ") {
			return name
		}
	}
	return ""
}

// Push does what the owner saw and said yes to. It returns the repo's address.
func (p *Pusher) Push(ctx context.Context, name string, o Order) (string, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	r, err := p.open(name) // from here on, it stays as it is now
	if err != nil {
		return "", err
	}
	defer r.Close()
	l, err := p.lookAt(ctx, r, name)
	if err != nil {
		return "", err
	}
	if l.ID != o.Seen {
		return "", Changed
	}
	ctx, cancel := context.WithTimeout(ctx, sending)
	defer cancel()
	branches := slices.DeleteFunc(slices.Clone(l.Branches), func(b Branch) bool { return b.Behind || !slices.Contains(o.Branches, b.Name) })
	if l.Start {
		b, err := p.start(ctx, r, l)
		if err != nil {
			return "", err
		}
		branches = []Branch{b}
	}
	if len(branches) == 0 {
		return "", errors.New("choose what to push")
	}
	address := "https://github.com/" + l.Repo
	if l.New {
		if _, err := run(ctx, "gh", "repo", "create", l.Repo, "--private"); err != nil {
			return "", fmt.Errorf("GitHub made no repo: %w", err)
		}
		if _, err := p.git(ctx, r, "remote", "add", l.remote, address+".git"); err != nil {
			return "", err
		}
		if err := r.SaveRemote(l.remote, address+".git"); err != nil {
			return "", fmt.Errorf("GitHub has the repo %s now, but the project can't note that: %w", l.Repo, err)
		}
	}
	// By number: what an agent commits from now on hasn't been checked.
	args := []string{"push", "--no-verify", "--no-follow-tags", "--recurse-submodules=no", l.remote}
	for _, b := range branches {
		args = append(args, b.Tip+":refs/heads/"+b.Name)
	}
	if _, err := p.git(ctx, r, args...); err != nil {
		if s := err.Error(); strings.Contains(s, "fetch first") || strings.Contains(s, "non-fast-forward") {
			return "", errors.New("GitHub has commits that aren't here. Get them first: run \"git pull\" for the project in a terminal on this PC")
		}
		return "", fmt.Errorf("the push failed: %w", err)
	}
	for _, b := range branches { // so that the project knows, too
		if at, _ := p.git(ctx, r, "rev-parse", "--quiet", "--verify", "refs/remotes/"+l.remote+"/"+b.Name); at == b.Tip {
			up, _ := p.git(ctx, r, "config", "--get", "branch."+b.Name+".merge")
			r.SaveBranch(l.remote, b.Name, b.Tip, up == "")
		}
	}
	return address, nil
}

// start makes the first commit.
func (p *Pusher) start(ctx context.Context, r *gitsafe.Repo, l Look) (Branch, error) {
	var b Branch
	if len(l.Ignore) > 0 {
		root, err := os.OpenRoot(r.Dir)
		if err != nil {
			return b, err
		}
		defer root.Close()
		have, err := root.ReadFile(".gitignore")
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return b, err
		}
		lines := strings.Join(l.Ignore, "\n") + "\n"
		if len(have) > 0 {
			lines += "\n"
		}
		if err := root.WriteFile(".gitignore", append([]byte(lines), have...), 0o644); err != nil {
			return b, err
		}
	}
	if _, err := p.git(ctx, r, "add", "--all"); err != nil {
		return b, fmt.Errorf("the first commit failed: %w", err)
	}
	tree, err := p.git(ctx, r, "write-tree")
	if err != nil {
		return b, err
	}
	if err := p.asSeen(ctx, r, tree, l); err != nil {
		return b, err
	}
	if _, err := p.git(ctx, r, "commit", "--quiet", "--no-verify", "--message=First commit"); err != nil {
		return b, fmt.Errorf("the first commit failed: %w", err)
	}
	if now, err := p.git(ctx, r, "rev-parse", "HEAD^{tree}"); err != nil || now != tree {
		return b, cmp.Or(err, Changed)
	}
	ref, err := p.git(ctx, r, "symbolic-ref", "HEAD")
	if err != nil {
		return b, err
	}
	b.Name = strings.TrimPrefix(ref, "refs/heads/")
	if b.Tip, err = p.git(ctx, r, "rev-parse", "HEAD"); err != nil {
		return b, err
	}
	if err := r.SaveCommit(); errors.Is(err, gitsafe.Busy) {
		return b, Changed
	} else if err != nil {
		return b, fmt.Errorf("the first commit failed: %w", err)
	}
	return b, nil
}

// asSeen checks that a commit would hold the files that the owner saw, and no
// secret that they didn't. An agent may have worked on since then.
func (p *Pusher) asSeen(ctx context.Context, r *gitsafe.Repo, tree string, l Look) error {
	out, err := p.git(ctx, r, "ls-tree", "-r", "-z", tree)
	if err != nil {
		return err
	}
	if inner(out) != "" {
		return Changed
	}
	for f := range strings.SplitSeq(strings.TrimRight(out, "\x00"), "\x00") {
		_, f, _ := strings.Cut(f, "\t")
		if _, seen := slices.BinarySearch(l.all, f); !seen && (f != ".gitignore" || len(l.Ignore) == 0) {
			return Changed
		}
	}
	empty, err := p.git(ctx, r, "hash-object", "-t", "tree", "/dev/null")
	if err != nil {
		return err
	}
	c := &checker{values: values(p.Keys, r.Dir)}
	if err := p.check(ctx, r, c, append(append([]string{"diff-tree", "-r"}, diffs...), empty, tree)...); err != nil {
		return err
	}
	for _, s := range c.list() {
		if !slices.Contains(l.Secrets, s) {
			return Changed
		}
	}
	return nil
}

// command is git for a project, with nothing from there that starts a program. It logs
// in at GitHub as gh does.
func (p *Pusher) command(ctx context.Context, r *gitsafe.Repo, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, "git", append([]string{"-c", "core.fsmonitor=false", "-c", "core.hooksPath=/dev/null", "-c", "core.quotePath=false",
		"-c", "maintenance.auto=false", "-c", "gc.auto=0", "-c", "credential.https://github.com.helper=", "-c", "credential.https://github.com.helper=!gh auth git-credential"}, args...)...)
	cmd.Dir, cmd.WaitDelay = r.Dir, time.Second
	cmd.Env = append(append(environ(), r.Env()...), "GIT_ALLOW_PROTOCOL="+cmp.Or(p.allow, "https:ssh"), "GIT_SSH_COMMAND=ssh -o BatchMode=yes")
	return cmd
}

func environ() []string {
	return append(os.Environ(), "GIT_TERMINAL_PROMPT=0", "GH_PROMPT_DISABLED=1", "NO_COLOR=1", "LC_ALL=C.UTF-8", "GIT_CONFIG_NOSYSTEM=1")
}

func (p *Pusher) git(ctx context.Context, r *gitsafe.Repo, args ...string) (string, error) {
	out, err := output(ctx, p.command(ctx, r, args...))
	return strings.TrimSpace(out), err
}

func (p *Pusher) lines(ctx context.Context, r *gitsafe.Repo, args ...string) ([]string, error) {
	out, err := p.git(ctx, r, args...)
	if out == "" {
		return nil, err
	}
	return strings.Split(out, "\n"), err
}

func run(ctx context.Context, name string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.WaitDelay, cmd.Env = time.Second, environ()
	out, err := output(ctx, cmd)
	return strings.TrimSpace(out), err
}

// output runs a command. An error holds what it said, without the hints.
func output(ctx context.Context, cmd *exec.Cmd) (string, error) {
	var out, errs bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errs
	err := cmd.Run()
	if err == nil {
		return out.String(), nil
	}
	if ctx.Err() != nil {
		return "", errors.New("no answer in time")
	}
	var said []string
	for l := range strings.Lines(errs.String()) {
		if l = strings.TrimSpace(l); l != "" && !strings.HasPrefix(l, "hint:") && !strings.HasPrefix(l, "To ") {
			said = append(said, l)
		}
	}
	return "", errors.New(cmp.Or(strings.Join(said[:min(4, len(said))], " "), err.Error()))
}
