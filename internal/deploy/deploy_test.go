package deploy

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/abno525/abgen/internal/box"
	"github.com/abno525/abgen/internal/catalog"
	"github.com/abno525/abgen/internal/cloudflare"
	"github.com/abno525/abgen/internal/cloudflare/standin"
	"github.com/abno525/abgen/internal/scan"
)

const token = "a-token-for-tests"

func write(t *testing.T, dir string, files map[string]string) {
	t.Helper()
	for name, s := range files {
		p := filepath.Join(dir, name)
		if err := errors.Join(os.MkdirAll(filepath.Dir(p), 0o755), os.WriteFile(p, []byte(s), 0o644)); err != nil {
			t.Fatal(err)
		}
	}
}

func TestScripts(t *testing.T) {
	t.Parallel()
	for in, want := range map[string]recipe{
		`{}`: {},
		`{"scripts":{"deploy":"wrangler deploy"}}`:                                                 {},
		`{"scripts":{"deploy":"npm run build && wrangler deploy","build":"eleventy"}}`:             {Build: "npm run build"},
		`{"scripts":{"deploy":"vite build && wrangler deploy","typecheck":"tsc","test":"vitest"}}`: {Build: "vite build", Tests: []string{"npm run typecheck", "npm test"}},
		`{"scripts":{"build":"astro build","test":"echo \"Error: no test specified\" && exit 1"}}`: {Build: "npm run build"},
		`{"scripts":{"deploy":"npx wrangler deploy --minify --env beta","postdeploy":"x"}}`:        {Options: []string{"--minify", "--env=beta"}, Env: "beta", After: true},
		`{"scripts":{"deploy":"a &&  b && wrangler  deploy -e=x","predeploy":"y"}}`:                {Build: "npm run predeploy && a && b", Options: []string{"--env=x"}, Env: "x"},
		`{"dependencies":{"hono":"5"},"scripts":{"test":"node --test"}}`:                           {Packages: "npm install", Tests: []string{"npm test"}},
	} {
		dir := t.TempDir()
		write(t, dir, map[string]string{"package.json": in})
		if got, err := scripts(dir); err != nil || !reflect.DeepEqual(got, want) {
			t.Errorf("%s:\n got %+v %v\nwant %+v", in, got, err, want)
		}
	}
	for _, deploy := range []string{"npm run build && wrangler pages deploy dist", "wrangler deploy; curl x", "a || wrangler deploy", "wrangler deploy | tee log",
		"wrangler deploy --name other", "wrangler deploy --config ../x.json", "wrangler deploy src/x.ts", "wrangler deploy --env", "wrangler deploy --env $X", "wrangler deploy && echo done", "bash deploy.sh", "wrangler"} {
		dir := t.TempDir()
		write(t, dir, map[string]string{"package.json": fmt.Sprintf(`{"scripts":{"deploy":%q}}`, deploy)})
		if got, err := scripts(dir); err == nil || !strings.Contains(err.Error(), "wrangler deploy") {
			t.Errorf("%s: %+v %v", deploy, got, err)
		}
	}
	dir := t.TempDir()
	if got, err := scripts(dir); err != nil || !reflect.DeepEqual(got, recipe{}) {
		t.Errorf("without package.json: %+v %v", got, err)
	}
	write(t, dir, map[string]string{"package.json": `{"devDependencies":{"vite":"1"}}`, "package-lock.json": "{}"})
	if got, _ := scripts(dir); got.Packages != "npm ci" {
		t.Errorf("with a lock file: %+v", got)
	}
	os.Mkdir(filepath.Join(dir, "node_modules"), 0o755)
	if r, err := scripts(dir); err != nil || r.Packages != "npm ci" {
		t.Errorf("npm was stopped halfway: %+v %v", r, err)
	}
	write(t, dir, map[string]string{"node_modules/.package-lock.json": "{}"})
	if got, _ := scripts(dir); got.Packages != "" {
		t.Errorf("they are there: %+v", got)
	}
	os.RemoveAll(filepath.Join(dir, "node_modules"))
	os.Rename(filepath.Join(dir, "package-lock.json"), filepath.Join(dir, "pnpm-lock.yaml"))
	if _, err := scripts(dir); err == nil {
		t.Error("pnpm's packages can't come from npm")
	}
	write(t, dir, map[string]string{"package.json": "{"})
	if _, err := scripts(dir); err == nil {
		t.Error("a broken package.json")
	}
}

