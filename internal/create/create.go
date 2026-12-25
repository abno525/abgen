// Package create starts projects: it finds a name that is free everywhere,
// makes the folder from a template with a first commit, and a private GitHub
// repo. Nothing goes online, and files that are already there stay as they are.
package create

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/abno525/abgen/internal/catalog"
	"github.com/abno525/abgen/internal/cloudflare"
	"github.com/abno525/abgen/templates"
)

const (
	asking  = 5 * time.Second  // whether a name is free
	making  = 20 * time.Second // the first commit
	sending = time.Minute      // the repo on GitHub
	longest = 40               // characters in a name

	unfinished = ".abgen-new-" // what a project's folder is called while it is made
)

type Maker struct {
	Root   string // the folder with the projects
	Domain string // addresses are below this one, or at workers.dev if there is none
	Store  *catalog.Store
	Lookup func(ctx context.Context, host string) ([]string, error)
	// Workers returns the names of those at Cloudflare, or cloudflare.ErrNoToken.
	Workers func(ctx context.Context) ([]string, error)

	mu    sync.Mutex // one project at a time
	ask   sync.Mutex
	login string // on GitHub
	asked time.Time
}

// Order is what the owner asks for. From is the idea it starts from, if any.
type Order struct {
	Name     string `json:"name"`
	Idea     string `json:"idea"`
	Template string `json:"template"`
	From     string `json:"from"`
	GitHub   bool   `json:"github"`
}

// First is what Claude is told when the project opens for the first time.
func (o Order) First() string {
	idea := clean(o.Idea)
	t, _ := templates.Get(o.Template)
	if idea == "" {
		return ""
	}
	how := "see in the preview"
	if t.ID == "go" {
		how = "try in the shell"
	}
	return fmt.Sprintf("I've just started this project from the %s template. My idea:\n\n%s\n\n"+
		"AGENTS.md says how it's set up. If something important is open, ask me first. "+
		"Then make a first version that I can %s.", t.Name, idea, how)
}

// Answer says whether a name can be used: Taken is the reason why not.
type Answer struct {
	Name  string `json:"name"`
	Taken string `json:"taken,omitempty"`
	Note  string `json:"note,omitempty"`
}

// Taken is the error for a name that can't be used.
type Taken string

func (t Taken) Error() string { return string(t) }

var (
	newName = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]*[a-z0-9])?$`)
	oldName = regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9-]*[A-Za-z0-9])?$`) // of an idea that has one already
	words   = regexp.MustCompile(`[a-z0-9]+`)
	plain   = strings.NewReplacer("ą", "a", "ć", "c", "ę", "e", "ł", "l", "ń", "n", "ó", "o", "ś", "s", "ź", "z", "ż", "z",
		"ä", "a", "ö", "o", "ü", "u", "ß", "ss", "á", "a", "à", "a", "â", "a", "é", "e", "è", "e", "ê", "e", "í", "i", "ñ", "n",
		"ç", "c", "č", "c", "š", "s", "ž", "z", "'", "", "’", "")
	filler = strings.Fields(`a an the i me my we our you your it its this that these those which who what where when how why
		is are be do does can could should would will want wants need needs make makes making build create show shows showing
		let lets get gets see and or but so if as at by for from in into of off on over out to up with without about some
		any all just only very really like new simple small little nice site website page app tool thing something
		o w z i na do dla od po za ze we to ta ten te co jak ktory ktora ktore strona stronka strone aplikacja apka moj moja moje`)
)

// suggest makes names from the idea's first line, the best one first.
func suggest(idea string) []string {
	all := words.FindAllString(plain.Replace(strings.ToLower(firstLine(idea))), -1)
	good := slices.DeleteFunc(slices.Clone(all), func(w string) bool { return slices.Contains(filler, w) })
	if len(good) == 0 {
		good = all
	}
	if len(good) == 0 {
		good = []string{"project"}
	}
	join := func(n int) string {
		name := ""
		for _, w := range good[:min(n, len(good))] {
			if len(name)+1+len(w) > longest {
				break
			}
			name += "-" + w
		}
		return cmp.Or(strings.TrimPrefix(name, "-"), good[0][:min(longest, len(good[0]))])
	}
	out := []string{join(2), join(3)}
	for i := 2; i <= 9; i++ {
		base := out[0][:min(longest-2, len(out[0]))]
		out = append(out, fmt.Sprintf("%s-%d", strings.TrimRight(base, "-"), i))
	}
	return slices.Compact(out)
}

