package deploy

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"regexp"
	"slices"
	"strings"
)

// recipe is what has to run before a project can go online.
type recipe struct {
	Packages string   // gets them, if they are missing
	Tests    []string // each is a script
	Build    string
	Options  []string // for wrangler deploy
	Env      string   // the environment among them
	After    bool     // it has a postdeploy script, which isn't run
}

var environment = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)

// scripts reads the recipe from a project's package.json. A project without one
// goes online as it is.
func scripts(dir string) (recipe, error) {
	var r recipe
	root, err := os.OpenRoot(dir) // a link in the project leads nowhere else
	if err != nil {
		return r, err
	}
	defer root.Close()
	there := func(name string) bool { _, err := root.Lstat(name); return err == nil }
	b, err := root.ReadFile("package.json")
	if errors.Is(err, fs.ErrNotExist) {
		return r, nil
	} else if err != nil {
		return r, err
	}
	var p struct {
		Scripts                       map[string]string
		Dependencies, DevDependencies map[string]any
	}
	if err := json.Unmarshal(b, &p); err != nil {
		return r, fmt.Errorf("package.json has a mistake: %w", err)
	}
	if len(p.Dependencies)+len(p.DevDependencies) > 0 {
		// npm writes this file at the very end: without it, somebody stopped npm.
		done, others := there("node_modules/.package-lock.json"), there("pnpm-lock.yaml") || there("yarn.lock") || there("bun.lock") || there("bun.lockb")
		switch {
		case done || others && there("node_modules"):
		case there("package-lock.json"):
			r.Packages = "npm ci"
		case others:
			return r, errors.New("its packages are missing, and abgen only knows npm. Install them in the project's shell first")
		default:
			r.Packages = "npm install"
		}
	}
	if p.Scripts["typecheck"] != "" {
		r.Tests = append(r.Tests, "npm run typecheck")
	}
	if t := p.Scripts["test"]; t != "" && !strings.Contains(t, "no test specified") { // npm's own, which only fails
		r.Tests = append(r.Tests, "npm test")
	}
	_, r.After = p.Scripts["postdeploy"]
	var build []string
	if p.Scripts["predeploy"] != "" {
		build = append(build, "npm run predeploy")
	}
	deploy := strings.TrimSpace(p.Scripts["deploy"])
	if deploy == "" {
		if p.Scripts["build"] != "" {
			build = append(build, "npm run build")
		}
		r.Build = strings.Join(build, " && ")
		return r, nil
	}
	parts := strings.Split(deploy, "&&")
	for _, s := range parts[:len(parts)-1] {
		build = append(build, strings.TrimSpace(s))
	}
	r.Build = strings.Join(build, " && ")
	last := strings.Fields(parts[len(parts)-1])
	if len(last) > 0 && last[0] == "npx" {
		last = last[1:]
	}
	if len(last) < 2 || last[0] != "wrangler" || last[1] != "deploy" || !r.options(last[2:]) {
		return r, fmt.Errorf("its deploy script is %q. abgen can only do one that ends with \"wrangler deploy\"", deploy)
	}
	return r, nil
}

// options takes those that say how to deploy. Others could put something else
// online than what the owner was shown.
func (r *recipe) options(all []string) bool {
	for i := 0; i < len(all); i++ {
		o, env, joined := strings.Cut(all[i], "=")
		switch {
		case slices.Contains([]string{"--minify", "--keep-vars"}, all[i]):
			r.Options = append(r.Options, all[i])
			continue
		case o != "--env" && o != "-e":
			return false
		case !joined && i+1 < len(all):
			i++
			env = all[i]
		}
		if !environment.MatchString(env) || r.Env != "" {
			return false
		}
		r.Env = env
		r.Options = append(r.Options, "--env="+env)
	}
	return true
}
