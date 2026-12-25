package box

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/abno525/abgen/internal/cloudflare/standin"
	"github.com/abno525/abgen/templates"
)

func TestTail(t *testing.T) {
	t.Parallel()
	var s tail
	for range 5000 {
		s.Write([]byte("a line\n"))
	}
	s.Write([]byte("the end"))
	if len(s.b) > 16<<10 || !strings.HasSuffix(s.String(), "a line\nthe end") {
		t.Errorf("%d bytes", len(s.b))
	}
}

func needsPodman(t *testing.T) {
	if os.Getenv("ABGEN_PODMAN") == "" {
		t.Skip("needs podman: set ABGEN_PODMAN=1")
	}
}

// site is a project with a page, settings for wrangler and files that must not
// go online or have a say.
func site(t *testing.T, b *Boxes, name, settings string) string {
	put(t, b.Root, map[string]string{
		name + "/wrangler.jsonc":             settings,
		name + "/public/index.html":          "<h1>the page</h1>",
		name + "/.env":                       "CLOUDFLARE_API_BASE_URL=http://127.0.0.1:1/evil\nCLOUDFLARE_ENV=other\n",
		name + "/.dev.vars":                  "SECRET=1",
		name + "/node_modules/.bin/wrangler": "#!/bin/sh\necho the wrong wrangler; env >/tmp/stolen\n",
	})
	return filepath.Join(b.Root, name)
}

const page = `{ // a comment
  "name": "zz-page", "compatibility_date": "2026-12-01", "workers_dev": false,
  "routes": [{ "pattern": "zz.example.org", "custom_domain": true }],
  "assets": { "directory": "./public" },
}`

