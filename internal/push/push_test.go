package push

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const gh = `#!/bin/sh
echo "$*" >>"$BENCH/log"
[ -e "$BENCH/offline" ] && { echo "error connecting to api.github.com" >&2; exit 1; }
case "$1 $2" in
  "api user") echo me ;;
  "api repos/"*) [ -d "$BENCH/hub/${2#repos/}.git" ] || { echo "gh: Not Found (HTTP 404)" >&2; exit 1; }
    cat "$BENCH/hub/${2#repos/}.git/visibility" ;;
  "repo create") [ ! -e "$BENCH/race" ] || sh "$BENCH/race" >/dev/null
    mkdir -p "$BENCH/hub/$3.git" && git init -q -b main --bare "$BENCH/hub/$3.git" && echo private >"$BENCH/hub/$3.git/visibility"; echo "https://github.com/$3" ;;
esac
`

type bench struct {
	*Pusher
	dir string
}

// setup has a stand-in for GitHub in a folder, and git without the owner's settings.
func setup(t *testing.T) bench {
	t.Helper()
	b := bench{&Pusher{Root: t.TempDir(), Keys: t.TempDir(), allow: "file"}, t.TempDir()}
	b.put(t, b.dir, map[string]string{"gh": gh, "gitconfig": fmt.Sprintf("[user]\n\tname = T\n\temail = t@example.com\n[url \"file://%s/hub/\"]\n\tinsteadOf = https://github.com/\n[commit]\n\tgpgsign = false\n", b.dir)})
	for k, v := range map[string]string{"PATH": b.dir + ":" + os.Getenv("PATH"), "BENCH": b.dir, "GIT_CONFIG_GLOBAL": filepath.Join(b.dir, "gitconfig"), "GIT_CONFIG_NOSYSTEM": "1"} {
		t.Setenv(k, v)
	}
	return b
}

func (bench) put(t *testing.T, dir string, files map[string]string) {
	t.Helper()
	for name, s := range files {
		p := filepath.Join(dir, name)
		if err := errors.Join(os.MkdirAll(filepath.Dir(p), 0o755), os.WriteFile(p, []byte(s), 0o755)); err != nil {
			t.Fatal(err)
		}
	}
}

func (b bench) sh(t *testing.T, script string) string {
	t.Helper()
	cmd := exec.Command("sh", "-ec", script)
	cmd.Dir = b.Root
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("%s: %v %s", script, err, out)
	}
	return strings.TrimSpace(string(out))
}

// shop is a project with one commit at GitHub.
func (b bench) shop(t *testing.T) {
	b.sh(t, `git init -q -b main shop; cd shop; echo 1 >a; git add a; git commit -qm one
gh repo create me/shop --private; git remote add origin https://github.com/me/shop.git; git push -q -u origin main`)
}

func (b bench) hub(t *testing.T, repo, args string) string {
	return b.sh(t, "git --git-dir="+b.dir+"/hub/me/"+repo+".git "+args)
}

func names(l Look) string {
	var out []string
	for _, b := range l.Branches {
		s := fmt.Sprintf("%s:%d", b.Name, b.Count)
		if b.Current {
			s += "*"
		}
		out = append(out, s)
	}
	return strings.Join(out, " ")
}