func firstLine(s string) string {
	line, _, _ := strings.Cut(strings.TrimSpace(s), "\n")
	return strings.TrimSpace(strings.ReplaceAll(line, "\t", " "))
}

// purpose is what the list shows: the idea's first line, if need be cut short.
func purpose(idea string) string {
	line := firstLine(idea)
	if len(line) <= 300 {
		return line
	}
	cut := strings.ToValidUTF8(line[:297], "")
	if i := strings.LastIndex(cut, " "); i > 0 {
		cut = cut[:i]
	}
	return cut + "…"
}

// domain is a new site's address, if abgen gives it one.
func (m *Maker) domain(name string) string {
	if m.Domain == "" {
		return ""
	}
	return strings.ToLower(name) + "." + m.Domain
}

// Check says whether a name is free. Without a name, it suggests one that is.
func (m *Maker) Check(ctx context.Context, o Order) Answer {
	if o.Name != "" {
		return m.check(ctx, o)
	}
	var a Answer
	for _, o.Name = range suggest(o.Idea) {
		if a = m.check(ctx, o); a.Taken == "" {
			break
		}
	}
	return a
}

func (m *Maker) check(ctx context.Context, o Order) Answer {
	if why := m.here(o); why != "" {
		return Answer{Name: o.Name, Taken: why}
	}
	ctx, cancel := context.WithTimeout(ctx, asking)
	defer cancel()
	t, _ := templates.Get(o.Template)
	var site, worker, repo Answer
	var wg sync.WaitGroup
	if t.Site {
		if m.Domain != "" {
			wg.Go(func() { site = m.online(ctx, m.domain(o.Name)) })
		}
		wg.Go(func() { worker = m.atCloudflare(ctx, strings.ToLower(o.Name)) })
	}
	if o.GitHub {
		wg.Go(func() { repo = m.onGitHub(ctx, o.Name) })
	}
	wg.Wait()
	note := strings.Join(strings.Fields(site.Note+" "+worker.Note+" "+repo.Note), " ")
	if note == "" {
		note = "The name is free."
	}
	return Answer{Name: o.Name, Taken: cmp.Or(site.Taken, worker.Taken, repo.Taken), Note: note}
}

// here looks for the name on this PC. It returns why it can't be used.
func (m *Maker) here(o Order) string {
	all, err := m.Store.List()
	if err != nil {
		return "The catalog can't be read: " + err.Error()
	}
	starts := func(p catalog.Project) bool { return p.Name == o.Name && p.Name == o.From && p.Status == "idea" }
	if len(o.Name) > longest {
		return fmt.Sprintf("A name has at most %d characters.", longest)
	}
	if !newName.MatchString(o.Name) && !(slices.ContainsFunc(all, starts) && oldName.MatchString(o.Name)) {
		return "A name has lower-case letters, digits and dashes between them."
	}
	if templates.Uses(o.Name) {
		return o.Name + " is a package that new projects use, so npm refuses the name."
	}
	dirs, err := os.ReadDir(m.Root)
	if err != nil && !errors.Is(err, os.ErrNotExist) { // the first project makes the folder
		return "The projects can't be read: " + err.Error()
	}
	for _, d := range dirs {
		if strings.EqualFold(d.Name(), o.Name) && !(d.Name() == o.Name && empty(filepath.Join(m.Root, d.Name()))) {
			return fmt.Sprintf("There is already a folder %s.", d.Name())
		}
	}
	t, _ := templates.Get(o.Template)
	for _, p := range all {
		switch {
		case starts(p):
		case strings.EqualFold(p.Name, o.Name) && p.Status == "idea": // its notes must not get lost
			return fmt.Sprintf("There is already an idea called %s. Start it from the list, or choose another name.", p.Name)
		case strings.EqualFold(p.Name, o.Name):
			return fmt.Sprintf("There is already a project called %s.", p.Name)
		case t.Site && p.Domain != "" && p.Domain == m.domain(o.Name):
			return fmt.Sprintf("%s belongs to %s.", p.Domain, p.Name)
		case t.Site && strings.EqualFold(p.Worker, o.Name):
			return fmt.Sprintf("%s is the Worker of %s.", p.Worker, p.Name)
		}
	}
	return ""
}

// empty: a real folder with nothing in it but what Claude leaves behind.
func empty(dir string) bool {
	if fi, err := os.Lstat(dir); err != nil || !fi.IsDir() {
		return false
	}
	files, err := os.ReadDir(dir)
	return err == nil && !slices.ContainsFunc(files, func(f os.DirEntry) bool { return f.Name() != ".claude" })
}