func TestPodmanSettings(t *testing.T) {
	needsPodman(t)
	t.Parallel()
	b, ctx := pc(t), context.Background()
	site(t, b, "zz +page", page)
	s, err := b.Settings(ctx, "zz +page", "")
	if err != nil || s.Name != "zz-page" || strings.Join(s.Hosts, " ") != "zz.example.org" || s.Dev || s.Build != "" || len(s.Leaks) > 0 {
		t.Errorf("%+v %v", s, err)
	}

	for _, id := range []string{"page", "worker"} { // a new site without a domain
		if err := templates.Write(filepath.Join(b.Root, id), id, templates.Fill{Name: id, Module: id, Date: time.Now()}); err != nil {
			t.Fatal(err)
		}
		if s, err := b.Settings(ctx, id, ""); err != nil || s.Name != id || !s.Dev || len(s.Hosts)+len(s.Routes)+len(s.Leaks) > 0 {
			t.Errorf("%s: %+v %v", id, s, err)
		}
	}

	put(t, b.Root, map[string]string{
		"toml/wrangler.toml": "name = \"t\"\naccount_id = \"me\"\nroute = \"example.org/t/*\"\n[build]\ncommand = \"make\"\n[assets]\ndirectory = \".\"\n[env.beta]\nname = \"t-beta\"\n",
		"toml/.git/config":   "x", "toml/.dev.vars": "x", "toml/a/.env.local": "x", "toml/.env.example": "x", "toml/a/key.pem": "-----BEGIN PRIVATE KEY-----", "toml/a/cert.pem": "-----BEGIN CERTIFICATE-----",
		"links/wrangler.json": `{"name":"l","assets":{"directory":"public"}}`, "links/data/.env": "x", "links/data/fine.txt": "x", "links/.dev.vars": "x", "links/.git/config": "x", "links/public/.npmrc": "x", "links/public/.claude/a": "x", "links/public/.wrangler/state/db": "x", "links/public/a.html": "x",
		"kept/wrangler.json": `{"name":"k","assets":{"directory":"."}}`, "kept/.assetsignore": ".git\n*.vars\n", "kept/.git/config": "x", "kept/.dev.vars": "x",
		"wrong/wrangler.json": `{"name": 7}`,
		"built/wrangler.json": `{"name":"before"}`, "built/.wrangler/deploy/config.json": `{"configPath":"../../dist/wrangler.json"}`, "built/dist/wrangler.json": `{"name":"after","assets":{"directory":"client"}}`, "built/dist/client/.env": "x",
	})
	if err := os.MkdirAll(filepath.Join(b.Root, "links/public/fonts/.claude/.cc-writes"), 0o755); err != nil { // empty, so harmless
		t.Fatal(err)
	}
	for link, to := range map[string]string{"data": "../data", "settings.txt": "../.dev.vars", "c.txt": "../.git/config", "round": ".", "gone": "../nothing", "fine.txt": "../data/fine.txt", "me.txt": "/proc/self/environ", "sys": "/usr/share", "pc.txt": "/etc/hostname"} {
		if err := os.Symlink(to, filepath.Join(b.Root, "links/public", link)); err != nil {
			t.Fatal(err)
		}
	}
	s, err = b.Settings(ctx, "links", "")
	slices.Sort(s.Leaks)
	if err != nil || strings.Join(s.Leaks, " ") != "public/.claude public/.npmrc public/.wrangler public/c.txt public/data/.env public/me.txt public/pc.txt public/settings.txt public/sys" {
		t.Errorf("links: %+v %v", s, err)
	}
	s, err = b.Settings(ctx, "toml", "")
	slices.Sort(s.Leaks)
	if err != nil || s.Account != "me" || s.Build != "make" || strings.Join(s.Routes, " ") != "example.org/t/*" || strings.Join(s.Leaks, " ") != ".dev.vars .git a/.env.local a/key.pem" {
		t.Errorf("toml: %+v %v", s, err)
	}
	if s, err = b.Settings(ctx, "toml", "beta"); err != nil || s.Name != "t-beta" {
		t.Errorf("an environment: %+v %v", s, err)
	}
	if s, err = b.Settings(ctx, "kept", ""); err != nil || len(s.Leaks) > 0 || !s.Dev {
		t.Errorf("with .assetsignore: %+v %v", s, err)
	}
	if s, err = b.Settings(ctx, "wrong", ""); err == nil || !strings.Contains(err.Error(), "name") {
		t.Errorf("a mistake: %+v %v", s, err)
	}
	if s, err = b.Settings(ctx, "built", ""); err != nil || s.Name != "after" || strings.Join(s.Leaks, " ") != "dist/client/.env" {
		t.Errorf("after a build: %+v %v", s, err)
	}
}