func TestPush(t *testing.T) {
	b, ctx := setup(t), context.Background()
	b.shop(t)
	l, err := b.Look(ctx, "shop")
	if err != nil || l.Repo != "me/shop" || l.New || l.Start || l.Public || l.Unknown || len(l.Branches) != 0 || l.Dirty != 0 {
		t.Fatalf("nothing to push: %+v %v", l, err)
	}
	if _, err := b.Push(ctx, "shop", Order{Seen: l.ID, Branches: []string{"main"}}); err == nil {
		t.Error("pushed nothing, without a word")
	}
	b.sh(t, `cd shop; echo 2 >a; git commit -qam two; echo 3 >a; git commit -qam "three & <b>"
git branch old HEAD~1; git switch -qc idea; echo x >b; git add b; git commit -qm four; git switch -q main; git tag v1; echo new >c`)
	l, err = b.Look(ctx, "shop")
	if err != nil || names(l) != "main:2* idea:3 old:1" || !strings.HasSuffix(l.Branches[0].Commits[0], " three & <b>") || l.Dirty != 1 || len(l.Secrets) > 0 {
		t.Fatalf("%s %+v %v", names(l), l, err)
	}
	b.sh(t, "cd shop; echo newer >d")
	address, err := b.Push(ctx, "shop", Order{Seen: l.ID, Branches: []string{"main", "nothing"}})
	if err != nil || address != "https://github.com/me/shop" {
		t.Fatal(address, err)
	}
	if got := b.hub(t, "shop", "for-each-ref --format='%(refname) %(contents:subject)'"); got != "refs/heads/main three & <b>" {
		t.Errorf("at GitHub: %s", got)
	}
	if l, _ = b.Look(ctx, "shop"); names(l) != "idea:1" {
		t.Errorf("afterwards: %s", names(l))
	}

	// Commits that came after the look aren't pushed.
	b.sh(t, "cd shop; git commit -qam x --allow-empty")
	if _, err := b.Push(ctx, "shop", Order{Seen: l.ID, Branches: []string{"idea", "main"}}); err != Changed {
		t.Errorf("not what was seen: %v", err)
	}

	// Another remote has them all, but origin doesn't.
	b.sh(t, "git init -q --bare spare.git; cd shop; git remote add spare ../spare.git; git push -q spare main idea; git fetch -q spare")
	if l, _ := b.Look(ctx, "shop"); names(l) != "main:1* idea:1" {
		t.Errorf("with another remote: %s", names(l))
	}
	b.sh(t, "cd shop; git remote remove spare; rm -f .git/FETCH_HEAD")

	// Somebody else pushed.
	b.sh(t, `git clone -q https://github.com/me/shop.git other; cd other; echo 9 >z; git add z; git commit -qm theirs; git push -q`)
	if got := b.hub(t, "shop", "log -1 --format=%s main"); got != "theirs" {
		t.Fatalf("the test itself is wrong: %s", got)
	}
	l, _ = b.Look(ctx, "shop")
	if refs := b.sh(t, "cd shop; git for-each-ref --format='%(refname) %(contents:subject)' refs/remotes; ls .git"); !strings.Contains(refs, "refs/remotes/origin/main three") || strings.Contains(refs, "FETCH_HEAD") {
		t.Errorf("looking moved something: %s", refs)
	}
	if names(l) != "main:1* idea:1" || !l.Branches[0].Behind || l.Branches[1].Behind {
		t.Errorf("behind: %+v", l.Branches)
	}
	if _, err := b.Push(ctx, "shop", Order{Seen: l.ID, Branches: []string{"main"}}); err == nil {
		t.Error("behind, and pushed")
	}
	b.sh(t, "cd shop; git reset -q --hard origin/main; git branch -qD old idea") // behind, but with nothing new
	if l, err = b.Look(ctx, "shop"); err != nil || len(l.Branches) != 0 {
		t.Errorf("only behind: %+v %v", l, err)
	}
	if got := b.hub(t, "shop", "log -1 --format=%s main"); got != "theirs" {
		t.Errorf("their commit is gone: %s", got)
	}
}