func TestWarnings(t *testing.T) {
	t.Parallel()
	workers := []cloudflare.Worker{{Name: "shop", Hosts: []string{"shop.example.org", "www.shop.xyz"}}, {Name: "blog", Hosts: []string{"blog.example.org"}}, {Name: "lost"}}
	blog := catalog.Project{Name: "Writing", Worker: "blog", Status: "live"}
	both := []string{"shop.example.org", "www.shop.xyz"}
	for _, c := range []struct {
		what  string
		own   catalog.Project
		s     box.Settings
		taken []string
		want  []string // a part of each
	}{
		{"live, as before", catalog.Project{Name: "Shop", Status: "live"}, box.Settings{Name: "shop", Hosts: both}, nil, nil},
		{"new", catalog.Project{Name: "iss", Status: "active"}, box.Settings{Name: "iss", Hosts: []string{"iss.example.org"}}, nil, nil},
		{"new, with another name", catalog.Project{Name: "iss", Status: "active"}, box.Settings{Name: "station"}, nil, nil},
		{"there already", catalog.Project{Name: "shop", Status: "active"}, box.Settings{Name: "shop", Hosts: both}, nil, []string{"already a Worker shop"}},
		{"there already, another name", catalog.Project{Name: "x", Status: "live"}, box.Settings{Name: "lost"}, nil, []string{"already a Worker lost"}},
		{"a new name", catalog.Project{Name: "shop", Status: "live"}, box.Settings{Name: "store"}, nil, []string{"was the Worker shop until now, and its settings say store. shop stays online"}},
		{"another project's", catalog.Project{Name: "copy", Status: "active"}, box.Settings{Name: "blog", Hosts: []string{"blog.example.org"}}, nil, []string{"blog is the Worker of your project Writing"}},
		{"another Worker's address", catalog.Project{Name: "iss", Status: "active"}, box.Settings{Name: "iss", Hosts: []string{"blog.example.org"}}, nil, []string{"blog.example.org leads to the Worker blog now"}},
		{"an address in use elsewhere", catalog.Project{Name: "iss", Status: "active"}, box.Settings{Name: "iss", Hosts: []string{"nas.example.org"}}, []string{"nas.example.org"}, []string{"nas.example.org leads to something else"}},
		{"an address less", catalog.Project{Name: "shop", Status: "live"}, box.Settings{Name: "shop", Hosts: both[:1]}, nil, []string{"www.shop.xyz leads here now, but isn't in the settings"}},
		{"no addresses: they stay", catalog.Project{Name: "shop", Status: "live"}, box.Settings{Name: "shop"}, nil, nil},
	} {
		got := warnings(c.own, []catalog.Project{blog, {Name: "Lost", Status: "idea"}, c.own}, c.s, workers, c.taken)
		ok := len(got) == len(c.want)
		for i := range got {
			ok = ok && strings.Contains(got[i], c.want[i])
		}
		if !ok {
			t.Errorf("%s: %q", c.what, got)
		}
	}
}

// boxes does nothing but keep what it was asked.
type boxes struct {
	settings  box.Settings
	built     *box.Settings // after a build
	meanwhile func()        // during the build
	uploading func()
	ran       []string
	fail      map[string]error
	hang      string
	hung      chan struct{}
	up        box.Upload
	says      string // wrangler, during the upload
}

func (b *boxes) Settings(context.Context, string, string) (box.Settings, error) {
	return b.settings, b.fail["settings"]
}
func (b *boxes) Run(ctx context.Context, name, script string, out io.Writer) error {
	b.ran = append(b.ran, script)
	fmt.Fprintf(out, "\x1b[32mdoing\x1b[0m %s\r\n", script)
	if b.hang == script {
		close(b.hung)
		<-ctx.Done()
		return context.Cause(ctx)
	}
	if b.meanwhile != nil && script == "npm run build" {
		b.meanwhile()
	}
	if b.built != nil && script == "npm run build" {
		b.settings = *b.built
	}
	return b.fail[script]
}
func (b *boxes) Upload(ctx context.Context, name string, u box.Upload, out io.Writer) (string, error) {
	b.ran, b.up = append(b.ran, "upload"), u
	io.WriteString(out, b.says)
	if b.uploading != nil {
		b.uploading()
	}
	if b.hang == "upload" {
		close(b.hung)
		<-ctx.Done()
	}
	return "v1", b.fail["upload"]
}

