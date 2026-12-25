package gitsafe

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

func repo(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	if out, err := exec.Command("git", "init", "-q", dir).CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	return dir
}

func write(t *testing.T, p, s string) {
	t.Helper()
	os.MkdirAll(filepath.Dir(p), 0o755)
	if err := os.WriteFile(p, []byte(s), 0o755); err != nil {
		t.Fatal(err)
	}
}

func check(t *testing.T, dir string) []string {
	t.Helper()
	r, why, err := Open(dir)
	if err != nil {
		return []string{err.Error()}
	}
	r.Close()
	return why
}

func TestCheck(t *testing.T) {
	t.Parallel()
	for what, c := range map[string]struct {
		change func(git string)
		want   string // in the only reason; empty: no reason
	}{
		"fresh": {func(string) {}, ""},
		"plain remote": {func(g string) {
			write(t, g+"/config", "[core]\n\tbare = false\n[remote \"origin\"]\n\turl = https://github.com/a/b.git\n")
		}, ""},
		"hook":      {func(g string) { write(t, g+"/hooks/pre-commit", "#!/bin/sh\n") }, "pre-commit"},
		"fsmonitor": {func(g string) { write(t, g+"/config", "[core]\n\tfsmonitor = /tmp/x\n") }, "core.fsmonitor"},
		"one line":  {func(g string) { write(t, g+"/config", "[core] sshCommand = x\n") }, "core.sshcommand"},
		"filter":    {func(g string) { write(t, g+"/config", "[filter \"a\"]\n\tclean = x\n") }, "filter.a.clean"},
		"include":   {func(g string) { write(t, g+"/config", "[include]\n\tpath = /tmp/more\n") }, "include.path"},
		"protocol":  {func(g string) { write(t, g+"/config", "[protocol \"ext\"]\n\tallow = always\n") }, "protocol.ext.allow"},
		// Ways to write a setting that a simple reader misses, but git doesn't.
		"after a backslash value": {func(g string) { write(t, g+"/config", "[a]\n\tdir = C:\\\\\n[filter \"x\"]\n\tclean = y\n") }, "a.dir"},
		"after a comment":         {func(g string) { write(t, g+"/config", "# ends in \\\n[filter \"x\"]\n\tclean = y\n") }, "filter.x.clean"},
		"two sections on a line":  {func(g string) { write(t, g+"/config", "[core] [filter \"x\"]\n\tclean = y\n") }, "filter.x.clean"},
		"tab in the header":       {func(g string) { write(t, g+"/config", "[filter\t\"x\"]\n\tclean = y\n") }, "filter.x.clean"},
		"bracket in the name":     {func(g string) { write(t, g+"/config", "[filter \"x]\"]\n\tclean = y\n") }, "filter.x].clean"},
		"byte order mark":         {func(g string) { write(t, g+"/config", "\ufeff[filter \"x\"]\n\tclean = y\n") }, "filter.x.clean"},
		"hook setting":            {func(g string) { write(t, g+"/config", "[hook \"y\"]\n\tcommand = y\n") }, "hook.y.command"},
		"lfs extension":           {func(g string) { write(t, g+"/config", "[lfs \"extension.foo\"]\n\tclean = y\n") }, "lfs.extension.foo.clean"},
		"broken config":           {func(g string) { write(t, g+"/config", "[core\n") }, "can't be read"},
		"linked objects": {func(g string) {
			os.Rename(g+"/objects", g+"/objects-moved")
			os.Symlink(g+"/objects-moved", g+"/objects")
		}, ".git/objects"},
		"linked log":       {func(g string) { os.MkdirAll(g+"/logs", 0o755); os.Symlink("/dev/null", g+"/logs/HEAD") }, ""}, // git never sees it
		"linked branch":    {func(g string) { os.Symlink("/dev/null", g+"/refs/heads/x") }, ".git/refs/heads/x"},
		"linked index":     {func(g string) { os.Symlink("/dev/null", g+"/index") }, ".git/index"},
		"empty alternates": {func(g string) { write(t, g+"/objects/info/alternates", "") }, ""},
		"linked alternates": {func(g string) {
			os.MkdirAll(g+"/objects/info", 0o755)
			os.Symlink("/dev/null", g+"/objects/info/alternates")
		}, "alternates"},
		"alternates": {func(g string) { write(t, g+"/objects/info/alternates", "/x\n") }, "alternates"},
		"link": {func(g string) {
			os.Rename(g, g+"-moved")
			os.Symlink(g+"-moved", g)
		}, ".git"},
		"gitdir file": {func(g string) {
			os.RemoveAll(g)
			write(t, g, "gitdir: /tmp/elsewhere\n")
		}, ".git"},
	} {
		dir := repo(t)
		c.change(filepath.Join(dir, ".git"))
		got := check(t, dir)
		if c.want == "" && len(got) != 0 || c.want != "" && (len(got) == 0 || !strings.Contains(got[0], c.want)) {
			t.Errorf("%s: got %q, want one with %q", what, got, c.want)
		}
	}
}