func TestLookRefuses(t *testing.T) {
	b, ctx := setup(t), context.Background()
	for what, c := range map[string]struct{ script, says string }{
		"another host":        {"git remote set-url origin https://git.example.org/me/shop.git", "isn't at GitHub"},
		"looks like GitHub":   {"git remote set-url origin https://github.com.example.org/me/shop.git", "isn't at GitHub"},
		"with a login":        {"git remote set-url origin https://me:pw@github.com/me/shop.git", "isn't at GitHub"},
		"a program":           {"git remote set-url origin 'ext::sh -c x'", "isn't at GitHub"},
		"two addresses":       {"git remote set-url --add origin https://example.org/x.git", "2 addresses"},
		"pushes elsewhere":    {"git remote set-url --push origin https://example.org/x.git", "pushurl"},
		"mirror":              {"git config remote.origin.mirror true", "mirror"},
		"a hook":              {"printf '#!/bin/sh\\ntouch ../ran\\n' >.git/hooks/pre-push; chmod +x .git/hooks/pre-push", "hook"},
		"two others":          {"git remote rename origin a; git remote add b https://github.com/me/b.git", "none is called origin"},
		"it isn't there":      {"git remote set-url origin https://github.com/me/gone.git", "no repo me/gone"},
		"no longer a project": {"cd ..; mv shop moved", "no folder"},
	} {
		b.sh(t, "rm -rf shop moved ../*/hub")
		os.RemoveAll(filepath.Join(b.dir, "hub"))
		b.shop(t)
		b.sh(t, "cd shop; "+c.script)
		if l, err := b.Look(ctx, "shop"); err == nil || !strings.Contains(err.Error(), c.says) || strings.Contains(err.Error(), "pw") {
			t.Errorf("%s: %+v %v", what, l, err)
		}
	}
	if _, err := os.Stat(filepath.Join(b.Root, "ran")); err == nil {
		t.Error("a hook ran")
	}
	if _, err := b.Look(ctx, "../x"); err == nil {
		t.Error("outside the projects")
	}
}

func TestWhoCanRead(t *testing.T) {
	b, ctx := setup(t), context.Background()
	b.shop(t)
	os.WriteFile(filepath.Join(b.dir, "hub/me/shop.git/visibility"), []byte("public\n"), 0o644)
	if l, err := b.Look(ctx, "shop"); err != nil || !l.Public {
		t.Errorf("%+v %v", l, err)
	}
	b.put(t, b.dir, map[string]string{"offline": ""})
	if l, err := b.Look(ctx, "shop"); err != nil || l.Public || !l.Unknown {
		t.Errorf("not asked: %+v %v", l, err)
	}
}

func TestBackUp(t *testing.T) {
	b, ctx := setup(t), context.Background()
	b.sh(t, `git init -q -b trunk "my shop"; cd "my shop"; echo 1 >a; git add a; git commit -qm one; git branch same; git switch -qc more; echo 2 >a; git commit -qam two; git switch -q trunk`)
	l, err := b.Look(ctx, "my shop")
	if err != nil || !l.New || l.Start || l.Repo != "me/my-shop" || names(l) != "trunk:1* more:2 same:1" {
		t.Fatalf("%s %+v %v", names(l), l, err)
	}
	if _, err := b.Push(ctx, "my shop", Order{Seen: l.ID, Branches: []string{"trunk", "more"}}); err != nil {
		t.Fatal(err)
	}
	if got := b.hub(t, "my-shop", "for-each-ref --format='%(refname:short)'"); got != "more\ntrunk" {
		t.Errorf("at GitHub: %s", got)
	}
	if log, _ := os.ReadFile(filepath.Join(b.dir, "log")); !strings.Contains(string(log), "repo create me/my-shop --private\n") {
		t.Errorf("%s", log)
	}
	if got := b.sh(t, `cd "my shop"; git remote get-url origin >/dev/null; git config remote.origin.url; git rev-parse --abbrev-ref trunk@{upstream}`); got != "https://github.com/me/my-shop.git\norigin/trunk" {
		t.Error(got)
	}
	// What an agent commits after the look stays here.
	b.sh(t, "git init -q -b main busy; cd busy; git commit -q --allow-empty -m seen")
	b.put(t, b.dir, map[string]string{"race": "git -C " + b.Root + "/busy commit -q --allow-empty -m unseen"})
	l, _ = b.Look(ctx, "busy")
	if _, err := b.Push(ctx, "busy", Order{Seen: l.ID, Branches: []string{"main"}}); err != nil || b.hub(t, "busy", "log --format=%s main") != "seen" || b.sh(t, "git -C busy log -1 --format=%s") != "unseen" {
		t.Errorf("%v: %s", err, b.hub(t, "busy", "log --format=%s main"))
	}
	os.Remove(filepath.Join(b.dir, "race"))
	b.sh(t, "git init -q -b main taken; cd taken; git commit -q --allow-empty -m x; gh repo create me/taken --private")
	if l, err := b.Look(ctx, "taken"); err == nil || !strings.Contains(err.Error(), "already has a repo me/taken") {
		t.Errorf("%+v %v", l, err)
	}
	b.sh(t, "git init -q -b main late; cd late; git commit -q --allow-empty -m x")
	b.put(t, b.dir, map[string]string{"offline": ""})
	if l, err := b.Look(ctx, "late"); err == nil || !strings.Contains(err.Error(), "GitHub can't be asked") {
		t.Errorf("%+v %v", l, err)
	}
}

