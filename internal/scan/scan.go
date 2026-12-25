// Package scan reads what can be observed about the projects: folders, git and
// whether a site answers. It never changes anything.
package scan

import (
	"context"
	"errors"
	"io/fs"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/abno525/abgen/internal/catalog"
)

const (
	siteTimeout = 10 * time.Second
	maxWalk     = 5000 // files looked at per folder for the last change
	atOnce      = 8
)

type State struct {
	Exists     bool      `json:"exists"`
	Empty      bool      `json:"empty"`
	Worker     bool      `json:"worker,omitempty"` // it has settings for a Cloudflare Worker
	Git        Git       `json:"git"`
	LastActive time.Time `json:"lastActive,omitzero"` // the newest file change or commit
	Site       *Site     `json:"site,omitempty"`      // only for a live project with a domain
}

type Site struct {
	Up   bool   `json:"up"`
	Page bool   `json:"page,omitempty"` // it shows a page of its own, not a refusal or a login elsewhere
	Code int    `json:"code,omitempty"`
	Err  string `json:"error,omitempty"`

	unasked bool // this PC couldn't even try
}

type Entry struct {
	Project catalog.Project `json:"project"`
	New     bool            `json:"new"` // a folder that isn't in the catalog yet
	State   State           `json:"state"`
	Issues  []Issue         `json:"issues"`
}

// Settings are the files in which wrangler looks for a Worker's settings.
var Settings = []string{"wrangler.json", "wrangler.jsonc", "wrangler.toml"}

// Result is one look at everything. Note says what couldn't be checked.
type Result struct {
	Entries []Entry
	Note    string
}

// CheckSite asks for the page once. A login page or a refusal counts as up: the
// site is there.
func CheckSite(ctx context.Context, c *http.Client, url string) Site {
	ctx, cancel := context.WithTimeout(ctx, siteTimeout)
	defer cancel()
	one := *c
	one.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return Site{Err: err.Error()}
	}
	res, err := one.Do(req)
	if err != nil {
		var dns *net.DNSError
		return Site{Err: err.Error(), unasked: errors.Is(err, syscall.ENETUNREACH) || errors.As(err, &dns) && !dns.IsNotFound}
	}
	res.Body.Close()
	to, err := res.Location()
	own := res.StatusCode < 300 || err == nil && to.Host == req.URL.Host
	return Site{Up: res.StatusCode < 500, Page: own, Code: res.StatusCode}
}

var skipDirs = map[string]bool{"node_modules": true, ".git": true, ".wrangler": true, "target": true, "dist": true, ".venv": true, "venv": true, "__pycache__": true, ".claude": true}

var errEnough = errors.New("enough")

// newest is the latest change to a file in dir.
func newest(dir string) (t time.Time) {
	n := 0
	filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if n++; n > maxWalk {
			return errEnough
		}
		if err != nil {
			return nil
		}
		if d.IsDir() {
			if p != dir && skipDirs[d.Name()] {
				return fs.SkipDir
			}
			return nil
		}
		if fi, err := d.Info(); err == nil && fi.ModTime().After(t) {
			t = fi.ModTime()
		}
		return nil
	})
	return t
}

// One looks at a single project.
func One(ctx context.Context, root string, p catalog.Project, c *http.Client) Entry {
	s := folder(ctx, root, p, c)
	if s.Site != nil && s.Site.unasked {
		s.Site = nil
	}
	return Entry{Project: p, State: s, Issues: Issues(p, s, time.Now())}
}

func folder(ctx context.Context, root string, p catalog.Project, c *http.Client) State {
	var s State
	dir := filepath.Join(root, p.Name)
	if files, err := os.ReadDir(dir); err == nil {
		s.Exists = true
		s.Empty = !slices.ContainsFunc(files, func(f os.DirEntry) bool { return f.Name() != ".claude" })
		s.Worker = slices.ContainsFunc(files, func(f os.DirEntry) bool { return slices.Contains(Settings, f.Name()) })
		s.Git = ReadGit(ctx, dir)
		s.LastActive = newest(dir)
		if s.Git.LastCommit.After(s.LastActive) {
			s.LastActive = s.Git.LastCommit
		}
	}
	if p.Status == "live" && p.Domain != "" {
		site := CheckSite(ctx, c, "https://"+p.Domain+"/")
		s.Site = &site
	}
	return s
}

// All looks at every project in the catalog and at every folder in root that
// isn't in it yet, sorted by name.
func All(ctx context.Context, root string, projects []catalog.Project, c *http.Client) Result {
	out, known := []Entry{}, map[string]bool{}
	for _, p := range projects {
		known[p.Name] = true
		out = append(out, Entry{Project: p})
	}
	dirs, _ := os.ReadDir(root)
	for _, d := range dirs {
		if d.IsDir() && catalog.ValidName(d.Name()) && !known[d.Name()] {
			out = append(out, Entry{Project: catalog.Project{Name: d.Name()}, New: true})
		}
	}
	slices.SortFunc(out, func(a, b Entry) int { return strings.Compare(a.Project.Name, b.Project.Name) })
	var wg sync.WaitGroup
	slots := make(chan struct{}, atOnce)
	for i := range out {
		wg.Go(func() {
			slots <- struct{}{}
			defer func() { <-slots }()
			out[i].State = folder(ctx, root, out[i].Project, c)
		})
	}
	wg.Wait()

	// Every site silent at once means this PC is offline, not that they are down.
	asked, answered, unasked := 0, 0, 0
	for _, e := range out {
		if s := e.State.Site; s != nil {
			asked++
			if s.Code != 0 {
				answered++
			} else if s.unasked {
				unasked++
			}
		}
	}
	r := Result{Entries: out}
	offline := answered == 0 && (asked > 1 || unasked > 0)
	if offline {
		r.Note = "No connection, so the sites weren't checked."
	}
	for i := range out {
		if s := out[i].State.Site; offline || s != nil && s.unasked {
			out[i].State.Site = nil
		}
		out[i].Issues = Issues(out[i].Project, out[i].State, time.Now())
	}
	return r
}
