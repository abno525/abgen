// Package deploy puts a project online: it says first what will happen, then
// tests and builds in the project's container, and uploads from another one.
package deploy

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/abno525/abgen/internal/box"
	"github.com/abno525/abgen/internal/catalog"
	"github.com/abno525/abgen/internal/cloudflare"
	"github.com/abno525/abgen/internal/scan"
)

// Cloud is Cloudflare.
type Cloud interface {
	Key(ctx context.Context) (token, account string, err error)
	API() string
	Workers(ctx context.Context) ([]cloudflare.Worker, error)
	Subdomain(ctx context.Context) (string, error)
	Value(ctx context.Context, namespace, key string) ([]byte, error)
	Put(ctx context.Context, namespace, key string, value []byte) error
}

// Boxes runs what a deployment needs, apart from the PC.
type Boxes interface {
	Settings(ctx context.Context, name, env string) (box.Settings, error)
	Run(ctx context.Context, name, script string, out io.Writer) error
	Upload(ctx context.Context, name string, u box.Upload, out io.Writer) (version string, err error)
}

type Deployer struct {
	Root   string // the folder with the projects
	Data   string // for copies of the links before they are changed
	Links  string // the KV namespace with the links of the owner's front page, if there is one
	Store  *catalog.Store
	Cloud  Cloud
	Boxes  Boxes
	Lookup func(ctx context.Context, host string) ([]string, error)
	Site   func(ctx context.Context, url string) scan.Site

	mu    sync.Mutex
	jobs  map[string]*job // the last one of each project
	links sync.Mutex
	wrote written
	pause time.Duration // between two looks at a new site, if it isn't the usual one
}

// Plan is what will happen when the owner presses Deploy.
type Plan struct {
	ID        string     `json:"id"` // of just this
	Worker    string     `json:"worker"`
	Addresses []string   `json:"addresses"`
	Online    *time.Time `json:"online,omitempty"` // when the Worker changed last, if there is one
	Steps     []string   `json:"steps"`
	Commit    string     `json:"commit,omitempty"`
	Dirty     int        `json:"dirty,omitempty"`
	Warnings  []string   `json:"warnings,omitempty"` // each needs the owner's yes
	Notes     []string   `json:"notes,omitempty"`

	recipe   recipe
	settings box.Settings
	fresh    bool   // its first address leads nowhere yet
	domain   string // that the list has
}

const (
	packages = "Packages"
	tests    = "Tests"
	build    = "Build"
	upload   = "Upload"
	answer   = "The site answers"
)

// Plan looks at the project and at Cloudflare. It changes nothing.
func (d *Deployer) Plan(ctx context.Context, name string) (Plan, error) {
	var p Plan
	dir := filepath.Join(d.Root, name)
	if !catalog.ValidName(name) || !slices.ContainsFunc(scan.Settings, func(f string) bool { _, err := os.Lstat(filepath.Join(dir, f)); return err == nil }) {
		return p, fmt.Errorf("%s has no settings for a Cloudflare Worker (a file wrangler.jsonc)", name)
	}
	projects, err := d.Store.List()
	if err != nil {
		return p, err
	}
	own := catalog.Project{Name: name}
	for _, x := range projects {
		if x.Name == name {
			own = x
		}
	}
	if p.recipe, err = scripts(dir); err != nil {
		return p, err
	}
	_, account, err := d.Cloud.Key(ctx) // without a token nothing else is of use
	if err != nil {
		return p, err
	}
	var workers []cloudflare.Worker
	var git scan.Git
	var wg sync.WaitGroup
	var wrong error
	wg.Go(func() { p.settings, err = d.settings(ctx, name, p.recipe.Env, account) })
	wg.Go(func() { workers, wrong = d.Cloud.Workers(ctx) })
	wg.Go(func() { git, p.Commit = scan.ReadGit(ctx, dir), scan.Head(ctx, dir) })
	wg.Wait()
	if err := cmp.Or(err, wrong); err != nil {
		return p, err
	}
	s := p.settings
	p.Worker, p.Dirty, p.domain = s.Name, git.Dirty, own.Domain
	p.Addresses = append(slices.Clone(s.Hosts), s.Routes...)
	if s.Dev {
		below, err := d.Cloud.Subdomain(ctx)
		if err != nil {
			return p, err
		}
		p.Addresses = append(p.Addresses, s.Name+"."+below)
	}
	for _, w := range workers {
		if w.Name == s.Name {
			p.Online = &w.Modified
		}
	}
	taken, unknown := d.taken(ctx, s, workers)
	p.Warnings = warnings(own, projects, s, workers, taken)
	for _, h := range unknown {
		p.Warnings = append(p.Warnings, fmt.Sprintf("It couldn't be asked whether %s leads somewhere already. If it does, that would be replaced.", h))
	}
	p.fresh = len(s.Hosts) > 0 && owner(s.Hosts[0], workers) == "" || len(s.Hosts) == 0 && p.Online == nil
	p.Steps = p.recipe.steps()
	if len(s.Hosts) > 0 || s.Dev {
		p.Steps = append(p.Steps, answer)
	}
	switch {
	case len(git.Unsafe) > 0 || git.Err != "":
		p.Notes = append(p.Notes, "Git isn't run here ("+cmp.Or(git.Err, strings.Join(git.Unsafe, ", "))+"), so it isn't known which version this is.")
	case !git.Repo || git.LastCommit.IsZero():
		p.Notes = append(p.Notes, "Nothing of it is in git yet, so this version can't be found again later.")
	}
	if p.recipe.After {
		p.Notes = append(p.Notes, "Its postdeploy script isn't run.")
	}
	if len(p.Addresses) == 0 {
		p.Notes = append(p.Notes, "It has no address, so nobody can open it.")
	}
	b, _ := json.Marshal([]any{p.Worker, p.Addresses, p.Online, p.Commit, p.Warnings, p.Notes, p.recipe, account})
	p.ID = fmt.Sprintf("%x", sha256.Sum256(b))[:16]
	return p, nil
}