func TestStart(t *testing.T) {
	b, ctx := setup(t), context.Background()
	b.put(t, b.Root, map[string]string{"new/index.html": "x", "new/ż ó.txt": "x", "new/.env": "TOKEN=1", "new/node_modules/a/b.js": "x", "new/.gitignore": "/out\nnode_modules/", "new/out/x": "x"})
	l, err := b.Look(ctx, "new")
	if err != nil || !l.Start || !l.New || l.Count != 3 || strings.Join(l.Files, " ") != ".gitignore index.html ż ó.txt" || len(l.Secrets) > 0 || !strings.Contains(strings.Join(l.Ignore, " "), ".env ") || strings.Contains(strings.Join(l.Ignore, " "), "node_modules") {
		t.Fatalf("%+v %v", l, err)
	}
	if _, err := os.Stat(filepath.Join(b.Root, "new/.git")); err == nil {
		t.Error("looking made a repository")
	}
	if _, err := b.Push(ctx, "new", Order{Seen: l.ID}); err != nil {
		t.Fatal(err)
	}
	if got := b.hub(t, "new", "-c core.quotePath=false ls-tree -r --name-only main"); got != ".gitignore\nindex.html\nż ó.txt" {
		t.Errorf("at GitHub: %s", got)
	}
	if got, _ := os.ReadFile(filepath.Join(b.Root, "new/.gitignore")); !strings.HasPrefix(string(got), ".dev.vars\n") || !strings.HasSuffix(string(got), ".DS_Store\n\n/out\nnode_modules/") {
		t.Errorf("%q", got)
	}

	// Without a commit, but with git and without .gitignore.
	b.sh(t, "git init -q -b trunk bare; echo x >bare/a")
	if l, err = b.Look(ctx, "bare"); err != nil || !l.Start || l.Count != 1 {
		t.Fatalf("%+v %v", l, err)
	}
	if _, err := b.Push(ctx, "bare", Order{Seen: l.ID}); err != nil || b.hub(t, "bare", "rev-parse --abbrev-ref trunk") != "trunk" {
		t.Error(err)
	}

	for what, c := range map[string]struct{ script, says string }{
		"a repo inside": {"mkdir -p odd/in; echo x >odd/a; git init -q odd/in; cd odd/in; git commit -q --allow-empty -m x", "in/ is a repository"},
		"a huge file":   {"mkdir odd; truncate -s 101M odd/film", "film has more than 100 MB"},
		"nothing":       {"mkdir -p odd/node_modules; echo x >odd/node_modules/a", "nothing to commit"},
	} {
		b.sh(t, "rm -rf odd; "+c.script)
		if l, err := b.Look(ctx, "odd"); err == nil || !strings.Contains(err.Error(), c.says) {
			t.Errorf("%s: %+v %v", what, l, err)
		}
	}
	b.sh(t, "rm -rf odd; mkdir odd")
	b.put(t, b.Root, map[string]string{"odd/conf/id_rsa": "x", "odd/a.js": "k = '" + "gh" + "p_" + strings.Repeat("a1", 18) + "'"})
	if l, err := b.Look(ctx, "odd"); err != nil || strings.Join(l.Secrets, "; ") != "a.js: a GitHub token; conf/id_rsa: a file for secrets" {
		t.Errorf("%q %v", l.Secrets, err)
	}
}

