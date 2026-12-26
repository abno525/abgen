// Package catalog keeps what the owner says about each project: one small TOML
// file per project, named after its folder. Nothing that can be observed (git,
// dates, whether the site answers) is stored here.
package catalog

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"syscall"
	"unicode"
	"unicode/utf8"

	"github.com/BurntSushi/toml"

	"github.com/abno525/abgen/internal/github"
)

var (
	Statuses = []string{"idea", "active", "live", "paused", "archived"}
	domain   = regexp.MustCompile(`^([a-z0-9]([a-z0-9-]*[a-z0-9])?\.)+[a-z]{2,}$`)
)

type Project struct {
	Name     string `toml:"-" json:"name"` // the folder's name, from the file name
	Purpose  string `toml:"purpose" json:"purpose"`
	Status   string `toml:"status" json:"status"`
	Kind     string `toml:"kind" json:"kind"` // site, tool, school, papers or a section that the owner made
	Domain   string `toml:"domain,omitempty" json:"domain,omitempty"`
	Worker   string `toml:"worker,omitempty" json:"worker,omitempty"`     // if it differs from Name
	Port     int    `toml:"port,omitzero" json:"port,omitempty"`          // of the preview
	Idea     string `toml:"idea,omitempty" json:"idea,omitempty"`         // all of it, if it is longer than Purpose
	GitHub   string `toml:"github,omitempty" json:"github,omitempty"`     // the private repos that agents may read: one as OWNER/NAME, or all
	Template string `toml:"template,omitempty" json:"template,omitempty"` // an idea is to start from this one
	Err      string `toml:"-" json:"error,omitempty"`                     // why the file can't be read
}

type Store struct {
	dir string
	mu  sync.Mutex
}

func Open(dir string) (*Store, error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	return &Store{dir: dir}, nil
}

// ValidDomain: it is written like example.org.
func ValidDomain(s string) bool { return domain.MatchString(s) }

// ValidName: one visible path element.
func ValidName(name string) bool {
	return name != "" && len(name) <= 100 && name[0] != '.' &&
		!strings.ContainsFunc(name, func(r rune) bool { return r == '/' || !unicode.IsPrint(r) })
}

func (p Project) check() error {
	switch {
	case !ValidName(p.Name):
		return fmt.Errorf("%q can't be a project name", p.Name)
	case !slices.Contains(Statuses, p.Status):
		return fmt.Errorf("status %q: use %s", p.Status, strings.Join(Statuses, ", "))
	case p.Kind == "" || p.Kind != strings.TrimSpace(p.Kind) || utf8.RuneCountInString(p.Kind) > 30 || strings.ContainsFunc(p.Kind, unicode.IsControl):
		return fmt.Errorf("the section %q: use a name of at most 30 characters", p.Kind)
	case p.Domain != "" && !domain.MatchString(p.Domain):
		return fmt.Errorf("domain %q: write it like name.example.org", p.Domain)
	case p.Port != 0 && (p.Port < 1024 || p.Port > 65535):
		return fmt.Errorf("port %d: use 1024 to 65535", p.Port)
	case !github.Valid(p.GitHub):
		return fmt.Errorf("github %q: write one repo as OWNER/NAME, or all", p.GitHub)
	case len(p.Purpose) > 300 || strings.ContainsFunc(p.Purpose, unicode.IsControl):
		return errors.New("the purpose must be one line of at most 300 characters")
	case utf8.RuneCountInString(p.Idea) > 8000 || strings.ContainsFunc(p.Idea, func(r rune) bool { return unicode.IsControl(r) && r != '\n' && r != '\t' }):
		return errors.New("an idea is text of at most 8000 characters")
	}
	return nil
}

func (s *Store) file(name string) string { return filepath.Join(s.dir, name+".toml") }