type bench struct {
	*Deployer
	boxes *boxes
	cf    *standin.Cloudflare
	asked int
	site  scan.Site
}

// setup has a project "shop" that was never online, with tests and a build.
func setup(t *testing.T) *bench {
	t.Helper()
	b := &bench{cf: standin.New(token), site: scan.Site{Up: true, Code: 200}}
	srv := httptest.NewServer(b.cf)
	t.Cleanup(srv.Close)
	store, err := catalog.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	store.Save(catalog.Project{Name: "shop", Status: "active", Kind: "site"})
	b.boxes = &boxes{settings: box.Settings{Name: "shop", Hosts: []string{"shop.example.org"}}, fail: map[string]error{}, hung: make(chan struct{})}
	cloud := &cloudflare.Cloud{File: filepath.Join(t.TempDir(), "token"), Base: srv.URL + "/client/v4"}
	if err := cloud.Save(t.Context(), token); err != nil {
		t.Fatal(err)
	}
	b.Deployer = &Deployer{Root: t.TempDir(), Data: t.TempDir(), Links: "ns", Store: store, Cloud: cloud, Boxes: b.boxes, pause: time.Millisecond,
		Lookup: func(context.Context, string) ([]string, error) {
			if slices.Contains(b.boxes.ran, "upload") {
				return []string{"192.0.2.1"}, nil
			}
			return nil, &net.DNSError{IsNotFound: true}
		},
		Site: func(_ context.Context, url string) scan.Site { b.asked++; return b.site }}
	write(t, b.Root, map[string]string{"shop/wrangler.jsonc": "{}", "shop/package.json": `{"scripts":{"test":"vitest","build":"make","deploy":"npm run build && wrangler deploy"},"dependencies":{"a":"1"}}`, "shop/package-lock.json": "{}"})
	return b
}

func (b *bench) deploy(t *testing.T, change func(*Order)) Job {
	t.Helper()
	p, err := b.Plan(t.Context(), "shop")
	if err != nil {
		t.Fatal(err)
	}
	o := Order{Seen: p.ID}
	if change != nil {
		change(&o)
	}
	b.Start(context.Background(), "shop", o)
	return b.wait(t)
}

func (b *bench) wait(t *testing.T) Job {
	t.Helper()
	b.mu.Lock()
	done := b.jobs["shop"].done
	b.mu.Unlock()
	select {
	case <-done:
	case <-time.After(20 * time.Second):
		t.Fatal("it doesn't end")
	}
	j, _ := b.Job("shop")
	return j
}

func (j Job) states() string {
	var out []string
	for _, s := range j.Steps {
		out = append(out, s.Name+":"+s.State)
	}
	return strings.Join(out, " ")
}

func (b *bench) shop() catalog.Project {
	all, _ := b.Store.List()
	return all[slices.IndexFunc(all, func(p catalog.Project) bool { return p.Name == "shop" })]
}

func TestDeploy(t *testing.T) {
	t.Parallel()
	b := setup(t)
	if _, ok := b.Job("shop"); ok {
		t.Error("a job before there was one")
	}
	p, err := b.Plan(t.Context(), "shop")
	if err != nil || p.Worker != "shop" || strings.Join(p.Addresses, " ") != "shop.example.org" || p.Online != nil || len(p.Warnings) > 0 ||
		strings.Join(p.Steps, ", ") != "Packages, Tests, Build, Upload, The site answers" || len(p.Notes) != 1 {
		t.Fatalf("%+v %v", p, err)
	}
	if again, _ := b.Plan(t.Context(), "shop"); again.ID != p.ID {
		t.Error("the same plan has another ID")
	}
	if len(b.boxes.ran) > 0 {
		t.Errorf("looking ran %v", b.boxes.ran)
	}
	j := b.deploy(t, nil)
	if !j.Ended || !j.Online || j.Error != "" || j.Note != "" || j.Address != "https://shop.example.org/" ||
		j.states() != "Look once more:done Packages:done Tests:done Build:done Upload:done The site answers:done" {
		t.Errorf("%+v", j)
	}
	if got := strings.Join(b.boxes.ran, ", "); got != "npm ci, npm test, npm run build, upload" {
		t.Error(got)
	}
	if !strings.Contains(j.Output, "$ npm test\ndoing npm test\n") || strings.Contains(j.Output, "\x1b") || strings.Contains(j.Output, token) {
		t.Errorf("%q", j.Output)
	}
	if u := b.boxes.up; u.Settings.Name != "shop" || u.Token != token || u.Account != standin.Account || !u.Strict || u.Message == "" || !strings.HasPrefix(u.API, "http://127.0.0.1:") {
		t.Errorf("%+v", u)
	}
	if p := b.shop(); p.Status != "live" || p.Domain != "shop.example.org" || p.Worker != "" {
		t.Errorf("the catalog: %+v", p)
	}
}