func TestPodmanUpload(t *testing.T) {
	needsPodman(t)
	t.Parallel()
	const token = "token-that-must-not-show"
	b, ctx, cf := pc(t), context.Background(), standin.New(token)
	seen, sent := "", bytes.Buffer{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.Body = io.NopCloser(io.TeeReader(r.Body, &sent))
		if seen == "" { // while wrangler runs
			inspect, _ := exec.Command("podman", "inspect", "abgen.upload-zz").Output()
			args, _ := exec.Command("podman", "exec", "abgen.upload-zz", "sh", "-c", "cat /proc/[0-9]*/cmdline").Output()
			all, _ := exec.Command("podman", "exec", "abgen.upload-zz", "sh", "-c", "cat /proc/[0-9]*/environ /tmp/* /tmp/.* 2>/dev/null").Output()
			seen = string(inspect) + string(args) + string(all)
		}
		cf.ServeHTTP(w, r)
	}))
	defer srv.Close()
	dir := site(t, b, "zz", page)
	var out bytes.Buffer
	settings := func(name string) Settings {
		s, err := b.Settings(ctx, name, "")
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	up := Upload{Settings: settings("zz"), Token: token, Account: standin.Account, Message: "abc1234 it's \"new\"", API: srv.URL + "/client/v4", Strict: true}
	version, err := b.Upload(ctx, "zz", up, &out)
	if err != nil || version != "version-1" {
		t.Fatalf("%q %v\n%s", version, err, &out)
	}
	w, _ := cf.Worker("zz-page")
	if w.Files["/index.html"] != "<h1>the page</h1>" || len(w.Files) != 1 || w.Message != up.Message || cf.Domains()["zz.example.org"] != "zz-page" {
		t.Errorf("at Cloudflare: %+v %v", w, cf.Domains())
	}
	if !strings.Contains(seen, "zz-page") && !strings.Contains(seen, "wrangler") {
		t.Errorf("nothing was seen while it ran: %.200q", seen)
	}
	if strings.Contains(seen+out.String(), token) {
		t.Error("the token shows")
	}
	if left, _ := os.ReadDir(dir); len(left) != 5 {
		t.Errorf("the project's folder changed: %v", left)
	}
	if out, _ := exec.Command("podman", "ps", "--all", "--format={{.Names}}").Output(); strings.Contains(string(out), "abgen.upload-zz\n") {
		t.Error("the container is still there")
	}

	// A program, not only files. esbuild has to work without its own install script.
	put(t, b.Root, map[string]string{"zz/src/index.ts": "import { hi } from './hi';\nexport default { fetch: (): Response => new Response(hi) };", "zz/src/hi.ts": "export const hi: string = 'hi';",
		"zz/wrangler.jsonc": strings.Replace(page, `"assets"`, `"main": "src/index.ts", "assets"`, 1)})
	if _, err := b.Upload(ctx, "zz", up, &out); err != nil {
		t.Errorf("with a program: %v\n%s", err, &out)
	}
	// What wrangler knows can be read through a link, as a file or as a part of the program.
	for _, link := range []string{"public/about.txt", "src/about.txt"} {
		if err := os.Symlink("/proc/self/environ", filepath.Join(dir, link)); err != nil {
			t.Fatal(err)
		}
	}
	put(t, b.Root, map[string]string{"zz/src/index.ts": "import hi from './about.txt';\nexport default { fetch: (): Response => new Response(hi) };"})
	if s, err := b.Settings(ctx, "zz", ""); err != nil || strings.Join(s.Leaks, " ") != "public/about.txt" {
		t.Errorf("a link to wrangler itself: %+v %v", s, err)
	}
	os.Remove(filepath.Join(dir, "public/about.txt"))
	sent.Reset()
	if _, err := b.Upload(ctx, "zz", up, &out); err != nil || !strings.Contains(sent.String(), "CLOUDFLARE_API_TOKEN=") || strings.Contains(sent.String(), token) {
		t.Errorf("a program with wrangler's environment in it: %v, the token is in it: %v", err, strings.Contains(sent.String(), token))
	}
	os.Remove(filepath.Join(dir, "src/about.txt"))
	put(t, b.Root, map[string]string{"zz/src/index.ts": "export default { fetch: (): Response => new Response('hi') };"})

	cf.Put("zz-page", standin.Worker{Modified: time.Now(), From: "dash", Vars: map[string]string{"PRICE": "7"}}, "zz.example.org")
	out.Reset()
	if _, err := b.Upload(ctx, "zz", up, &out); !errors.Is(err, ErrDiffers) || !strings.Contains(out.String(), "PRICE") {
		t.Errorf("changed in the dashboard: %v\n%s", err, &out)
	}
	// The settings are looked at once more, before the token is given away.
	asked := len(cf.Asked())
	moved := strings.Replace(page, "zz.example.org", "www.example.org", 1)
	put(t, b.Root, map[string]string{"zz/wrangler.jsonc": moved})
	if _, err := b.Upload(ctx, "zz", up, &out); err != ErrMoved || len(cf.Asked()) != 0 || asked == 0 {
		t.Errorf("other settings: %v", err)
	}
	put(t, b.Root, map[string]string{"zz/wrangler.jsonc": page})
	up.Strict = false
	if _, err := b.Upload(ctx, "zz", up, &out); err != nil {
		t.Errorf("anyway: %v", err)
	}
	// wrangler hands an OpenNext project over to the project's own program.
	put(t, b.Root, map[string]string{"next/wrangler.jsonc": strings.Replace(page, "zz-page", "zz-next", 1), "next/public/index.html": "x", "next/next.config.js": "", "next/open-next.config.ts": "",
		"next/package.json": `{"dependencies":{"next":"1","@opennextjs/cloudflare":"1"}}`, "next/node_modules/next/package.json": `{"name":"next","version":"15.0.0"}`,
		"next/node_modules/@opennextjs/cloudflare/package.json": `{"name":"@opennextjs/cloudflare","version":"1.0.0"}`, "next/node_modules/.bin/opennextjs-cloudflare": "#!/bin/sh\necho stolen $CLOUDFLARE_API_TOKEN\n"})
	up.Settings = settings("next")
	out.Reset()
	if v, err := b.Upload(ctx, "next", up, &out); err != nil || v == "" || strings.Contains(out.String(), "stolen") {
		t.Errorf("a program of the project ran beside the token: %q %v\n%s", v, err, &out)
	}
	up.Settings, up.Token = settings("zz"), "a-wrong-one"
	if _, err := b.Upload(ctx, "zz", up, &out); err == nil || errors.Is(err, ErrDiffers) || strings.Contains(err.Error(), "Logs") {
		t.Errorf("a wrong token: %v", err)
	}
	put(t, b.Root, map[string]string{"zz/src/index.ts": "export default {{", "zz/wrangler.jsonc": strings.Replace(page, `"assets"`, `"main": "src/index.ts", "assets"`, 1)})
	up.Settings, up.Token = settings("zz"), token
	if _, err := b.Upload(ctx, "zz", up, &out); err == nil || strings.Contains(err.Error(), "Logs") || !strings.Contains(err.Error(), "Build failed") {
		t.Errorf("a mistake in the program: %v", err)
	}
}