// load reads a project's file. An agent that works on abgen itself could have
// put something else in its place: a link, a pipe, a file without an end.
func (s *Store) load(name string) ([]byte, error) {
	f, err := os.OpenFile(s.file(name), os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	if fi, err := f.Stat(); err != nil || !fi.Mode().IsRegular() || fi.Size() > 64<<10 {
		return nil, errors.New("not a catalog file")
	}
	return io.ReadAll(io.LimitReader(f, 64<<10))
}

func (s *Store) read(name string) (Project, error) {
	p := Project{Name: name}
	b, err := s.load(name)
	if err != nil {
		return p, err
	}
	md, err := toml.Decode(string(b), &p)
	p.Name = name
	if err != nil {
		return p, err
	}
	if extra := md.Undecoded(); len(extra) > 0 {
		return p, fmt.Errorf("unknown setting %q", extra[0].String())
	}
	return p, p.check()
}

// List returns every project, sorted by name. One whose file can't be read is
// there too, with Err set.
func (s *Store) List() ([]Project, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	files, err := os.ReadDir(s.dir)
	if err != nil {
		return nil, err
	}
	var out []Project
	for _, f := range files {
		name, ok := strings.CutSuffix(f.Name(), ".toml")
		if !ok || !ValidName(name) {
			continue
		}
		p, err := s.read(name)
		if err != nil {
			p = Project{Name: name, Err: err.Error()}
		}
		out = append(out, p)
	}
	slices.SortFunc(out, func(a, b Project) int { return strings.Compare(a.Name, b.Name) })
	return out, nil
}

// Get returns one project. It is empty without a file, or if that can't be read.
func (s *Store) Get(name string) Project {
	if ValidName(name) {
		s.mu.Lock()
		defer s.mu.Unlock()
		if p, err := s.read(name); err == nil {
			return p
		}
	}
	return Project{Name: name}
}

// Save writes p over what is there.
func (s *Store) Save(p Project) error {
	_, err := s.Edit(p.Name, func(old *Project) error { *old = p; return nil })
	return err
}

// Drop removes an idea. Whatever has got further than that stays.
func (s *Store) Drop(name string) error {
	if !ValidName(name) {
		return fmt.Errorf("%q can't be a project name", name)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	p, err := s.read(name)
	if err != nil {
		return err
	}
	if p.Status != "idea" {
		return fmt.Errorf("%s isn't an idea any more", name)
	}
	return os.Remove(s.file(name))
}

// Remove takes a project out of the catalog, whatever is in its file: away moves
// the file to where the owner can get it back.
func (s *Store) Remove(name string, away func(file string) error) error {
	if !ValidName(name) {
		return fmt.Errorf("%q can't be a project name", name)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return away(s.file(name))
}

// Edit reads a project's file, lets change alter it and writes it back, with
// nothing in between. A project without a file starts empty. A file that can't
// be read is left alone: it may hold an edit with a typo in it.
func (s *Store) Edit(name string, change func(*Project) error) (Project, error) {
	if !ValidName(name) {
		return Project{}, fmt.Errorf("%q can't be a project name", name)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	p, err := s.read(name)
	if errors.Is(err, fs.ErrNotExist) {
		p = Project{Name: name}
	} else if err != nil {
		return p, fmt.Errorf("%s has a mistake in it, fix that first: %w", s.file(name), err)
	}
	if err := change(&p); err != nil {
		return p, err
	}
	if err := p.check(); err != nil {
		return p, err
	}
	var b bytes.Buffer
	if old, err := s.load(name); err == nil {
		for l := range strings.Lines(string(old)) { // the owner's comments
			if strings.HasPrefix(strings.TrimSpace(l), "#") {
				b.WriteString(strings.TrimRight(l, "\r\n") + "\n")
			}
		}
	}
	if err := toml.NewEncoder(&b).Encode(p); err != nil {
		return p, err
	}
	tmp, err := os.CreateTemp(s.dir, ".save-*")
	if err != nil {
		return p, err
	}
	defer os.Remove(tmp.Name()) // does nothing after the rename
	_, err = tmp.Write(b.Bytes())
	if err = errors.Join(err, tmp.Chmod(0o644), tmp.Close()); err != nil {
		return p, err
	}
	return p, os.Rename(tmp.Name(), s.file(name))
}