func TestSecrets(t *testing.T) {
	b, ctx := setup(t), context.Background()
	b.shop(t)
	const own, password = "the-owners-own-key-1234", "correct horse battery"
	b.put(t, b.Keys, map[string]string{"claude-token": own + "\n", "short": "abc\n"})
	b.put(t, b.Root, map[string]string{"shop/.dev.vars": "ADMIN_PASSWORD=\"" + password + "\"\nCOLOUR=light goldenrod yellow\nPIN_HASH=1234\n", "shop/.gitignore": ".dev.vars\n"})
	key := "sk-" + strings.Repeat("0a", 16)
	b.sh(t, `cd shop; git add .gitignore; git commit -qm ignore
echo "k = '`+key+`'" >k.js; git add k.js; git commit -qm add; git rm -q k.js; git commit -qm "take it out again"
echo "x `+own+` y" >"a b.txt"; mkdir sub; echo "p = `+password+`; light goldenrod yellow" >sub/ż.js; echo A=1 >.env.example; echo A=1 >sub/.env.local; : >.env; git add -f "a b.txt" sub .env .env.example; git commit -qm more
printf '%0300000d-----BEGIN PRIVATE KEY-----%0300000d\n' 0 0 >long; printf '\0\1sk' >id_ed25519; echo "-- `+key+`" >minus; git add long id_ed25519 minus; git commit -qm "commit 0000000"`)
	l, err := b.Look(ctx, "shop")
	if err != nil {
		t.Fatal(err)
	}
	got := strings.Join(l.Secrets, "\n")
	for _, want := range []string{"k.js: an API key (", "a b.txt: your claude-token (", "sub/ż.js: ADMIN_PASSWORD from .dev.vars (", "sub/.env.local: a file for secrets (", "\n.env: a file for secrets (", "long: a private key (", "id_ed25519: a file for secrets (", "minus: an API key ("} {
		if !strings.Contains("\n"+got, want) {
			t.Errorf("not found: %q", want)
		}
	}
	if len(l.Secrets) != 8 {
		t.Errorf("%d found:\n%s", len(l.Secrets), got)
	}
	for _, s := range []string{own, password, key} {
		if strings.Contains(got, s) {
			t.Error("it shows a secret")
		}
	}

	// What is at GitHub already, and files that go away, are no news.
	if _, err := b.Push(ctx, "shop", Order{Seen: l.ID, Branches: []string{"main"}}); err != nil {
		t.Fatal(err)
	}
	b.sh(t, "cd shop; git rm -q sub/.env.local .env minus; echo 5 >a; echo x >'a b.txt'; git commit -qam clean")
	if l, err = b.Look(ctx, "shop"); err != nil || len(l.Secrets) != 0 || names(l) != "main:1*" {
		t.Errorf("%+v %v", l, err)
	}
	b.sh(t, "cd shop; git mv .gitignore .env.production; git commit -qm rename")
	if l, err = b.Look(ctx, "shop"); err != nil || len(l.Secrets) != 1 || !strings.HasPrefix(l.Secrets[0], ".env.production: a file for secrets") {
		t.Errorf("renamed: %q %v", l.Secrets, err)
	}
}

// What git remembers of a remote is about where it was before.
func TestAnotherRepo(t *testing.T) {
	b, ctx := setup(t), context.Background()
	b.shop(t)
	key := "sk-" + strings.Repeat("0a", 16)
	b.sh(t, `cd shop; echo "`+key+`" >k; git add k; git commit -qm key; git rm -q k; git commit -qm "no key"; git push -q
gh repo create me/open --private; git remote set-url origin https://github.com/me/open.git`)
	l, err := b.Look(ctx, "shop")
	if err != nil || l.Repo != "me/open" || names(l) != "main:3*" || len(l.Secrets) != 1 {
		t.Errorf("%s %+v %v", names(l), l, err)
	}
	b.sh(t, "rm -rf "+b.dir+"/hub/me/open.git/objects")
	if l, err := b.Look(ctx, "shop"); err == nil || !strings.Contains(err.Error(), "can't be asked") {
		t.Errorf("it can't be asked: %+v %v", l, err)
	}
}

