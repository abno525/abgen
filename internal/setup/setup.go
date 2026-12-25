// Package setup looks at what abgen needs on this PC, and helps the owner to get
// it: programs, and logins at the services that it works with.
package setup

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/abno525/abgen/internal/cloudflare"
	"github.com/abno525/abgen/internal/keys"
)

const (
	looking  = 15 * time.Second
	deepSeek = "https://api.deepseek.com"
)

// Cloud keeps the token for Cloudflare.
type Cloud interface {
	Has() bool
	Workers(ctx context.Context) ([]cloudflare.Worker, error)
	Remove() error
}

type Setup struct {
	Home     string // the owner's home folder
	Keys     string // the folder with deepseek-key, and claude-token if there is one
	Cloud    Cloud
	DeepSeek string // its API, if it isn't DeepSeek's own: for tests

	release string // which Linux this is, if it isn't in the usual file: for tests
	etc     string // in place of /etc: for tests
	mu      sync.Mutex
	job     *job
	login   *login
}

// Part is one thing that abgen works with.
type Part struct {
	State  string `json:"state"` // "ready", "todo" or "broken"
	Note   string `json:"note"`
	Next   string `json:"next,omitempty"`   // what the owner can do: "programs", "claude" or "omp" to install, "ids" for containers, "identity", "github", "cloudflare" or "key"
	Needed bool   `json:"needed,omitempty"` // no project can be worked on as it is
	Key    bool   `json:"key,omitempty"`    // there is a key, which can be removed
}

var parts = map[string]func(*Setup, context.Context) Part{
	"git": (*Setup).git, "podman": (*Setup).podman, "claude": (*Setup).claude,
	"github": (*Setup).github, "cloudflare": (*Setup).cloudflare, "deepseek": (*Setup).deepseek,
}

// Look says how a part is. There may be no such part.
func (s *Setup) Look(ctx context.Context, part string) (Part, bool) {
	look, ok := parts[part]
	if !ok {
		return Part{}, false
	}
	ctx, cancel := context.WithTimeout(ctx, looking)
	defer cancel()
	p := look(s, ctx)
	p.Needed = p.Needed && p.State != "ready"
	return p, true
}

func (s *Setup) git(ctx context.Context) Part {
	if !there("git") {
		return Part{State: "todo", Note: "It keeps every version of your projects, and isn't installed.", Next: "programs", Needed: true}
	}
	name, _ := s.run(ctx, "git", "config", "--global", "--includes", "--get", "user.name")
	email, _ := s.run(ctx, "git", "config", "--global", "--includes", "--get", "user.email")
	if name == "" || email == "" {
		return Part{State: "todo", Note: "It writes a name and an email into every version of a project, and doesn't know yours.", Next: "identity", Needed: true}
	}
	return Part{State: "ready", Note: fmt.Sprintf("Your versions say %s <%s>.", name, email)}
}

func (s *Setup) podman(ctx context.Context) Part {
	p := Part{State: "broken", Needed: true}
	if !there("podman") || !there("pasta") {
		return Part{State: "todo", Note: "It keeps each project in a container of its own, and isn't installed.", Next: "programs", Needed: true}
	}
	// Without a range of ids for the owner there is just one entry, and no container can start.
	ids, err := s.run(ctx, "podman", "info", "--format={{len .Host.IDMappings.UIDMap}}")
	if err != nil {
		p.Note = "It doesn't work: " + err.Error()
	} else if n, err := strconv.Atoi(ids); err == nil && n < 2 {
		p.Note, p.Next = "Your user can't run containers yet: it has no entry in /etc/subuid and /etc/subgid.", "ids"
	} else if _, err := s.run(ctx, "pasta", "--host-lo-to-ns-lo", "--map-guest-addr", "none", "--version"); err != nil {
		p.Note = "Its network program, passt, is too old here. Debian has a newer one since 13, and Ubuntu since 26.04."
	} else {
		p = Part{State: "ready", Note: "Each project gets a container of its own."}
	}
	return p
}

func (s *Setup) claude(context.Context) Part {
	if !program(s.own("claude")) && !there("curl") {
		return Part{State: "todo", Note: "The agent that works on your projects isn't installed. Its installer needs curl, which is missing, too.", Next: "programs", Needed: true}
	} else if !program(s.own("claude")) {
		return Part{State: "todo", Note: "The agent that works on your projects isn't installed.", Next: "claude", Needed: true}
	}
	if keys.Read(s.key("claude")) != "" { // the owner made it, and put it there
		return Part{State: "ready", Note: "It uses the token in your file " + files["claude"] + ".", Key: true}
	}
	return Part{State: "ready", Note: "It asks you to log in once in each project."}
}

func (s *Setup) github(ctx context.Context) Part {
	if !there("gh") {
		return Part{State: "todo", Note: "Backs up your projects in private repos. Its program, gh, isn't installed.", Next: "programs"}
	}
	who, err := s.run(ctx, "gh", "api", "user", "--jq", ".login")
	switch {
	case err == nil:
		return Part{State: "ready", Note: "You're " + who + " there."}
	case strings.Contains(err.Error(), "gh auth login"):
		return Part{State: "todo", Note: "Backs up your projects in private repos.", Next: "github"}
	case strings.Contains(err.Error(), "HTTP 401"):
		return Part{State: "todo", Note: "The login doesn't work any more.", Next: "github"}
	}
	return Part{State: "broken", Note: "GitHub can't be asked: " + err.Error()}
}

