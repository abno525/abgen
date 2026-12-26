package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"time"

	"github.com/abno525/abgen/internal/box"
	"github.com/abno525/abgen/internal/catalog"
	"github.com/abno525/abgen/internal/cloudflare"
	"github.com/abno525/abgen/internal/create"
	"github.com/abno525/abgen/internal/deploy"
	"github.com/abno525/abgen/internal/machines"
	"github.com/abno525/abgen/internal/names"
	"github.com/abno525/abgen/internal/notify"
	"github.com/abno525/abgen/internal/pictures"
	"github.com/abno525/abgen/internal/push"
	"github.com/abno525/abgen/internal/scan"
	"github.com/abno525/abgen/internal/service"
	"github.com/abno525/abgen/internal/settings"
	"github.com/abno525/abgen/internal/setup"
	"github.com/abno525/abgen/internal/trash"
	"github.com/abno525/abgen/internal/web"
)

// panel puts abgen's parts together, and again when the owner changes a setting
// that they depend on.
type panel struct {
	home, keys, data, ssh, trash string
	cloudflare, deepseek         string // other addresses, for tests
	port                         int

	now atomic.Pointer[http.Handler]

	mu       sync.Mutex // one change at a time
	set      settings.Settings
	first    bool   // the owner hasn't seen the settings yet
	own      string // where the list and the conversations for the folder of projects are
	list     string // the folder that store is
	store    *catalog.Store
	maker    *create.Maker
	ctx      context.Context
	cloud    *cloudflare.Cloud
	setup    *setup.Setup
	boxes    *box.Boxes
	machines *machines.Machines
	deployer *deploy.Deployer
	notes    *notify.Watcher
	quiet    func() // ends the notes on the desktop
}

func (p *panel) file() string    { return filepath.Join(p.keys, "settings.toml") }
func (p *panel) address() string { return fmt.Sprintf("http://abgen.localhost:%d/", p.port) }

// catalog is the folder with the list. own is what place says.
func (p *panel) catalog(s settings.Settings, own string) string {
	return cmp.Or(s.Catalog, filepath.Join(own, "catalog"))
}

func (p *panel) ServeHTTP(w http.ResponseWriter, r *http.Request) { (*p.now.Load()).ServeHTTP(w, r) }

// answers: a panel runs already, maybe since the login.
func (p *panel) answers() bool {
	req, err := http.NewRequest(http.MethodGet, fmt.Sprintf("http://127.0.0.1:%d/api/settings", p.port), nil)
	if err != nil {
		return false
	}
	req.Host = fmt.Sprintf("abgen.localhost:%d", p.port)
	res, err := (&http.Client{Timeout: 3 * time.Second}).Do(req)
	if err != nil {
		return false
	}
	res.Body.Close()
	return res.StatusCode == http.StatusOK
}

func (p *panel) start(ctx context.Context, s settings.Settings, first bool) error {
	p.ctx, p.first = ctx, first
	p.cloud = &cloudflare.Cloud{File: filepath.Join(p.keys, "cloudflare-token"), Base: p.cloudflare}
	p.setup = &setup.Setup{Home: p.home, Keys: p.keys, Cloud: p.cloud, DeepSeek: p.deepseek}
	return p.build(s)
}

// build makes the parts for these settings, and lets them answer from now on.
func (p *panel) build(s settings.Settings) error {
	own, err := p.place(s.Projects, true)
	if err != nil {
		return err
	}
	if list := p.catalog(s, own); list != p.list { // one store for all: it lets one change happen at a time
		store, err := catalog.Open(list)
		if err != nil {
			return err
		}
		p.list, p.store = list, store
	}
	p.own = own
	if p.boxes == nil || s.Projects != p.set.Projects {
		p.work(s)
	}
	p.maker = &create.Maker{Root: s.Projects, Domain: s.Domain, Store: p.store, Lookup: names.Lookup, Workers: p.workers}
	front := "" // the page that has links to the others
	if s.Links != "" {
		front = s.Domain
	}
	h := web.Handler(web.Parts{
		Store: p.store, Port: p.port, Front: front, Boxes: p.boxes, Machines: p.machines, Deployer: p.deployer, Cloud: p.cloud, Notes: p.notes,
		Setup: p.setup, Owner: p, Start: service.Login{Home: p.home},
		Pictures: pictures.Open(filepath.Join(own, "pictures")),
		Pusher:   &push.Pusher{Root: s.Projects, Keys: p.keys},
		Scan: func(ctx context.Context, projects []catalog.Project) scan.Result {
			return scan.All(ctx, s.Projects, projects, http.DefaultClient)
		},
		Look: func(ctx context.Context, project catalog.Project) scan.Entry {
			return scan.One(ctx, s.Projects, project, http.DefaultClient)
		},
		Maker: p.maker,
		Room:  func(name string) error { return trash.Ready(p.trash, filepath.Join(s.Projects, name)) },
		Away:  func(path string) error { return trash.Put(p.trash, path) },
	})
	p.set = s
	p.now.Store(&h)
	return nil
}

