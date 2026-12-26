package scan

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"testing"
	"time"

	"github.com/abno525/abgen/internal/gitsafe"
)

// sh runs a shell script in dir with a git that has no settings of the owner's.
func sh(t *testing.T, dir, script string) {
	t.Helper()
	cmd := exec.Command("sh", "-ec", script)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1",
		"GIT_AUTHOR_NAME=a", "GIT_AUTHOR_EMAIL=a@example.com", "GIT_COMMITTER_NAME=a", "GIT_COMMITTER_EMAIL=a@example.com")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
}

// pushed makes a repo with one commit that is on its remote.
func pushed(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	sh(t, dir, `git init -q --bare remote.git
git init -q -b main work; cd work
echo one >a; git add a; git commit -qm one
git remote add origin ../remote.git; git push -q -u origin main`)
	return filepath.Join(dir, "work")
}

func TestReadGit(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	if g := ReadGit(ctx, t.TempDir()); !reflect.DeepEqual(g, Git{}) {
		t.Errorf("no repo: %+v", g)
	}

	fresh := t.TempDir()
	sh(t, fresh, "git init -q -b main; echo x >new")
	if g := ReadGit(ctx, fresh); !g.Repo || g.Err != "" || g.Branch != "main" || g.Dirty != 1 || !g.LastCommit.IsZero() {
		t.Errorf("no commits yet: %+v", g)
	}

	local := t.TempDir()
	sh(t, local, "git init -q -b main; echo x >a; git add a; git commit -qm x")
	if g := ReadGit(ctx, local); g.Remotes != 0 || g.Unpushed != 0 || g.LastCommit.IsZero() {
		t.Errorf("no remote: %+v", g)
	}

	dir := pushed(t)
	if g := ReadGit(ctx, dir); g.Err != "" || g.Remotes != 1 || g.Unpushed != 0 || g.Dirty != 0 || time.Since(g.LastCommit) > time.Hour {
		t.Errorf("pushed: %+v", g)
	}
	sh(t, dir, `echo 2 >>a; GIT_COMMITTER_DATE="2026-01-02T03:04:05Z" git commit -qam two
echo 3 >>a; git commit -qam three; echo x >"new file"`)
	g := ReadGit(ctx, dir)
	if g.Unpushed != 2 || g.Dirty != 1 || !g.OldestOut.Equal(time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)) {
		t.Errorf("two unpushed, one new: %+v", g)
	}
}

func TestLeftover(t *testing.T) {
	t.Parallel()
	dir := pushed(t)
	sh(t, dir, `git checkout -q -b merged; echo m >m; git add m; git commit -qm m
git checkout -q main; echo z >z; git add z; git commit -qm z; git cherry-pick merged >/dev/null; git push -q
git checkout -q -b left; echo l >l; git add l; GIT_COMMITTER_DATE="2026-01-02T03:04:05Z" git commit -qm l
git checkout -q main`)
	g := ReadGit(context.Background(), dir)
	if len(g.Leftover) != 1 || g.Unpushed != 0 {
		t.Fatalf("got %+v, want one leftover", g)
	}
	if b := g.Leftover[0]; b.Name != "left" || b.Commits != 1 || !b.Last.Equal(time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)) {
		t.Fatalf("got %+v", b)
	}
}

func TestUnsafeRepoRunsNothing(t *testing.T) {
	t.Parallel()
	dir := pushed(t)
	sh(t, dir, `printf '#!/bin/sh\ntouch "%s/ran"\n' "$PWD" >../x.sh; chmod +x ../x.sh; git config core.fsmonitor "$PWD/../x.sh"`)
	g := ReadGit(context.Background(), dir)
	if len(g.Unsafe) != 1 || !g.Repo {
		t.Errorf("got %+v", g)
	}
	if _, err := os.Stat(filepath.Join(dir, "ran")); err == nil {
		t.Error("git ran a program from the folder")
	}
}

// A folder can be a repository itself, without .git. Its settings aren't
// checked, so git must not fall back to it.
func TestFolderItselfIsNotUsed(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	sh(t, dir, `git init -q -b main; echo x >a; echo "* filter=x" >.gitattributes; git add .; git commit -qm x
mv .git/* .; printf '[core]\n\tbare = false\n' >.git/config; printf '#!/bin/sh\ntouch "%s/ran"\ncat\n' "$PWD" >x.sh; chmod +x x.sh
git --git-dir=. config filter.x.clean "$PWD/x.sh"; git --git-dir=. config core.worktree "$PWD"; echo y >>a`)
	g := ReadGit(context.Background(), dir)
	if _, err := os.Stat(filepath.Join(dir, "ran")); err == nil {
		t.Error("git ran a program from the folder")
	}
	if g.Err == "" {
		t.Errorf("got %+v, want an error", g)
	}
}

// In a partial clone git fetches what is missing when it needs it, which
// contacts the remote and writes in the folder.
func TestNothingIsFetched(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	sh(t, dir, `git init -q -b main src; cd src; git config uploadpack.allowFilter true
echo 1 >a; git add a; git commit -qm 1; echo 2 >a; git commit -qam 2; cd ..
git clone -q --filter=blob:none "file://$PWD/src" work`)
	r, _, err := gitsafe.Open(filepath.Join(dir, "work"))
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	if out, err := git(context.Background(), r, "cat-file", "-p", "HEAD~1:a"); err == nil {
		t.Errorf("fetched %q", out)
	}
}

func TestParentRepoIsNotUsed(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	sh(t, dir, "git init -q; mkdir inner")
	if g := ReadGit(context.Background(), filepath.Join(dir, "inner")); g.Repo {
		t.Fatalf("got %+v", g)
	}
}

func TestHead(t *testing.T) {
	t.Parallel()
	dir := pushed(t)
	sh(t, dir, "echo 2 >>a; git commit -qam 'It is \"two\" --now' -m 'and more'")
	if h := Head(t.Context(), dir); !regexp.MustCompile(`^[0-9a-f]{7,} It is "two" --now$`).MatchString(h) {
		t.Errorf("%q", h)
	}
	sh(t, dir, "printf '#!/bin/sh\n' >.git/hooks/post-commit")
	if h := Head(t.Context(), dir); h != "" {
		t.Errorf("git ran where it shouldn't: %q", h)
	}
	if h := Head(t.Context(), t.TempDir()); h != "" {
		t.Errorf("no repo: %q", h)
	}
}

func TestGitHubRepo(t *testing.T) {
	t.Parallel()
	dir := pushed(t)
	for _, c := range []struct{ do, want string }{
		{"true", ""}, // it is a folder
		{"git remote set-url origin git@github.com:ann/zeta.git", "ann/zeta"},
		{"git remote add other https://github.com/ann/other", "ann/zeta"},
		{"git remote rename origin mine", ""}, // which of the two?
		{"git remote remove mine", "ann/other"},
	} {
		sh(t, dir, c.do)
		if g := ReadGit(context.Background(), dir); g.GitHub != c.want || g.Err != "" {
			t.Errorf("after %s: %q %s", c.do, g.GitHub, g.Err)
		}
	}
}