func (m *Maker) online(ctx context.Context, domain string) Answer {
	_, err := m.Lookup(ctx, domain)
	var dns *net.DNSError
	switch {
	case err == nil:
		return Answer{Taken: domain + " is already online."}
	case errors.As(err, &dns) && dns.IsNotFound:
		return Answer{Note: domain + " is free."}
	}
	return Answer{Note: domain + " couldn't be checked."}
}

// atCloudflare looks for a Worker with this name: deploying would replace it.
func (m *Maker) atCloudflare(ctx context.Context, name string) Answer {
	if m.Workers == nil {
		return Answer{}
	}
	all, err := m.Workers(ctx)
	switch {
	case errors.Is(err, cloudflare.ErrNoToken):
		return Answer{}
	case err != nil:
		return Answer{Note: "Cloudflare couldn't be checked."}
	case slices.Contains(all, name):
		return Answer{Taken: "Cloudflare already has a Worker called " + name + "."}
	}
	return Answer{}
}

func (m *Maker) onGitHub(ctx context.Context, name string) Answer {
	unknown := Answer{Note: "GitHub couldn't be checked."}
	who := m.user(ctx)
	if who == "" {
		return unknown
	}
	_, err := run(ctx, "", "gh", "api", "repos/"+who+"/"+name, "--jq", ".name")
	switch {
	case err == nil:
		return Answer{Taken: "GitHub already has a repo " + who + "/" + name + "."}
	case strings.Contains(err.Error(), "HTTP 404"):
		return Answer{}
	}
	return unknown
}

// Busy: a project is being made right now.
func (m *Maker) Busy() bool {
	free := m.mu.TryLock()
	if free {
		m.mu.Unlock()
	}
	return !free
}

// user is who gh is logged in as. That can change while abgen runs.
func (m *Maker) user(ctx context.Context) string {
	m.ask.Lock()
	defer m.ask.Unlock()
	if m.login == "" || time.Since(m.asked) > time.Minute {
		m.login, _ = run(ctx, "", "gh", "api", "user", "--jq", ".login")
		m.asked = time.Now()
	}
	return m.login
}

// module is the name for Go: the address of the repo, which may come later.
func (m *Maker) module(ctx context.Context, name string) string {
	if who := m.user(ctx); who != "" {
		return "github.com/" + who + "/" + name
	}
	if m.Domain != "" {
		return m.Domain + "/" + name
	}
	return strings.ToLower(name)
}

