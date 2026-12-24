package templates

import (
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
)

func read(t *testing.T, dir string) map[string]string {
	t.Helper()
	out := map[string]string{}
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		b, err := os.ReadFile(p)
		rel, _ := filepath.Rel(dir, p)
		out[rel] = string(b)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func TestWrite(t *testing.T) {
	left := regexp.MustCompile(`__[A-Z]+__`)
	for _, tm := range All {
		dir := t.TempDir()
		at := time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)
		if err := Write(dir, tm.ID, Fill{Name: "pageCount", Domain: "pagecount.example.org", Module: "github.com/me/pageCount", Idea: "Prices", Date: at}); err != nil {
			t.Fatal(tm.ID, err)
		}
		got := read(t, dir)
		for name, s := range got {
			if m := left.FindString(s); m != "" {
				t.Errorf("%s: %s is left in %s", tm.ID, m, name)
			}
			if strings.HasSuffix(name, ".json") && !json.Valid([]byte(s)) {
				t.Errorf("%s: %s isn't JSON", tm.ID, name)
			}
		}
		if _, ok := got["SETUP.md"]; ok {
			t.Errorf("%s: SETUP.md was copied", tm.ID)
		}
		if got["CLAUDE.md"] != "@AGENTS.md\n" || !strings.HasPrefix(got["AGENTS.md"], "# pageCount\n") || !strings.HasPrefix(got["README.md"], "# pageCount\n") {
			t.Errorf("%s: wrong start of CLAUDE.md, AGENTS.md or README.md", tm.ID)
		}
		for _, l := range []string{"node_modules/", ".dev.vars", ".env", ".claude/"} {
			if !strings.Contains("\n"+got[".gitignore"], "\n"+l+"\n") {
				t.Errorf("%s: .gitignore misses %s", tm.ID, l)
			}
		}
		w, site := got["wrangler.jsonc"]
		if site != tm.Site {
			t.Errorf("%s: wrangler.jsonc there: %v, want %v", tm.ID, site, tm.Site)
		}
		for _, l := range []string{`"name": "pagecount"`, `"pattern": "pagecount.example.org", "custom_domain": true`, `"workers_dev": false`, `"preview_urls": false`, `"compatibility_date": "2026-12-16"`} {
			if site && !strings.Contains(w, l) {
				t.Errorf("%s: wrangler.jsonc misses %s", tm.ID, l)
			}
		}
		if site && !strings.Contains(got["package.json"], `"name": "pagecount"`) {
			t.Errorf("%s: package.json has another name", tm.ID)
		}
	}
	if Write(t.TempDir(), "../page", Fill{}) == nil || Write(t.TempDir(), "common", Fill{}) == nil {
		t.Error("something that isn't a template was written")
	}
}

// TestFreeAddress: without a domain, a site is at workers.dev.
func TestFreeAddress(t *testing.T) {
	comments := regexp.MustCompile(`(?m)^\s*//.*$`)
	for _, tm := range All {
		dir := t.TempDir()
		if err := Write(dir, tm.ID, Fill{Name: "Iss", Module: "iss"}); err != nil {
			t.Fatal(err)
		}
		all := read(t, dir)
		for name, s := range all {
			if strings.Contains(s, "__") && regexp.MustCompile(`__[A-Z]+__`).MatchString(s) || strings.Contains(s, "https:///") || strings.Contains(s, "address: .") {
				t.Errorf("%s: something is missing in %s:\n%s", tm.ID, name, s)
			}
		}
		if !tm.Site {
			continue
		}
		var w map[string]any
		if err := json.Unmarshal([]byte(comments.ReplaceAllString(all["wrangler.jsonc"], "")), &w); err != nil {
			t.Fatalf("%s: %v\n%s", tm.ID, err, all["wrangler.jsonc"])
		}
		if _, routes := w["routes"]; routes || w["workers_dev"] != true || w["name"] != "iss" || w["preview_urls"] != false {
			t.Errorf("%s: %v", tm.ID, w)
		}
		if !strings.Contains(all["README.md"], "https://iss.YOUR-ACCOUNT.workers.dev") {
			t.Errorf("%s: %s", tm.ID, all["README.md"])
		}
	}
}

func TestIdea(t *testing.T) {
	dir := t.TempDir()
	idea := "A \"quoted\" page, $(x) and `y`\n\n{{ 7*7 }} __NAME__ __SETUP__ żółw"
	if err := Write(dir, "page", Fill{Name: "zolw", Domain: "zolw.example.org", Idea: idea}); err != nil {
		t.Fatal(err)
	}
	want := "> A \"quoted\" page, $(x) and `y`\n>\n> {{ 7*7 }} __NAME__ __SETUP__ żółw\n"
	for _, f := range []string{"AGENTS.md", "README.md"} {
		if s := read(t, dir)[f]; !strings.Contains(s, want) {
			t.Errorf("%s:\n%s", f, s)
		}
	}
	dir = t.TempDir()
	if err := Write(dir, "blank", Fill{Name: "x"}); err != nil {
		t.Fatal(err)
	}
	if s := read(t, dir)["AGENTS.md"]; !strings.Contains(s, "> Not written down yet.") {
		t.Errorf("without an idea:\n%s", s)
	}
}

// TestGo: the program works as it is, and says what is wrong when it doesn't.
func TestGo(t *testing.T) {
	dir := t.TempDir()
	if err := Write(dir, "go", Fill{Name: "sort", Module: "github.com/me/sort"}); err != nil {
		t.Fatal(err)
	}
	do := func(name string, args ...string) (string, error) {
		cmd := exec.Command(name, args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "GOFLAGS=-mod=readonly", "GOPROXY=off", "GOTOOLCHAIN=local", "GOWORK=off")
		out, err := cmd.CombinedOutput()
		return string(out), err
	}
	for _, args := range [][]string{{"vet", "./..."}, {"test", "./..."}, {"build"}} {
		if out, err := do("go", args...); err != nil {
			t.Fatalf("go %s: %v\n%s", args[0], err, out)
		}
	}
	if out, err := do("gofmt", "-l", "."); err != nil || out != "" {
		t.Errorf("gofmt: %s %v", out, err)
	}
	if out, err := do("./sort"); err != nil || out != "Hello, world!\n" {
		t.Errorf("%q %v", out, err)
	}
	if out, err := do("./sort", "-wrong"); err == nil || strings.Count(out, "-wrong") != 1 || !strings.Contains(out, "Usage of sort") {
		t.Errorf("a wrong flag: %q %v", out, err)
	}
	// The program isn't for git, but a folder of the same name is.
	do("git", "init", "--quiet")
	if out, err := do("git", "check-ignore", "sort"); err != nil {
		t.Errorf("the program goes to git: %s %v", out, err)
	}
	if err := errors.Join(os.Remove(filepath.Join(dir, "sort")), os.Mkdir(filepath.Join(dir, "sort"), 0o755), os.WriteFile(filepath.Join(dir, "sort", "a.go"), nil, 0o644)); err != nil {
		t.Fatal(err)
	}
	if out, err := do("git", "check-ignore", "sort/a.go"); err == nil {
		t.Errorf("code doesn't go to git: %s", out)
	}
}

func TestIdeaOnlyInMarkdown(t *testing.T) {
	fs.WalkDir(files, ".", func(p string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() && !strings.HasSuffix(p, ".md") {
			if b, _ := files.ReadFile(p); strings.Contains(string(b), "__IDEA__") {
				t.Errorf("%s holds the idea, which could be code there", p)
			}
		}
		return err
	})
}