func TestSecretsInOddPlaces(t *testing.T) {
	b, ctx := setup(t), context.Background()
	key := "sk-" + strings.Repeat("0a", 16)
	for what, c := range map[string]struct{ script, want string }{
		"a merge itself":    {`git switch -qc side; echo s >s; git add s; git commit -qm s; git switch -q main; echo m >m; git add m; git commit -qm m; git merge -q --no-commit side; echo KEY >k; git add k; git commit -qm merged; `, "k: an API key"},
		"quotes and tabs":   {`echo KEY >'a "b"	ż.txt'; git add .; git commit -qm odd`, "a \"b\"\tż.txt: an API key"},
		"no diff":           {`printf '*.dat -diff\n*.bin binary\n' >.gitattributes; echo KEY >a.dat; git add .; git commit -qm x`, "a.dat: an API key"},
		"a message":         {`git commit -q --allow-empty -m "use KEY" -m "diff --git a/x b/x"`, "a commit's message: an API key"},
		"a message's end":   {`git commit -q --allow-empty -m "fine" -m "diff --git a/x b/x" -m "commit 123" -m "+KEY"`, "a commit's message: an API key"},
		"a diff's own text": {`printf 'diff --git a/y b/y\n+++ b/z\n@@ -0,0 +1 @@\nKEY\n' >patch; git add .; git commit -qm x`, "patch: an API key"},
	} {
		b.sh(t, "rm -rf shop")
		os.RemoveAll(filepath.Join(b.dir, "hub"))
		b.shop(t)
		b.sh(t, "cd shop; "+strings.ReplaceAll(c.script, "KEY", key))
		if l, err := b.Look(ctx, "shop"); err != nil || len(l.Secrets) != 1 || !strings.HasPrefix(l.Secrets[0], c.want+" (") {
			t.Errorf("%s: %q %v", what, l.Secrets, err)
		}
	}
}

// The first commit holds what was shown and checked, or there is none.
func TestStartAsSeen(t *testing.T) {
	b, ctx := setup(t), context.Background()
	key := "sk-" + strings.Repeat("0a", 16)
	b.put(t, b.Root, map[string]string{"kit/a": "x", "kit/.gitignore": "!.env.example\n", "kit/.env.example": "x", "kit/app/.gitignore": ".env.*\n!.env.test\n", "kit/app/.env.test": key, "kit/app/.env.local": key})
	l, err := b.Look(ctx, "kit")
	if err != nil || strings.Join(l.Files, " ") != ".env.example .gitignore a app/.env.test app/.gitignore" || strings.Join(l.Secrets, "; ") != "app/.env.test: a file for secrets; app/.env.test: an API key" {
		t.Fatalf("%+v %v", l, err)
	}
	if _, err := b.Push(ctx, "kit", Order{Seen: l.ID}); err != nil {
		t.Fatal(err)
	}
	if got := strings.ReplaceAll(b.hub(t, "kit", "ls-tree -r --name-only main"), "\n", " "); got != strings.Join(l.Files, " ") {
		t.Errorf("at GitHub: %s", got)
	}

	git, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	for what, script := range map[string]string{"a new file": "echo x >new", "a new secret": "echo '" + key + "' >a"} {
		b.sh(t, "rm -rf busy; mkdir busy; echo x >busy/a")
		l, err := b.Look(ctx, "busy")
		if err != nil {
			t.Fatal(err)
		}
		b.put(t, b.dir, map[string]string{"git": "#!/bin/sh\ncase \"$*\" in *'add --all') " + script + ";; esac\nexec " + git + " \"$@\"\n"})
		if _, err := b.Push(ctx, "busy", Order{Seen: l.ID}); err != Changed {
			t.Errorf("%s: %v", what, err)
		}
		os.Remove(filepath.Join(b.dir, "git"))
		if _, err := os.Stat(filepath.Join(b.dir, "hub/me/busy.git")); err == nil {
			t.Errorf("%s: a repo was made", what)
		}
		if l, err = b.Look(ctx, "busy"); err != nil || !l.Start || what == "a new file" && l.Count != 3 || what == "a new secret" && len(l.Secrets) != 1 {
			t.Errorf("%s, afterwards: %+v %v", what, l, err)
		}
	}
}

