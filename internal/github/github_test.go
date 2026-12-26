package github

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/cgi"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/abno525/abgen/internal/relay"
)

// hub makes up a GitHub with the repos ann/public, ann/private, ann/other and
// ann/old, which is called ann/private now. It says how often it got a login.
func hub(t *testing.T) (h *Hub, logins *atomic.Int32) {
	t.Helper()
	dir := t.TempDir()
	for _, r := range []string{"public", "private", "other"} {
		at := filepath.Join(dir, "ann", r+".git")
		run(t, dir, nil, "init", "-q", "--bare", "-b", "main", at)
		tree := strings.TrimSpace(run(t, at, nil, "mktree"))
		c := strings.TrimSpace(run(t, at, nil, "-c", "user.name=T", "-c", "user.email=t@example.com", "commit-tree", "-m", "This is "+r, tree))
		run(t, at, nil, "update-ref", "refs/heads/main", c)
		run(t, at, nil, "config", "http.receivepack", "true")
	}
	path := strings.TrimSpace(run(t, dir, nil, "--exec-path"))
	logins = new(atomic.Int32)
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		user, pass, some := r.BasicAuth()
		if some {
			logins.Add(1)
		}
		known := user == "x-access-token" && pass == "the-login"
		if !strings.HasPrefix(r.URL.Path, "/ann/public.git/") && !known {
			w.Header().Set("WWW-Authenticate", `Basic realm="GitHub"`)
			http.Error(w, "Repository not found.", http.StatusUnauthorized)
			return
		}
		if rest, ok := strings.CutPrefix(r.URL.Path, "/ann/old.git/"); ok {
			http.Redirect(w, r, "http://"+r.Host+"/ann/private.git/"+rest+"?"+r.URL.RawQuery, http.StatusMovedPermanently)
			return
		}
		if _, err := os.Stat(filepath.Join(dir, strings.Join(strings.SplitN(r.URL.Path, "/", 4)[:3], "/"))); err != nil {
			http.Error(w, "Repository not found.", http.StatusNotFound)
			return
		}
		(&cgi.Handler{Path: filepath.Join(path, "git-http-backend"), Env: []string{"GIT_PROJECT_ROOT=" + dir, "GIT_HTTP_EXPORT_ALL=1", "GIT_PROTOCOL=" + r.Header.Get("Git-Protocol")}}).ServeHTTP(w, r)
	}))
	t.Cleanup(s.Close)
	return &Hub{At: s.URL, Token: func(context.Context) (string, error) { return "the-login\n", nil }}, logins
}

func try(t *testing.T, dir string, env []string, args ...string) (string, error) {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append([]string{"PATH=" + os.Getenv("PATH"), "HOME=" + dir, "GIT_CONFIG_NOSYSTEM=1", "GIT_TERMINAL_PROMPT=0", "LC_ALL=C"}, env...)
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func run(t *testing.T, dir string, env []string, args ...string) string {
	t.Helper()
	out, err := try(t, dir, env, args...)
	if err != nil {
		t.Fatalf("git %q: %s", args, out)
	}
	return out
}

// project is a container's git, whose agents may read that.
func project(t *testing.T, h *Hub, may *string) (git func(args ...string) string, port int) {
	t.Helper()
	var r relay.Relays
	port, err := r.Open("zeta", 0, h.Handler(func() string { return *may }))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { r.Close("zeta") })
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, ".gitconfig"), Config(*may, port), 0o644); err != nil {
		t.Fatal(err)
	}
	return func(args ...string) string {
		out, err := try(t, dir, nil, args...)
		if err != nil {
			return "failed: " + out
		}
		return out
	}, port
}