func TestDeployStops(t *testing.T) {
	t.Parallel()
	renamed := box.Settings{Name: "blog", Hosts: []string{"shop.example.org"}}
	elsewhere := box.Settings{Name: "shop", Hosts: []string{"shop.example.org", "www.example.org"}}
	leaky := box.Settings{Name: "shop", Hosts: []string{"shop.example.org"}, Leaks: []string{"dist/.env"}}
	for _, c := range []struct {
		what   string
		change func(*bench)
		order  func(*Order)
		offer  string
		err    string
		states string
	}{
		{"another plan was seen", nil, func(o *Order) { o.Seen = "x" }, OfferLook, "changed since you looked", "Look once more:failed"},
		{"the tests fail", func(b *bench) { b.boxes.fail["npm test"] = box.Failed(1) }, nil, OfferNoTests, "tests failed", "Look once more:done Packages:done Tests:failed Build: Upload: The site answers:"},
		{"the tests can't run", func(b *bench) { b.boxes.fail["npm test"] = errors.New("no network") }, nil, "", "no network", "Look once more:done Packages:done Tests:failed Build: Upload: The site answers:"},
		{"the build fails", func(b *bench) { b.boxes.fail["npm run build"] = box.Failed(2) }, nil, "", "build failed", "Look once more:done Packages:done Tests:done Build:failed Upload: The site answers:"},
		{"the build changes the name", func(b *bench) { b.boxes.built = &renamed }, nil, OfferLook, "the Worker blog", "Look once more:done Packages:done Tests:done Build:failed Upload: The site answers:"},
		{"the build adds an address", func(b *bench) { b.boxes.built = &elsewhere }, nil, OfferLook, "at shop.example.org, www.example.org", "Look once more:done Packages:done Tests:done Build:failed Upload: The site answers:"},
		{"the build puts a secret there", func(b *bench) { b.boxes.built = &leaky }, nil, "", "dist/.env", "Look once more:done Packages:done Tests:done Build:failed Upload: The site answers:"},
		{"it was changed at Cloudflare", func(b *bench) { b.boxes.fail["upload"] = box.ErrDiffers }, nil, OfferOverwrite, "changed this Worker", "Look once more:done Packages:done Tests:done Build:done Upload:failed The site answers:"},
		{"the settings change last", func(b *bench) { b.boxes.fail["upload"] = box.ErrMoved }, nil, OfferLook, "just before the upload", "Look once more:done Packages:done Tests:done Build:done Upload:failed The site answers:"},
		{"wrangler can't bundle it", func(b *bench) { b.boxes.fail["upload"] = errors.New("Build failed") }, nil, "", "Build failed. Nothing went online", "Look once more:done Packages:done Tests:done Build:done Upload:failed The site answers:"},
		{"the upload fails", func(b *bench) { b.boxes.fail["upload"], b.boxes.says = errors.New("no space"), "Total Upload: 1 KiB\n" }, nil, "", "may be online", "Look once more:done Packages:done Tests:done Build:done Upload:failed The site answers:"},
	} {
		t.Run(c.what, func(t *testing.T) {
			t.Parallel()
			b := setup(t)
			if c.change != nil {
				c.change(b)
			}
			j := b.deploy(t, c.order)
			if !j.Ended || j.Online || j.Offer != c.offer || !strings.Contains(j.Error, c.err) || j.states() != c.states {
				t.Errorf("%+v\n%s", j, j.states())
			}
			if p := b.shop(); p.Status != "active" || p.Domain != "" {
				t.Errorf("the catalog says it's online: %+v", p)
			}
			if up := slices.Contains(b.boxes.ran, "upload"); up != strings.Contains(c.states, "Upload:failed") {
				t.Errorf("ran %v", b.boxes.ran)
			}
		})
	}
}