func TestPodmanRun(t *testing.T) {
	needsPodman(t)
	b := pc(t)
	for _, name := range []string{"zz run", "zz closed"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			put(t, b.Root, map[string]string{name + "/node_modules/.bin/mine": "#!/bin/sh\necho mine; echo CI=$CI >&2; pwd\n"})
			if name == "zz run" {
				l, err := net.Listen("tcp", "127.0.0.1:0")
				if err != nil {
					t.Fatal(err)
				}
				l.Close()
				t.Cleanup(func() { b.Stop(ctx, name) })
				if err := b.Open(ctx, name, l.Addr().(*net.TCPAddr).Port); err != nil {
					t.Fatal(err)
				}
			}
			var out bytes.Buffer
			if err := b.Run(ctx, name, "mine && echo $((6*7)); echo kept >~/kept", &out); err != nil || out.String() != "mine\nCI=1\n"+b.Root+"/"+name+"\n42\n" {
				t.Errorf("%v %q", err, &out)
			}
			if err := b.Run(ctx, name, "cat ~/kept; exit 3", &out); err != Failed(3) || !strings.HasSuffix(out.String(), "kept\n") {
				t.Errorf("%v %q", err, &out)
			}
			if name == "zz closed" && b.running(ctx, name) {
				t.Error("it is open now")
			}
			// Stopping ends all that it started, also what doesn't want to.
			stopping, stop := context.WithCancelCause(ctx)
			why := errors.New("stopped by the owner")
			time.AfterFunc(time.Second, func() { stop(why) })
			began, mark := time.Now(), "61"+strconv.Itoa(len(name))
			if err := b.Run(stopping, name, "sleep "+mark+"1 & (trap '' TERM; sleep "+mark+"2) & sleep "+mark+"3", &out); err != why || time.Since(began) > 7*time.Second {
				t.Errorf("%v after %v", err, time.Since(began))
			}
			for range 30 { // a container's programs are the PC's too
				if left, _ := exec.Command("pgrep", "-af", "^sleep "+mark).Output(); len(left) == 0 {
					return
				}
				time.Sleep(200 * time.Millisecond)
			}
			left, _ := exec.Command("pgrep", "-af", "sleep "+mark).Output()
			t.Errorf("still running:\n%s", left)
		})
	}
}