func TestOneRepo(t *testing.T) {
	t.Parallel()
	h, logins := hub(t)
	may := "ann/private"
	git, _ := project(t, h, &may)
	for i, at := range []string{"https://github.com/ann/private", "https://github.com/ann/private.git", "git@github.com:ann/private.git", "ssh://git@github.com/ann/private"} {
		git("clone", "-q", at, fmt.Sprint(i))
		if got := git("-C", fmt.Sprint(i), "log", "--format=%s"); got != "This is private\n" {
			t.Errorf("%s: %s", at, got)
		}
	}
	if got := git("-C", "0", "fetch", "origin"); got != "" {
		t.Error(got)
	}
	if got := git("-C", "0", "config", "remote.origin.url"); got != "https://github.com/ann/private\n" {
		t.Errorf("it remembers another address: %s", got)
	}
	if logins.Load() == 0 {
		t.Error("GitHub got no login")
	}
	if got := git("-C", "0", "push", "origin", "main:more"); !strings.Contains(got, "remote: abgen: agents can't push") {
		t.Errorf("pushed: %s", got)
	}
	may = "" // it counts at once
	if got := git("-C", "0", "fetch", "origin"); !strings.Contains(got, "remote: abgen: ann/private is private or isn't there") || strings.Contains(got, "Username") {
		t.Errorf("read without a yes: %s", got)
	}
}

func TestAllRepos(t *testing.T) {
	t.Parallel()
	h, logins := hub(t)
	may := All
	git, _ := project(t, h, &may)
	git("clone", "-q", "https://github.com/ann/public")
	if got := git("-C", "public", "log", "--format=%s"); got != "This is public\n" || logins.Load() != 0 {
		t.Errorf("%s, %d logins", got, logins.Load())
	}
	for _, r := range []string{"private", "other", "old"} { // the last one leads to the first
		git("clone", "-q", "https://github.com/ann/"+r)
		if got, want := git("-C", r, "log", "--format=%s"), "This is "+strings.Replace(r, "old", "private", 1)+"\n"; got != want {
			t.Errorf("%s: %s", r, got)
		}
	}
	if got := git("clone", "https://github.com/ann/none"); !strings.Contains(got, "not found") {
		t.Error(got)
	}
	may = "ann/old" // the owner saw this name, and not the one that it leads to
	if got := git("ls-remote", "https://github.com/ann/old"); !strings.Contains(got, "ann/private is private") {
		t.Error(got)
	}
	may = "ANN/Private" // GitHub doesn't tell them apart
	if got := git("ls-remote", "https://github.com/ann/private"); !strings.Contains(got, "refs/heads/main") {
		t.Error(got)
	}
	if got := git("ls-remote", "https://github.com/ann/other"); !strings.Contains(got, "ann/other is private") {
		t.Error(got)
	}
	if got := git("ls-remote", "https://github.com/ann/public"); !strings.Contains(got, "refs/heads/main") {
		t.Error(got)
	}
}

func TestLogin(t *testing.T) {
	t.Parallel()
	h, _ := hub(t)
	may, login, wrong := All, "an old one", error(nil)
	h.Token = func(context.Context) (string, error) { return login, wrong }
	git, _ := project(t, h, &may)
	if got := git("ls-remote", "https://github.com/ann/private"); !strings.Contains(got, "remote: abgen: GitHub doesn't take abgen's login") {
		t.Error(got)
	}
	login = "the-login" // the owner has connected it again
	if got := git("ls-remote", "https://github.com/ann/private"); !strings.Contains(got, "refs/heads/main") {
		t.Error(got)
	}
	h.forget()
	wrong = errors.New("no gh")
	if got := git("ls-remote", "https://github.com/ann/private"); !strings.Contains(got, "remote: abgen: ann/private is private or isn't there, and abgen isn't connected") {
		t.Error(got)
	}
	if login, wrong = "", nil; !strings.Contains(git("ls-remote", "https://github.com/ann/private"), "isn't connected") {
		t.Error("an empty login")
	}
	h.At = "http://127.0.0.1:1"
	h.seen = nil
	if got := git("ls-remote", "https://github.com/ann/private"); !strings.Contains(got, "remote: abgen: GitHub doesn't answer") {
		t.Error(got)
	}
}