// What goes online is the commit that the owner saw.
func TestDeployWhatWasSeen(t *testing.T) {
	t.Parallel()
	b := setup(t)
	sh := func(script string) {
		t.Helper()
		cmd := exec.Command("sh", "-ec", script)
		cmd.Dir = filepath.Join(b.Root, "shop")
		cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_AUTHOR_NAME=a", "GIT_AUTHOR_EMAIL=a@example.com", "GIT_COMMITTER_NAME=a", "GIT_COMMITTER_EMAIL=a@example.com")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%v %s", err, out)
		}
	}
	sh("git init -q -b main; git add .; git commit -qm one")
	if j := b.deploy(t, nil); !j.Online || !strings.HasSuffix(b.boxes.up.Message, " one") || j.Note != "" {
		t.Errorf("%+v %q", j, b.boxes.up.Message)
	}
	b.boxes.meanwhile = func() { sh("echo x >new") }
	if j := b.deploy(t, nil); !j.Online || !strings.HasSuffix(b.boxes.up.Message, " one + changes") {
		t.Errorf("with changes: %+v %q", j, b.boxes.up.Message)
	}
	b.boxes.ran, b.boxes.meanwhile = nil, func() { sh("git add .; git commit -qm two") }
	if j := b.deploy(t, nil); j.Online || j.Offer != OfferLook || !strings.Contains(j.Error, " two") || slices.Contains(b.boxes.ran, "upload") {
		t.Errorf("a commit during the build: %+v %v", j, b.boxes.ran)
	}
	b.boxes.meanwhile, b.boxes.uploading = nil, func() { sh("git commit -q --allow-empty -m three") }
	if j := b.deploy(t, nil); !j.Online || !strings.Contains(j.Note, "during the upload") {
		t.Errorf("a commit during the upload: %+v", j)
	}
}

// The list has an address from when the project was made, but it goes online at
// another one.
func TestLostAddress(t *testing.T) {
	t.Parallel()
	for _, c := range []struct{ there, want string }{{"", "shop.owner.workers.dev"}, {"planned.example.org", "planned.example.org"}} {
		b := setup(t)
		b.boxes.settings = box.Settings{Name: "shop", Dev: true}
		b.Store.Edit("shop", func(p *catalog.Project) error { p.Domain = "planned.example.org"; return nil })
		look := b.Lookup
		b.Lookup = func(ctx context.Context, host string) ([]string, error) {
			if host == "planned.example.org" && c.there == "" {
				return nil, &net.DNSError{IsNotFound: true}
			} else if host == c.there {
				return []string{"192.0.2.1"}, nil // set up at Cloudflare by hand
			}
			return look(ctx, host)
		}
		if j := b.deploy(t, nil); !j.Online || b.shop().Domain != c.want {
			t.Errorf("%q: %+v, the list has %s", c.there, j, b.shop().Domain)
		}
	}
}

// A folder that isn't in the catalog yet gets there by going online.
func TestDeployNewFolder(t *testing.T) {
	t.Parallel()
	b := setup(t)
	if err := os.Rename(filepath.Join(b.Root, "shop"), filepath.Join(b.Root, "fresh")); err != nil {
		t.Fatal(err)
	}
	p, err := b.Plan(t.Context(), "fresh")
	if err != nil {
		t.Fatal(err)
	}
	b.Start(context.Background(), "fresh", Order{Seen: p.ID})
	<-b.jobs["fresh"].done
	j, _ := b.Job("fresh")
	all, _ := b.Store.List()
	i := slices.IndexFunc(all, func(p catalog.Project) bool { return p.Name == "fresh" })
	if !j.Online || j.Note != "" || i < 0 || all[i].Status != "live" || all[i].Kind != "site" {
		t.Errorf("%+v %+v", j, all)
	}
}

func TestDeployAnyway(t *testing.T) {
	t.Parallel()
	b := setup(t)
	b.boxes.fail["npm test"] = box.Failed(1)
	j := b.deploy(t, func(o *Order) { o.NoTests, o.Overwrite = true, true })
	if !j.Online || !strings.Contains(j.states(), "Tests:skipped") || slices.Contains(b.boxes.ran, "npm test") || b.boxes.up.Strict {
		t.Errorf("%+v %v", j, b.boxes.ran)
	}
}