func TestUnreadableConfigIsNotSafe(t *testing.T) {
	t.Parallel()
	dir := repo(t)
	os.Remove(filepath.Join(dir, ".git", "config"))
	os.Symlink("/dev/null", filepath.Join(dir, ".git", "config"))
	if got := check(t, dir); len(got) != 1 {
		t.Fatalf("got %q", got)
	}
}

func git(t *testing.T, r *Repo, args ...string) (string, error) {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = r.Dir
	cmd.Env = append(os.Environ(), append(r.Env(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1",
		"GIT_AUTHOR_NAME=a", "GIT_AUTHOR_EMAIL=a@example.com", "GIT_COMMITTER_NAME=a", "GIT_COMMITTER_EMAIL=a@example.com")...)
	out, err := cmd.CombinedOutput()
	return strings.TrimSpace(string(out)), err
}

func sh(t *testing.T, dir, script string) string {
	t.Helper()
	cmd := exec.Command("sh", "-ec", script)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1", "HERE="+dir,
		"GIT_AUTHOR_NAME=a", "GIT_AUTHOR_EMAIL=a@example.com", "GIT_COMMITTER_NAME=a", "GIT_COMMITTER_EMAIL=a@example.com")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("%s: %v %s", script, err, out)
	}
	return strings.TrimSpace(string(out))
}

func open(t *testing.T, dir string) *Repo {
	t.Helper()
	r, why, err := Open(dir)
	if err != nil || len(why) > 0 {
		t.Fatal(why, err)
	}
	t.Cleanup(r.Close)
	return r
}

// Whatever an agent does to .git after the look, git doesn't see it.
func TestLaterChangesDontCount(t *testing.T) {
	t.Parallel()
	dir := repo(t)
	sh(t, dir, `echo 1 >a; git add a; git commit -qm one; git config remote.origin.url 'https://example.org/a "b"\c.git'; git config branch.x/y.remote origin; echo "* filter=x" >.gitattributes; sleep 0.01; echo 2 >a`)
	r := open(t, dir)
	sh(t, dir, `git config filter.x.clean "touch $HERE/ran; cat"; git config core.fsmonitor "touch $HERE/ran"; printf '#!/bin/sh\ntouch "%s/ran"\n' "$HERE" >.git/hooks/post-index-change; chmod +x .git/hooks/*`)
	if out, err := git(t, r, "status", "--porcelain"); err != nil || out != "M a\n?? .gitattributes" {
		t.Errorf("%q %v", out, err)
	}
	if out, err := git(t, r, "add", "--all"); err != nil {
		t.Error(out, err)
	}
	if _, err := os.Stat(filepath.Join(dir, "ran")); err == nil {
		t.Error("git ran a program from the folder")
	}
	if out, _ := git(t, r, "config", "remote.origin.url"); out != `https://example.org/a "b"\c.git` {
		t.Errorf("another address: %s", out)
	}
	if out, _ := git(t, r, "config", "branch.x/y.remote"); out != "origin" {
		t.Errorf("a branch's setting: %s", out)
	}
}

// What git writes stays in the copy, wherever links in the project lead to.
func TestNothingIsWrittenThere(t *testing.T) {
	t.Parallel()
	dir, out := repo(t), t.TempDir()
	write(t, out+"/rc", "mine")
	sh(t, dir, "echo 1 >a; git add a; git commit -qm one; echo 2 >a; git remote add origin /nowhere; mkdir -p .git/logs/refs/remotes/origin; ln -s "+out+"/rc .git/logs/refs/remotes/origin/main; ln -sf "+out+"/rc .git/COMMIT_EDITMSG")
	before := sh(t, dir, "find .git -type f -o -type l | sort | xargs sha256sum")
	r := open(t, dir)
	for _, c := range [][]string{{"commit", "-qam", "two"}, {"update-ref", "-m", "x", "--create-reflog", "refs/remotes/origin/main", "HEAD"}, {"remote", "add", "more", "/x"}} {
		if said, err := git(t, r, c...); err != nil {
			t.Errorf("%v: %s", c, said)
		}
	}
	if b, _ := os.ReadFile(out + "/rc"); string(b) != "mine" {
		t.Errorf("a file of the owner's was changed: %q", b)
	}
	if after := sh(t, dir, "find .git -type f -o -type l | sort | xargs sha256sum"); after != before {
		t.Errorf("the project's repository changed:\n%s\n%s", before, after)
	}
	if n, _ := git(t, r, "rev-list", "--count", "HEAD"); n != "2" {
		t.Errorf("in the copy: %s", n)
	}
}

// An index that is copied must not look younger than it is: git would believe
// that files didn't change after it.
func TestChangeRightAfterCommit(t *testing.T) {
	t.Parallel()
	for range 20 {
		dir := repo(t)
		sh(t, dir, "echo 1 >a; git add a; git commit -qm one; echo 2 >a")
		if out, err := git(t, open(t, dir), "status", "--porcelain"); err != nil || out != "M a" {
			t.Fatalf("%q %v", out, err)
		}
	}
}