func (r recipe) steps() []string {
	var all []string
	if r.Packages != "" {
		all = append(all, packages)
	}
	if len(r.Tests) > 0 {
		all = append(all, tests)
	}
	if r.Build != "" {
		all = append(all, build)
	}
	return append(all, upload)
}

// settings reads those of the project, and refuses what can't go online safely.
func (d *Deployer) settings(ctx context.Context, name, env, account string) (box.Settings, error) {
	s, err := d.Boxes.Settings(ctx, name, env)
	switch {
	case err != nil:
		return s, err
	case s.Name == "":
		return s, errors.New("its settings don't say what the Worker is called")
	case s.Account != "" && s.Account != account:
		return s, errors.New("its settings are for another Cloudflare account than your token")
	case s.Build != "":
		return s, fmt.Errorf("its settings have the build command %q, which would run next to your token. Move it to the script \"build\" in package.json", s.Build)
	case len(s.Leaks) > 0:
		return s, fmt.Errorf("these files would be online for everyone: %s. Take them out of the assets folder, or list them in a file .assetsignore there", strings.Join(s.Leaks, ", "))
	}
	return s, nil
}

// taken returns the addresses that lead to something which is no Worker, and those
// that couldn't be looked up.
func (d *Deployer) taken(ctx context.Context, s box.Settings, workers []cloudflare.Worker) (taken, unknown []string) {
	found := make([]error, len(s.Hosts))
	var wg sync.WaitGroup
	for i, h := range s.Hosts {
		if owner(h, workers) == "" {
			wg.Go(func() { _, found[i] = d.Lookup(ctx, h) })
		} else {
			found[i] = &net.DNSError{IsNotFound: true} // as far as this is about
		}
	}
	wg.Wait()
	for i, h := range s.Hosts {
		var no *net.DNSError
		switch {
		case found[i] == nil:
			taken = append(taken, h)
		case !errors.As(found[i], &no) || !no.IsNotFound:
			unknown = append(unknown, h)
		}
	}
	return taken, unknown
}

func owner(host string, workers []cloudflare.Worker) string {
	for _, w := range workers {
		if slices.Contains(w.Hosts, host) {
			return w.Name
		}
	}
	return ""
}

// worker is what a project's Worker is called, as far as the catalog knows.
func worker(p catalog.Project) string { return cmp.Or(p.Worker, strings.ToLower(p.Name)) }

// warnings are what wrangler would do without asking, and the owner may not expect.
func warnings(own catalog.Project, projects []catalog.Project, s box.Settings, workers []cloudflare.Worker, taken []string) []string {
	var out []string
	add := func(format string, a ...any) { out = append(out, fmt.Sprintf(format, a...)) }
	i := slices.IndexFunc(workers, func(w cloudflare.Worker) bool { return w.Name == s.Name })
	other := slices.IndexFunc(projects, func(p catalog.Project) bool {
		return p.Name != own.Name && worker(p) == s.Name && (p.Worker != "" || p.Status == "live")
	})
	before := worker(own)
	switch {
	case other >= 0:
		add("%s is the Worker of your project %s. It would be replaced.", s.Name, projects[other].Name)
	case s.Name != before && (own.Status == "live" || own.Worker != "") && slices.ContainsFunc(workers, func(w cloudflare.Worker) bool { return w.Name == before }):
		add("The project was the Worker %s until now, and its settings say %s. %s stays online as it is.", before, s.Name, before)
	}
	if i >= 0 && other < 0 && (own.Status != "live" || s.Name != before) {
		add("There is already a Worker %s at Cloudflare. It would be replaced.", s.Name)
	}
	for _, h := range s.Hosts {
		if o := owner(h, workers); o != "" && o != s.Name {
			add("%s leads to the Worker %s now. It would lead here instead.", h, o)
		} else if slices.Contains(taken, h) {
			add("%s leads to something else now. That would be replaced.", h)
		}
	}
	if i >= 0 && len(s.Hosts) > 0 { // without any, wrangler leaves them alone
		for _, h := range workers[i].Hosts {
			if !slices.Contains(s.Hosts, h) {
				add("%s leads here now, but isn't in the settings any more. It would stop working.", h)
			}
		}
	}
	return out
}