// Between the build and the upload there is no program that Stop could end.
func TestStopJustBefore(t *testing.T) {
	t.Parallel()
	b := setup(t)
	b.boxes.meanwhile = func() {
		if b.Busy() != "shop" {
			t.Errorf("being deployed: %q", b.Busy())
		}
		b.Stop("shop")
	}
	if j := b.deploy(t, nil); j.Online || j.Fixed || j.Error != errStopped.Error() || slices.Contains(b.boxes.ran, "upload") {
		t.Errorf("%+v %v", j, b.boxes.ran)
	}
}

func TestTwiceAtOnce(t *testing.T) {
	t.Parallel()
	b := setup(t)
	p, _ := b.Plan(t.Context(), "shop")
	b.boxes.meanwhile = func() { b.Start(context.Background(), "shop", Order{Seen: p.ID}) }
	b.deploy(t, nil)
	if j := b.wait(t); !j.Online || strings.Join(b.boxes.ran, ", ") != "npm ci, npm test, npm run build, upload" {
		t.Errorf("%+v %v", j, b.boxes.ran)
	}
}

func TestStop(t *testing.T) {
	t.Parallel()
	b := setup(t)
	if err := b.Stop("shop"); err != nil {
		t.Errorf("nothing to stop: %v", err)
	}
	b.boxes.hang = "npm run build"
	p, _ := b.Plan(t.Context(), "shop")
	b.Start(context.Background(), "shop", Order{Seen: p.ID})
	<-b.boxes.hung
	b.Start(context.Background(), "shop", Order{Seen: p.ID}) // a second window
	if err := b.Stop("shop"); err != nil {
		t.Error(err)
	}
	if j := b.wait(t); j.Error != errStopped.Error() || j.Offer != "" || slices.Contains(b.boxes.ran, "upload") || len(b.boxes.ran) != 3 {
		t.Errorf("%+v %v", j, b.boxes.ran)
	}

	// Afterwards it can start again. On its way to Cloudflare it can't be stopped.
	b.boxes.hang, b.boxes.hung = "upload", make(chan struct{})
	b.Start(context.Background(), "shop", Order{Seen: p.ID})
	<-b.boxes.hung
	if err := b.Stop("shop"); err == nil {
		t.Error("stopped halfway")
	}
	if j, _ := b.Job("shop"); !j.Fixed || j.Ended {
		t.Errorf("%+v", j)
	}
}

func TestSiteAfterwards(t *testing.T) {
	t.Parallel()
	b := setup(t)
	if b.Busy() != "" {
		t.Error("nothing is being deployed yet")
	}
	b.site = scan.Site{Code: 530}
	if j := b.deploy(t, nil); !j.Online || j.Error != "" || !strings.Contains(j.Note, "error 530") {
		t.Errorf("%+v", j)
	}
	b = setup(t)
	b.boxes.settings = box.Settings{Name: "Other", Dev: true}
	b.Lookup = func(context.Context, string) ([]string, error) { return []string{"192.0.2.1"}, nil }
	if j := b.deploy(t, nil); j.Address != "https://Other.owner.workers.dev/" || b.shop().Worker != "Other" || b.shop().Domain != "other.owner.workers.dev" {
		t.Errorf("below workers.dev: %+v %+v", j, b.shop())
	}
	b = setup(t)
	b.boxes.settings = box.Settings{Name: "shop", Routes: []string{"example.org/shop/*"}}
	if j := b.deploy(t, nil); !j.Online || j.Address != "" || b.asked != 0 || !strings.HasSuffix(j.states(), "Upload:done") {
		t.Errorf("only a route: %+v", j)
	}
	// A new name isn't there at first, and then has no certificate.
	b = setup(t)
	looks := 0
	b.Lookup = func(context.Context, string) ([]string, error) {
		if looks++; looks < 4 {
			return nil, &net.DNSError{IsNotFound: true}
		}
		return []string{"192.0.2.1"}, nil
	}
	b.Site = func(context.Context, string) scan.Site { b.asked++; return scan.Site{Up: b.asked > 3} }
	if j := b.deploy(t, nil); j.Note != "" || b.asked != 4 {
		t.Errorf("asked %d times: %+v", b.asked, j)
	}
}