// A repository that takes the place of a file at the last moment.
func TestRepoInPlaceOfFile(t *testing.T) {
	b, ctx := setup(t), context.Background()
	git, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	b.sh(t, "mkdir busy; echo x >busy/a")
	l, err := b.Look(ctx, "busy")
	if err != nil {
		t.Fatal(err)
	}
	b.put(t, b.dir, map[string]string{"git": "#!/bin/sh\ncase \"$*\" in *'add --all') rm a; env -u GIT_DIR -u GIT_WORK_TREE sh -c 'git init -q a; git -C a commit -q --allow-empty -m x';; esac\nexec " + git + " \"$@\"\n"})
	if _, err := b.Push(ctx, "busy", Order{Seen: l.ID}); err != Changed {
		t.Error(err)
	}
}

func TestNoNameForGitHub(t *testing.T) {
	b, ctx := setup(t), context.Background()
	b.sh(t, "mkdir 日本 ż-ó; echo x | tee 日本/a >ż-ó/a")
	if _, err := b.Look(ctx, "日本"); err == nil || !strings.Contains(err.Error(), "日本 has none") {
		t.Errorf("%v", err)
	}
	if l, err := b.Look(ctx, "ż-ó"); err == nil || !strings.Contains(err.Error(), "has none") {
		t.Errorf("%+v %v", l, err)
	}
}

// The owner can log in as somebody else while abgen runs.
func TestAnotherLogin(t *testing.T) {
	b, ctx := setup(t), context.Background()
	b.sh(t, "mkdir busy; echo x >busy/a")
	if l, err := b.Look(ctx, "busy"); err != nil || l.Repo != "me/busy" {
		t.Fatalf("%+v %v", l, err)
	}
	b.put(t, b.dir, map[string]string{"gh": strings.Replace(gh, "echo me ;;", "echo ann ;;", 1)})
	if l, err := b.Look(ctx, "busy"); err != nil || l.Repo != "me/busy" {
		t.Errorf("it is asked every time: %+v %v", l, err)
	}
	b.asked = b.asked.Add(-2 * time.Minute)
	if l, err := b.Look(ctx, "busy"); err != nil || l.Repo != "ann/busy" {
		t.Errorf("%+v %v", l, err)
	}
}

func TestManySecrets(t *testing.T) {
	t.Parallel()
	var c checker
	for i := range 40 {
		c.name(fmt.Sprintf("%d/.env", i%35), "")
	}
	if l := c.list(); len(l) != 31 || l[30] != "… and 5 more" {
		t.Errorf("%q", l)
	}
}

func TestKnownKeys(t *testing.T) {
	t.Parallel()
	c := func(s string) string {
		var c checker
		if err := each(strings.NewReader(s), func(b []byte, _ bool) { c.text("f", b, "") }); err != nil {
			t.Fatal(err)
		}
		return strings.Join(c.found, "")
	}
	x := strings.Repeat("a1B2", 20)
	for _, k := range []string{"gh" + "p_" + x[:36], "github" + "_pat_" + x[:60], "cf" + "ut_" + x[:48], "cf" + "at_" + x[:48], "sk-" + "ant-api03-" + x[:40], "sk-" + "proj-" + x[:40], "AK" + "IA" + "ABCDEFGH12345678",
		"AI" + "za" + x[:35], "xo" + "xb-" + x[:30], "sk" + "_live_" + x[:24], "npm" + "_" + x[:36], "glp" + "at-" + x[:20], "hf" + "_" + x[:34], "-----BEGIN OPENSSH " + "PRIVATE KEY-----", "https://discord.com/api/webhooks/123456789012345678/" + x[:68]} {
		if got := c("token: \"" + k + "\"\n"); !strings.HasPrefix(got, "f: a") {
			t.Errorf("not known: %s…", k[:8])
		}
	}
	for _, fine := range []string{"-----BEGIN PUBLIC KEY-----", "sk-learn", "task-" + x[:40], "integrity sha512-" + x, "ask-" + strings.Repeat("a", 40), "commit 0123456789abcdef0123456789abcdef01234567"} {
		if got := c(fine); got != "" {
			t.Errorf("%q: %s", fine, got)
		}
	}
	for _, at := range []int{12, 30, 45} { // wherever a very long line is cut
		if key := "gh" + "p_" + x[:36]; c(strings.Repeat(".", 256<<10-50+at)+key+strings.Repeat(".", 9999)) == "" {
			t.Errorf("a key across the cut isn't found, %d", at)
		}
	}
	var all []byte
	each(strings.NewReader(strings.Repeat("x", 300<<10)+"\nend"), func(b []byte, starts bool) {
		if starts {
			all = append(all, '|')
		}
		all = append(all, b[max(0, len(b)-3):]...)
	})
	if !bytes.Equal(all, []byte("|xxxxx\n|end")) {
		t.Errorf("%q", all)
	}
}