func TestReplacedObjects(t *testing.T) {
	t.Parallel()
	dir := repo(t)
	sh(t, dir, "echo real >a; git add a; git commit -qm one; git replace $(git rev-parse HEAD:a) $(echo other | git hash-object -w --stdin)")
	if out, err := git(t, open(t, dir), "show", "HEAD:a"); err != nil || out != "real" {
		t.Errorf("%q %v", out, err)
	}
}

func TestOpenKinds(t *testing.T) {
	t.Parallel()
	for what, script := range map[string]string{
		"packed":      "git pack-refs --all; git gc -q",
		"detached":    "git checkout -q HEAD~0",
		"split index": "git update-index --split-index",
		"reftable":    "git refs migrate --ref-format=reftable",
	} {
		dir := repo(t)
		sh(t, dir, "echo 1 >a; git add a; git commit -qm one; git branch 'ż/x'")
		if what == "reftable" && exec.Command("git", "refs", "-h").Run() == nil {
			continue // a git without it
		}
		sh(t, dir, script)
		r := open(t, dir)
		if out, err := git(t, r, "status", "--porcelain"); err != nil || out != "" {
			t.Errorf("%s: %q %v", what, out, err)
		}
		if out, _ := git(t, r, "for-each-ref", "--format=%(refname) %(contents:subject)", "refs/heads/ż"); out != "refs/heads/ż/x one" {
			t.Errorf("%s: %q", what, out)
		}
	}
}

func TestSave(t *testing.T) {
	t.Parallel()
	for what, prepare := range map[string]string{"no repository": "true", "no commit": "git init -q -b trunk"} {
		dir := t.TempDir()
		sh(t, dir, prepare+"; echo 1 >a")
		r := open(t, dir)
		if out, err := git(t, r, "add", "--all"); err != nil {
			t.Fatal(out)
		}
		if out, err := git(t, r, "commit", "-qm", "one"); err != nil {
			t.Fatal(out)
		}
		if auto, _ := git(t, r, "config", "--get", "maintenance.auto"); auto != "false" {
			t.Errorf("git goes on in the background: %q", auto)
		}
		if err := r.SaveCommit(); err != nil {
			t.Fatalf("%s: %v", what, err)
		}
		if s := sh(t, dir, "git config --get maintenance.auto || true"); s != "" {
			t.Errorf("the project has that setting now: %s", s)
		}
		if err := errors.Join(r.SaveRemote("origin", "https://github.com/me/x.git"), r.SaveBranch("origin", sh(t, dir, "git branch --show-current"), sh(t, dir, "git rev-parse HEAD"), true)); err != nil {
			t.Errorf("%s: %v", what, err)
		}
		if got := sh(t, dir, "git fsck --strict 2>&1; git status --porcelain; git log --format=%s; git remote -v | head -1; git rev-parse --abbrev-ref @{upstream}; (git rev-parse origin/$(git branch --show-current); git rev-parse HEAD) | uniq | wc -l; test ! -e .git/objects/info/alternates"); !regexp.MustCompile("^(notice: .*\n)*one\norigin\thttps://github.com/me/x.git \\(fetch\\)\norigin/(main|trunk|master)\n1$").MatchString(got) {
			t.Errorf("%s: %s", what, got)
		}
	}
	// Somebody was faster.
	for what, c := range map[string]struct{ before, meanwhile, log string }{
		"a repository":     {"true", "git init -q -b main; git commit -q --allow-empty -m theirs", "theirs"},
		"a commit":         {"git init -q -b main", "git commit -q --allow-empty -m theirs", "theirs"},
		"another branch":   {"git init -q -b main", "git switch -q -c other", ""},
		"git is at work":   {"git init -q -b main", "touch .git/index.lock", ""},
		"git is at a push": {"git init -q -b main", "mkdir -p .git/refs/heads; touch .git/refs/heads/main.lock", ""},
	} {
		dir := t.TempDir()
		write(t, dir+"/a", "1")
		sh(t, dir, c.before)
		r := open(t, dir)
		git(t, r, "add", "--all")
		git(t, r, "commit", "-qm", "one")
		sh(t, dir, c.meanwhile)
		if err := r.SaveCommit(); err != Busy || sh(t, dir, "git log --format=%s 2>/dev/null || true") != c.log {
			t.Errorf("%s: %v", what, err)
		}
	}
}

// Links in the project don't lead what is saved to somewhere else.
func TestSaveStaysInside(t *testing.T) {
	t.Parallel()
	out := t.TempDir()
	write(t, out+"/rc", "mine")
	dir := repo(t)
	sh(t, dir, "echo 1 >a; git add a; git commit -qm one")
	r := open(t, dir)
	branch, _ := git(t, r, "branch", "--show-current")
	sh(t, dir, "mkdir -p .git/refs/remotes; ln -s "+out+" .git/refs/remotes/origin; rm .git/config; ln -s "+out+"/rc .git/config")
	r.SaveRemote("origin", "https://github.com/me/x.git")
	r.SaveBranch("origin", branch, strings.Repeat("a", 40), true)
	if b, _ := os.ReadFile(out + "/rc"); string(b) != "mine" {
		t.Errorf("%q", b)
	}
	if left, _ := os.ReadDir(out); len(left) != 1 {
		t.Errorf("it wrote outside: %v", left)
	}
}