func TestPlanRefuses(t *testing.T) {
	t.Parallel()
	for what, c := range map[string]struct {
		change func(*bench)
		says   string
	}{
		"no settings":        {func(b *bench) { os.Remove(filepath.Join(b.Root, "shop/wrangler.jsonc")) }, "wrangler.jsonc"},
		"another account":    {func(b *bench) { b.boxes.settings.Account = "x" }, "another Cloudflare account"},
		"a build command":    {func(b *bench) { b.boxes.settings.Build = "make" }, `"make"`},
		"files that show":    {func(b *bench) { b.boxes.settings.Leaks = []string{".git", ".dev.vars"} }, ".git, .dev.vars"},
		"no name":            {func(b *bench) { b.boxes.settings.Name = "" }, "called"},
		"Cloudflare is away": {func(b *bench) { b.cf.Break("workers/scripts") }, "Cloudflare says"},
		"no token":           {func(b *bench) { os.Remove(b.Cloud.(*cloudflare.Cloud).File) }, cloudflare.ErrNoToken.Error()},
	} {
		b := setup(t)
		c.change(b)
		if p, err := b.Plan(t.Context(), "shop"); err == nil || !strings.Contains(err.Error(), c.says) {
			t.Errorf("%s: %+v %v", what, p, err)
		}
	}
	b := setup(t)
	if _, err := b.Plan(t.Context(), "../shop"); err == nil {
		t.Error("outside the projects")
	}
}

func TestPlanSeesWhatIsThere(t *testing.T) {
	t.Parallel()
	b := setup(t)
	first, _ := b.Plan(t.Context(), "shop")
	b.cf.Put("other", standin.Worker{}, "shop.example.org")
	b.cf.Put("shop", standin.Worker{Modified: time.Now()}, "old.example.org")
	p, err := b.Plan(t.Context(), "shop")
	if err != nil || p.ID == first.ID || p.Online == nil || len(p.Warnings) != 3 {
		t.Errorf("%+v %v", p, err)
	}
	b = setup(t)
	b.Lookup = func(context.Context, string) ([]string, error) { return nil, &net.DNSError{IsTimeout: true} }
	if p, err = b.Plan(t.Context(), "shop"); err != nil || !strings.Contains(strings.Join(p.Warnings, " "), "It couldn't be asked whether shop.example.org") {
		t.Errorf("without DNS: %+v %v", p, err)
	}

	// A commit that the owner didn't see isn't in their yes.
	b = setup(t)
	sh := func(args ...string) {
		cmd := exec.Command("git", append([]string{"-C", filepath.Join(b.Root, "shop"), "-c", "user.name=T", "-c", "user.email=t@example.com"}, args...)...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%v %s", err, out)
		}
	}
	sh("init", "-q")
	sh("commit", "-q", "--allow-empty", "-m", "the good one")
	first, _ = b.Plan(t.Context(), "shop")
	sh("commit", "-q", "--allow-empty", "-m", "half done")
	if p, _ = b.Plan(t.Context(), "shop"); p.ID == first.ID || !strings.HasSuffix(first.Commit, "the good one") || len(p.Notes) != 0 {
		t.Errorf("%+v", p)
	}
	sh("config", "core.hooksPath", ".husky")
	if p, _ = b.Plan(t.Context(), "shop"); len(p.Notes) != 1 || !strings.Contains(p.Notes[0], "Git isn't run here") {
		t.Errorf("%q", p.Notes)
	}

	b = setup(t)
	b.Lookup = func(_ context.Context, h string) ([]string, error) { return []string{"192.0.2.9"}, nil }
	if p, err = b.Plan(t.Context(), "shop"); err != nil || len(p.Warnings) != 1 || !strings.Contains(p.Warnings[0], "something else") {
		t.Errorf("%+v %v", p, err)
	}
}