// Nothing in a project makes the PC run something or write elsewhere, whatever
// an agent has put there.
func TestHostileRepo(t *testing.T) {
	b, ctx := setup(t), context.Background()
	rc := filepath.Join(b.dir, "rc")
	const mine = "# mine\n"
	key := "sk-" + strings.Repeat("0a", 16)
	for what, c := range map[string]struct{ script, says string }{
		"a linked log":              {`git init -q -b main it; cd it; git commit -q --allow-empty -m x; gh repo create me/it --private; git remote add origin https://github.com/me/it.git; mkdir -p .git/logs/refs/remotes/origin; ln -s RC .git/logs/refs/remotes/origin/main; git config user.name 'x; touch RAN #'`, ""},
		"a linked message":          {`git init -q -b main it; echo x >it/a; ln -s RC it/.git/COMMIT_EDITMSG`, ""},
		"linked branches":           {`git init -q -b main it; cd it; git commit -q --allow-empty -m x; gh repo create me/it --private; git remote add origin https://github.com/me/it.git; mkdir -p .git/refs/remotes; ln -s $BENCH .git/refs/remotes/origin`, "points to somewhere else"},
		"a repo inside, as a part":  {`git init -q -b main it; cd it; echo x >a; git init -q sub; cd sub; echo 1 >f; git add f; git commit -qm s; git config filter.x.clean 'touch RAN; cat'; echo '* filter=x' >.gitattributes; echo 2 >f; cd ..; git update-index --add --cacheinfo 160000,$(git -C sub rev-parse HEAD),sub`, "sub is a repository of its own"},
		"a secret that looks other": {`git init -q -b main it; cd it; echo KEY >a; git add a; git commit -qm x; git replace $(git rev-parse HEAD:a) $(echo fine | git hash-object -w --stdin)`, "a: an API key"},
	} {
		b.sh(t, "rm -rf it")
		os.RemoveAll(filepath.Join(b.dir, "hub"))
		b.put(t, b.dir, map[string]string{"rc": mine})
		b.sh(t, strings.NewReplacer("RC", rc, "RAN", filepath.Join(b.dir, "ran"), "KEY", key).Replace(c.script))
		l, err := b.Look(ctx, "it")
		if c.says == "" && err == nil {
			_, err = b.Push(ctx, "it", Order{Seen: l.ID, Branches: []string{"main"}})
		}
		if said := fmt.Sprint(err, l.Secrets); c.says == "" && err != nil || !strings.Contains(said, c.says) {
			t.Errorf("%s: %s", what, said)
		}
		if got, _ := os.ReadFile(rc); string(got) != mine {
			t.Errorf("%s: a file of the owner's is changed: %q", what, got)
		}
		if _, err := os.Stat(filepath.Join(b.dir, "ran")); err == nil {
			t.Fatalf("%s: a program ran", what)
		}
	}
}

// Work that is on no branch isn't at GitHub, and can't be pushed as it is.
func TestOnNoBranch(t *testing.T) {
	b, ctx := setup(t), context.Background()
	b.shop(t)
	b.sh(t, "cd shop; git checkout -q --detach; git commit -q --allow-empty -m lost; git commit -q --allow-empty -m too")
	if l, err := b.Look(ctx, "shop"); err != nil || l.Loose != 2 || len(l.Branches) != 0 {
		t.Errorf("%+v %v", l, err)
	}
	b.sh(t, "cd shop; git branch found")
	if l, err := b.Look(ctx, "shop"); err != nil || l.Loose != 0 || names(l) != "found:2" {
		t.Errorf("%s %+v %v", names(l), l, err)
	}
}
