// Package templates holds the starting points for new projects, as plain files.
// Page and worker are for sites. Writing is for documents and go for programs,
// both without an address.
package templates

import (
	"embed"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

//go:embed all:common all:page all:worker all:go all:writing all:blank
var files embed.FS

type Template struct {
	ID, Name string
	Kind     string // as in the catalog
	Site     bool   // it has an address
}

var All = []Template{
	{"page", "Page", "site", true},
	{"worker", "Worker", "site", true},
	{"go", "Go", "tool", false},
	{"writing", "Writing", "papers", false},
	{"blank", "Blank", "tool", false},
}

func Get(id string) (Template, bool) {
	i := slices.IndexFunc(All, func(t Template) bool { return t.ID == id })
	if i < 0 {
		return Template{}, false
	}
	return All[i], true
}

// uses are the packages the templates need. npm refuses to install one into a
// project of the same name.
var uses = func() map[string]bool {
	out := map[string]bool{}
	for _, t := range All {
		var p struct{ Dependencies, DevDependencies map[string]string }
		if b, err := files.ReadFile(path.Join(t.ID, "package.json")); err == nil && json.Unmarshal(b, &p) == nil {
			for _, m := range []map[string]string{p.Dependencies, p.DevDependencies} {
				for name := range m {
					out[name] = true
				}
			}
		}
	}
	return out
}()

func Uses(name string) bool { return uses[name] }

// Fill is what differs from project to project.
type Fill struct {
	Name, Idea string
	Domain     string // its whole address. Without one, it gets a free one from Cloudflare.
	Module     string // what Go calls it
	Date       time.Time
}

// What wrangler.jsonc says about the address: one below the owner's domain, or a
// free one.
const (
	own = `  // Its own address is the only way in.
  "routes": [{ "pattern": "__DOMAIN__", "custom_domain": true }],
  "workers_dev": false,`
	free = `  // It gets a free address, https://__DOMAIN__. For one below
  // a domain of yours, write this and set workers_dev to false:
  // "routes": [{ "pattern": "__LABEL__.example.org", "custom_domain": true }],
  "workers_dev": true,`
)

// Write puts a template into dir: first what all have in common, then its own
// files. SETUP.md isn't one of them, but a part of AGENTS.md.
func Write(dir, id string, f Fill) error {
	if _, ok := Get(id); !ok {
		return fmt.Errorf("there is no template %q", id)
	}
	setup, err := files.ReadFile(path.Join(id, "SETUP.md"))
	if err != nil {
		return err
	}
	idea := strings.TrimSpace(f.Idea)
	if idea == "" {
		idea = "Not written down yet."
	}
	idea = strings.ReplaceAll(strings.ReplaceAll(idea, "\r", ""), "\n", "\n> ")
	label, domain, address := strings.ToLower(f.Name), f.Domain, own
	if domain == "" {
		domain, address = label+".YOUR-ACCOUNT.workers.dev", free
	}
	facts := []string{
		"__NAME__", f.Name, "__LABEL__", label, "__DOMAIN__", domain, "__MODULE__", f.Module,
		"__ADDRESS__", strings.NewReplacer("__DOMAIN__", domain, "__LABEL__", label).Replace(address),
		"__DATE__", f.Date.AddDate(0, 0, -7).Format(time.DateOnly), // every wrangler knows this one
		"__IDEA__", strings.ReplaceAll(idea, "\n> \n", "\n>\n"),
	}
	// Each text is filled once, so nothing in the idea is taken for a placeholder.
	about := strings.NewReplacer(facts...).Replace(string(setup))
	fill := strings.NewReplacer(append(facts, "__SETUP__", about)...)
	for _, from := range []string{"common", id} {
		err := fs.WalkDir(files, from, func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			to := filepath.Join(dir, strings.TrimPrefix(p, from))
			if d.Name() == "go.mod.txt" { // a folder with a go.mod can't be embedded
				to = strings.TrimSuffix(to, ".txt")
			}
			if d.IsDir() {
				return os.MkdirAll(to, 0o755)
			}
			b, err := files.ReadFile(p)
			if err != nil || d.Name() == "SETUP.md" {
				return err
			}
			return os.WriteFile(to, []byte(fill.Replace(string(b))), 0o644)
		})
		if err != nil {
			return err
		}
	}
	return nil
}