func TestLinks(t *testing.T) {
	t.Parallel()
	b, ctx := setup(t), t.Context()
	get := func() string { return b.cf.Get("ns", "links") }
	none := &Deployer{Cloud: b.Cloud, Data: b.Data}
	if _, err := none.AddLink(ctx, Link{"Shop", "https://shop.example.org/"}); err == nil || !strings.Contains(err.Error(), "no front page") {
		t.Errorf("without a front page: %v", err)
	}
	if l, err := b.FrontPage(ctx); err != nil || len(l) != 0 {
		t.Errorf("none yet: %v %v", l, err)
	}
	const before = `[{"title":"Blog","url":"https://blog.example.org","note":"5 > 3 & \"new\""},{"url":"https://x.example.org","title":"X","colour":7},"odd"]`
	b.cf.Set("ns", "links", before)
	l, err := b.AddLink(ctx, Link{" Shop ż ", "https://shop.example.org/"})
	if err != nil || len(l) != 3 || l[0].Title != "Blog" || l[2] != (Link{"Shop ż", "https://shop.example.org/"}) {
		t.Fatalf("%v %v", l, err)
	}
	for _, s := range []string{`"note": "5 > 3 & \"new\""`, `"colour": 7`, `"odd"`, `"title": "Shop ż"`} {
		if !strings.Contains(get(), s) {
			t.Errorf("%s is missing in %s", s, get())
		}
	}
	saved, _ := filepath.Glob(filepath.Join(b.Data, "backups/links/*.json"))
	if len(saved) != 1 {
		t.Fatalf("copies: %v", saved)
	}
	if was, _ := os.ReadFile(saved[0]); string(was) != before {
		t.Errorf("the copy: %s", was)
	}
	if l, err = b.AddLink(ctx, Link{"The shop", "https://shop.example.org"}); err != nil || len(l) != 3 || l[2].Title != "The shop" || strings.Count(get(), "shop.example.org") != 1 {
		t.Errorf("twice: %v %v", l, err)
	}
	// KV may still give what was there before the last change.
	b.cf.Set("ns", "links", string(b.wrote.before[len(b.wrote.before)-1]))
	if l, err = b.AddLink(ctx, Link{"New", "https://new.example.org/"}); err != nil || len(l) != 4 || l[2].Title != "The shop" {
		t.Errorf("the change before got lost: %v %v", l, err)
	}
	if l, err = b.RemoveLink(ctx, "https://SHOP.example.org/"); err != nil || len(l) != 3 || strings.Contains(get(), "shop") {
		t.Errorf("taken off: %v %v", l, err)
	}
	// Also what was there before several changes.
	start := get()
	for _, x := range []string{"a", "b", "c"} {
		if _, err := b.AddLink(ctx, Link{x, "https://" + x + ".example.org"}); err != nil {
			t.Error(err)
		}
		b.cf.Set("ns", "links", start)
	}
	if l, err = b.FrontPage(ctx); err != nil || len(l) != 6 || l[3].Title != "a" || l[5].Title != "c" {
		t.Errorf("one after the other: %v %v", l, err)
	}
	for _, bad := range []Link{{"", "https://a.xyz"}, {"x", "http://a.xyz"}, {"x", "javascript:alert(1)"}, {"x", "https://"}, {"a\nb", "https://a.xyz"}, {strings.Repeat("x", 81), "https://a.xyz"}} {
		if _, err := b.AddLink(ctx, bad); err == nil {
			t.Errorf("taken: %+v", bad)
		}
	}
	for _, odd := range []string{`{"a":1}`, `oops`, ``} {
		b.wrote = written{}
		b.cf.Set("ns", "links", odd)
		if _, err := b.AddLink(ctx, Link{"x", "https://a.xyz"}); err == nil || get() != odd {
			t.Errorf("%q was overwritten with %s", odd, get())
		}
	}
	for range copies + 5 {
		b.keep([]byte("x"))
		time.Sleep(time.Millisecond)
	}
	if saved, _ = filepath.Glob(filepath.Join(b.Data, "backups/links/*.json")); len(saved) != copies {
		t.Errorf("%d copies", len(saved))
	}
}

func TestStrays(t *testing.T) {
	t.Parallel()
	got := Strays([]cloudflare.Worker{{Name: "shop"}, {Name: "blog"}, {Name: "fern", Hosts: []string{"fern.example.org"}}, {Name: "elk"}},
		[]catalog.Project{{Name: "Shop"}, {Name: "w", Worker: "blog"}, {Name: "garden", Domain: "fern.example.org"}, {Name: "y"}})
	if len(got) != 1 || got[0].Name != "elk" {
		t.Errorf("%+v", got)
	}
}