// Whatever isn't git reading a repo stays here, and nothing brings the login out.
func TestOnlyReading(t *testing.T) {
	t.Parallel()
	var asked atomic.Int32
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked.Add(1)
		if strings.HasPrefix(r.URL.Path, "/ann/open.git/") {
			fmt.Fprint(w, "open to all ", r.Header.Get("Authorization"))
			return
		} else if r.Header.Get("Authorization") == "" {
			w.WriteHeader(401)
			return
		}
		w.Header().Set("Set-Cookie", "a=b")
		fmt.Fprint(w, r.Method, " ", r.RequestURI, " ", r.Header.Get("Cookie"), r.Header.Get("X-Forwarded-For"))
	}))
	t.Cleanup(s.Close)
	h, may := &Hub{At: s.URL, Token: func(context.Context) (string, error) { return "the-login", nil }}, All
	_, port := project(t, h, &may)
	ask := func(method, path string) (*http.Response, string) {
		req, _ := http.NewRequest(method, fmt.Sprintf("http://127.0.0.1:%d%s", port, path), nil)
		req.Header.Set("Authorization", "Basic mine")
		req.Header.Set("Cookie", "mine")
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		b, _ := io.ReadAll(res.Body)
		return res, string(b)
	}
	const read = "/github/ann/x.git/info/refs?service=git-upload-pack"
	if res, got := ask("GET", read); res.StatusCode != 200 || got != "GET /ann/x.git/info/refs?service=git-upload-pack " || len(res.Header["Set-Cookie"]) > 0 {
		t.Errorf("%d %s", res.StatusCode, got)
	}
	if res, got := ask("POST", "/github/ann/x/git-upload-pack"); res.StatusCode != 200 || got != "POST /ann/x.git/git-upload-pack " {
		t.Errorf("%d %s", res.StatusCode, got)
	}
	if _, got := ask("GET", strings.Replace(read, "ann/x", "ann/open", 1)); got != "open to all " {
		t.Errorf("a login where none is needed: %s", got)
	}
	asked.Store(0)
	for _, c := range []struct{ method, path string }{
		{"GET", "/github/"}, {"GET", "/github/ann/x"}, {"GET", "/github/ann/x/archive/main.zip"}, {"GET", "/github/ann/x.git/info/refs"}, {"POST", read},
		{"GET", "/github/ann/x.git/info/refs?service=git-receive-pack"}, {"POST", "/github/ann/x.git/git-receive-pack"}, {"GET", "/github/ann/x.git/git-upload-pack"},
		{"POST", "/github/ann/x.git/git-upload-pack?service=git-receive-pack"}, {"GET", "/github/ann/x.git/info/refs?service=git-upload-pack&service=git-receive-pack"},
		{"GET", "/github/ann/../info/refs?service=git-upload-pack"}, {"GET", "/github/ann/%2e%2e/info/refs?service=git-upload-pack"}, {"GET", "/github/ann%2Fx/y/info/refs?service=git-upload-pack"},
		{"GET", "/github/../ann/x/info/refs?service=git-upload-pack"}, {"POST", "/github/settings/tokens"}, {"POST", "/github/ann/x.git/info/lfs/objects/batch"}, {"DELETE", "/github/ann/x.git/git-upload-pack"},
	} {
		if res, got := ask(c.method, c.path); res.StatusCode != 403 || asked.Load() != 0 {
			t.Errorf("%s %s got through: %d %s", c.method, c.path, res.StatusCode, got)
		}
	}
}

func TestNames(t *testing.T) {
	t.Parallel()
	for at, want := range map[string]string{
		"https://github.com/ann/x": "ann/x", "https://github.com/ann/x.git": "ann/x", "git@github.com:ann/x.y.git": "ann/x.y", "ssh://git@github.com/ann/x/": "ann/x",
		"https://example.org/ann/x": "", "https://github.com/ann": "", "https://github.com/ann/x/y": "", "https://github.com/ann/..": "", "https://github.com.example.org/ann/x": "", "/home/ann/x": "", "": "",
	} {
		if got := Repo(at); got != want {
			t.Errorf("%s: %q", at, got)
		}
	}
	for may, want := range map[string]bool{"": true, "all": true, "ann/x": true, "ann/x.y-z_": true, "ann": false, "ann/x/y": false, "ann/..": false, "ann/x.git": false, "ann/x\"": false, "ann/x\n": false, "https://github.com/ann/x": false, "ALL": false} {
		if got := Valid(may); got != want {
			t.Errorf("%q: %v", may, got)
		}
	}
	if len(Config("", 1)) != 0 || len(Config(All, 0)) != 0 {
		t.Error("there is nothing to ask for, or nobody to ask")
	}
}