// work makes the parts that know what goes on in the projects. They stay as long
// as the folder does.
func (p *panel) work(s settings.Settings) {
	run := filepath.Join(p.data, "run")
	if dir := os.Getenv("XDG_RUNTIME_DIR"); dir != "" {
		run = filepath.Join(dir, "abgen")
	}
	store := p.store
	boxes := &box.Boxes{Root: s.Projects, Data: p.own, Catalog: p.list, Keys: p.keys, Home: p.home,
		GitHub: func(project string) string { return store.Get(project).GitHub }}
	far := &machines.Machines{File: filepath.Join(p.own, "ssh.json"), Config: p.ssh, Run: run, Home: p.home, Root: s.Projects, Inside: boxes}
	p.boxes, p.machines = boxes, far
	go boxes.List(p.ctx) // those that are still open need this panel for their memory
	p.deployer = &deploy.Deployer{Root: s.Projects, Data: p.data, Links: s.Links, Store: p.store, Cloud: p.cloud, Boxes: boxes, Lookup: names.Lookup,
		Site: func(ctx context.Context, url string) scan.Site { return scan.CheckSite(ctx, http.DefaultClient, url) }}
	p.notes = &notify.Watcher{
		Agents: func() []box.State { return append(boxes.Agents(), far.Agents()...) },
		Show:   notify.Desktop,
		Open:   func(project, token string) { notify.Browser(p.address()+"?note#"+url.PathEscape(project), token) },
		File:   filepath.Join(p.data, "quiet"),
	}
	if p.quiet != nil {
		p.quiet()
	}
	ctx, stop := context.WithCancel(p.ctx)
	ended, notes := make(chan struct{}), p.notes
	go func() {
		defer close(ended)
		notes.Run(ctx)
	}()
	p.quiet = func() { stop(); <-ended }
}

func (p *panel) workers(ctx context.Context) ([]string, error) {
	all, err := p.cloud.Workers(ctx)
	var names []string
	for _, w := range all {
		names = append(names, w.Name)
	}
	return names, err
}

// end takes the notes away: nobody would be there for a click.
func (p *panel) end() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.quiet()
}

func (p *panel) Settings() web.Settings {
	p.mu.Lock()
	defer p.mu.Unlock()
	return web.Settings{Projects: settings.Short(p.set.Projects, p.home), Domain: p.set.Domain, First: p.first}
}

func (p *panel) Change(ctx context.Context, projects, domain string) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	// The file may have changed since abgen started. What the page doesn't show
	// stays as it is there.
	kept, first, err := settings.Read(p.file(), p.home)
	if err != nil {
		return fmt.Errorf("there is a mistake in your settings, so nothing was changed. Correct it first: %w", err)
	}
	s := p.set
	if first || projects != settings.Short(p.set.Projects, p.home) { // -root takes any folder, the file doesn't
		if s.Projects, err = settings.Folder(projects, p.home); err != nil {
			return err
		}
	}
	if s.Domain, err = settings.Domain(domain); err != nil {
		return err
	}
	if s.Projects != p.set.Projects {
		if name := p.deployer.Busy(); name != "" {
			return fmt.Errorf("%s is being deployed. Wait until that is done", name)
		} else if p.boxes.Busy() {
			return errors.New("a project is being opened or stopped. Wait until that is done")
		} else if p.maker.Busy() {
			return errors.New("a project is being created. Wait until that is done")
		}
		open, err := p.boxes.List(ctx)
		if err != nil {
			return err
		} else if len(open) > 0 {
			return fmt.Errorf("%s is open. Stop all projects first, because they work in the folder that you have now", open[0].Name)
		}
	}
	if err := os.MkdirAll(s.Projects, 0o755); err != nil {
		return fmt.Errorf("the folder can't be made: %w", errors.Unwrap(err))
	}
	if first || s.Projects != p.set.Projects {
		kept.Projects = s.Projects
	}
	if first || s.Domain != p.set.Domain {
		kept.Domain = s.Domain
	}
	if err := settings.Save(p.file(), kept); err != nil {
		return err
	}
	p.first = false
	if s == p.set {
		return nil
	}
	return p.build(s)
}