// Create makes the project. The note says what didn't work without stopping it.
func (m *Maker) Create(ctx context.Context, o Order) (p catalog.Project, note string, err error) {
	t, ok := templates.Get(o.Template)
	if !ok {
		return p, "", fmt.Errorf("there is no template %q", o.Template)
	}
	if o.Name == "" {
		return p, "", Taken("It needs a name.")
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if a := m.check(ctx, o); a.Taken != "" {
		return p, "", Taken(a.Taken)
	}
	o.Idea = clean(o.Idea)

	// It is made out of sight, so that a failure leaves nothing half done.
	if err := os.MkdirAll(m.Root, 0o755); err != nil {
		return p, "", err
	}
	m.tidy()
	tmp, err := os.MkdirTemp(m.Root, unfinished)
	if err != nil {
		return p, "", err
	}
	defer os.RemoveAll(tmp) // nothing is there any more if all went well
	fill := templates.Fill{Name: o.Name, Domain: m.domain(o.Name), Idea: o.Idea, Date: time.Now()}
	if t.ID == "go" {
		short, cancel := context.WithTimeout(ctx, asking)
		fill.Module = m.module(short, o.Name)
		cancel()
	}
	if err := errors.Join(os.Chmod(tmp, 0o755), templates.Write(tmp, t.ID, fill)); err != nil {
		return p, "", err
	}
	short, cancel := context.WithTimeout(ctx, making)
	defer cancel()
	for _, args := range [][]string{
		{"init", "--quiet", "--initial-branch=main"},
		{"add", "--all"},
		// Without tidying up in the background: the folder is moved right after.
		{"-c", "maintenance.auto=false", "-c", "gc.auto=0", "commit", "--quiet", "--message", fmt.Sprintf("Start %s from the %s template", o.Name, t.Name)},
	} {
		if _, err := run(short, tmp, "git", args...); err != nil {
			return p, "", fmt.Errorf("the first commit failed: %w", err)
		}
	}
	dir := filepath.Join(m.Root, o.Name)
	back, err := move(tmp, dir)
	if err != nil {
		return p, "", err
	}
	p, err = m.Store.Edit(o.Name, func(p *catalog.Project) error {
		p.Purpose, p.Status, p.Kind, p.Idea, p.Template = purpose(o.Idea), "active", t.Kind, "", ""
		if t.Site {
			p.Domain = fill.Domain
			if l := strings.ToLower(o.Name); l != o.Name {
				p.Worker = l
			}
		}
		return nil
	})
	if err != nil {
		return p, "", errors.Join(err, back())
	}
	m.moved(o)
	if o.GitHub {
		long, cancel := context.WithTimeout(ctx, sending)
		defer cancel()
		if _, err := run(long, dir, "gh", "repo", "create", o.Name, "--private", "--source", dir, "--remote", "origin", "--push"); err != nil {
			note = fmt.Sprintf("%s is only on this PC, because GitHub said: %v", o.Name, err)
		}
	}
	return p, note, nil
}

// tidy removes what is left of a project if the panel was stopped while making it.
func (m *Maker) tidy() {
	dirs, _ := os.ReadDir(m.Root)
	for _, d := range dirs {
		if fi, err := d.Info(); err == nil && d.IsDir() && strings.HasPrefix(d.Name(), unfinished) && time.Since(fi.ModTime()) > time.Hour {
			os.RemoveAll(filepath.Join(m.Root, d.Name()))
		}
	}
}

// moved drops the idea that goes on under another name. One with a folder stays,
// and so does everything that isn't an idea.
func (m *Maker) moved(o Order) {
	if o.From == "" || o.From == o.Name {
		return
	}
	if _, err := os.Lstat(filepath.Join(m.Root, o.From)); errors.Is(err, os.ErrNotExist) {
		m.Store.Drop(o.From)
	}
}

// move puts what is in from into to, which is new or empty. It returns how to
// undo that.
func move(from, to string) (back func() error, err error) {
	if _, err := os.Lstat(to); errors.Is(err, os.ErrNotExist) {
		return func() error { return os.Rename(to, from) }, os.Rename(from, to)
	}
	files, err := os.ReadDir(from)
	if err != nil {
		return nil, err
	}
	var done []string
	back = func() error {
		var errs []error
		for _, f := range done {
			errs = append(errs, os.Rename(filepath.Join(to, f), filepath.Join(from, f)))
		}
		return errors.Join(errs...)
	}
	for _, f := range files {
		at := filepath.Join(to, f.Name())
		if _, err := os.Lstat(at); !errors.Is(err, os.ErrNotExist) {
			return nil, errors.Join(fmt.Errorf("%s is already there", at), back())
		}
		if err := os.Rename(filepath.Join(from, f.Name()), at); err != nil {
			return nil, errors.Join(err, back())
		}
		done = append(done, f.Name())
	}
	return back, nil
}

// Keep writes an idea down for later. Nothing but its catalog entry is made.
func (m *Maker) Keep(o Order) (catalog.Project, error) {
	o.Idea = clean(o.Idea)
	if o.Idea == "" {
		return catalog.Project{}, errors.New("write the idea first")
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if o.Name == "" {
		all := suggest(o.Idea)
		i := slices.IndexFunc(all, func(n string) bool { return m.here(Order{Name: n, Template: o.Template}) == "" })
		if i < 0 {
			return catalog.Project{}, Taken("It needs a name.")
		}
		o.Name = all[i]
	}
	if why := m.here(o); why != "" {
		return catalog.Project{}, Taken(why)
	}
	p, err := m.Store.Edit(o.Name, func(p *catalog.Project) error {
		t, _ := templates.Get(o.Template)
		p.Purpose, p.Status, p.Kind, p.Idea, p.Template = purpose(o.Idea), "idea", cmp.Or(t.Kind, "tool"), "", t.ID
		if o.Idea != p.Purpose {
			p.Idea = o.Idea
		}
		return nil
	})
	if err == nil {
		m.moved(o)
	}
	return p, err
}

// clean drops what can't be seen, such as codes that steer a terminal.
func clean(idea string) string {
	return strings.TrimSpace(strings.Map(func(r rune) rune {
		if unicode.IsControl(r) && r != '\n' && r != '\t' {
			return -1
		}
		return r
	}, idea))
}

// run runs git or gh. An error holds the first line of what it said.
func run(ctx context.Context, dir, name string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Dir, cmd.WaitDelay = dir, time.Second
	cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0", "GH_PROMPT_DISABLED=1", "NO_COLOR=1", "LC_ALL=C.UTF-8")
	var out, errs bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errs
	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			return "", errors.New("no answer in time")
		}
		return "", errors.New(cmp.Or(firstLine(errs.String()), err.Error()))
	}
	return strings.TrimSpace(out.String()), nil
}