func (s *Setup) cloudflare(ctx context.Context) Part {
	if !s.Cloud.Has() {
		return Part{State: "todo", Note: "Puts your projects online.", Next: "cloudflare"}
	}
	all, err := s.Cloud.Workers(ctx)
	if err != nil {
		return Part{State: "broken", Note: "Cloudflare can't be asked: " + err.Error(), Next: "cloudflare", Key: true}
	}
	what := "Workers run"
	if len(all) == 1 {
		what = "Worker runs"
	}
	return Part{State: "ready", Note: fmt.Sprintf("%d %s there.", len(all), what), Next: "cloudflare", Key: true}
}

func (s *Setup) deepseek(ctx context.Context) Part {
	if !program(s.own("omp")) && !there("curl") {
		return Part{State: "todo", Note: "A second agent, omp, works with it. Its installer needs curl, which isn't installed.", Next: "programs"}
	} else if !program(s.own("omp")) {
		return Part{State: "todo", Note: "A second agent, omp, works with it. That isn't installed.", Next: "omp"}
	}
	key := keys.Read(s.key("deepseek"))
	if key == "" {
		return Part{State: "todo", Note: "A second agent, omp, works with it. That needs a key.", Next: "key"}
	}
	if err := s.askDeepSeek(ctx, key); err != nil {
		return Part{State: "broken", Note: capital(err.Error()) + ".", Next: "key", Key: true}
	}
	return Part{State: "ready", Note: "The second agent, omp, works with it.", Next: "key", Key: true}
}

func (s *Setup) askDeepSeek(ctx context.Context, key string) error {
	ctx, cancel := context.WithTimeout(ctx, looking)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, cmp.Or(s.DeepSeek, deepSeek)+"/models", nil)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+key)
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		return errors.New("DeepSeek can't be asked: there is no answer")
	}
	res.Body.Close()
	switch res.StatusCode {
	case http.StatusOK:
		return nil
	case http.StatusUnauthorized, http.StatusForbidden:
		return errors.New("DeepSeek doesn't take this key")
	}
	return fmt.Errorf("DeepSeek can't be asked: it answers %s", res.Status)
}

var files = map[string]string{"claude": "claude-token", "deepseek": "deepseek-key"}

func (s *Setup) key(what string) string { return filepath.Join(s.Keys, files[what]) }

// Keep saves the key for DeepSeek if it is right. Otherwise the one before stays.
// No error says what the key was. Claude Code keeps its login itself.
func (s *Setup) Keep(ctx context.Context, what, key string) error {
	if what != "deepseek" {
		return fmt.Errorf("abgen keeps no key for %q", what)
	}
	key = strings.TrimSpace(key)
	if !strings.HasPrefix(key, "sk-") || strings.ContainsFunc(key, func(r rune) bool { return r <= ' ' || r > '~' }) {
		return errors.New("that isn't a key. It starts with sk-")
	}
	if err := s.askDeepSeek(ctx, key); err != nil {
		return err
	}
	return keys.Save(s.key(what), key)
}

// Forget deletes a key from this PC. Where it was made, it still works.
func (s *Setup) Forget(what string) error {
	if what == "cloudflare" {
		return s.Cloud.Remove()
	}
	if files[what] == "" {
		return fmt.Errorf("there is no key called %q", what)
	}
	return keys.Remove(s.key(what))
}

// Who is the owner at GitHub: a name, and the address that GitHub gives everyone
// so that their own stays private.
func (s *Setup) Who(ctx context.Context) (name, email string) {
	ctx, cancel := context.WithTimeout(ctx, looking)
	defer cancel()
	out, _ := s.run(ctx, "gh", "api", "user", "--jq", `[.name // .login, "\(.id)+\(.login)@users.noreply.github.com"] | @tsv`)
	name, email, _ = strings.Cut(out, "\t")
	return name, email
}

// Introduce tells git who the owner is, for all projects on this PC.
func (s *Setup) Introduce(ctx context.Context, name, email string) error {
	name, email = strings.TrimSpace(name), strings.TrimSpace(email)
	odd := func(r rune) bool { return unicode.IsControl(r) || r == '<' || r == '>' }
	user, host, _ := strings.Cut(email, "@")
	switch {
	case name == "" || strings.ContainsFunc(name, odd):
		return errors.New("write a name, without < and >")
	case user == "" || host == "" || strings.ContainsFunc(email, func(r rune) bool { return odd(r) || unicode.IsSpace(r) }):
		return errors.New("write an email like ann@example.org")
	}
	for _, set := range [][2]string{{"user.name", name}, {"user.email", email}} {
		if _, err := s.run(ctx, "git", "config", "--global", "--replace-all", set[0], set[1]); err != nil {
			return err
		}
	}
	return nil
}

// own is where a program is that installs itself for the owner alone. Containers
// get theirs from there.
func (s *Setup) own(name string) string { return filepath.Join(s.Home, ".local/bin", name) }

func program(file string) bool {
	fi, err := os.Stat(file)
	return err == nil && fi.Mode().IsRegular() && fi.Mode()&0o111 != 0
}

func there(name string) bool {
	_, err := exec.LookPath(name)
	return err == nil
}

func (s *Setup) env() []string {
	return append(os.Environ(), "HOME="+s.Home, "GIT_TERMINAL_PROMPT=0", "GH_PROMPT_DISABLED=1", "NO_COLOR=1", "LC_ALL=C.UTF-8")
}

// run runs a program that ends soon. Its error is the first line of what it said.
func (s *Setup) run(ctx context.Context, name string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Env, cmd.WaitDelay = s.env(), time.Second
	var out, errs strings.Builder
	cmd.Stdout, cmd.Stderr = &out, &errs
	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			return "", errors.New("no answer in time")
		}
		first, _, _ := strings.Cut(strings.TrimSpace(errs.String()), "\n")
		return "", errors.New(cmp.Or(first, err.Error()))
	}
	return strings.TrimSpace(out.String()), nil
}

func capital(s string) string { return strings.ToUpper(s[:1]) + s[1:] }
