// Package settings keeps what differs from owner to owner, in one small file.
package settings

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/BurntSushi/toml"
	"github.com/abno525/abgen/internal/catalog"
	"github.com/abno525/abgen/internal/keys"
)

type Settings struct {
	Projects string `toml:"projects"`          // the folder with all of them
	Domain   string `toml:"domain,omitempty"`  // new sites get an address below it
	Links    string `toml:"links,omitempty"`   // the KV namespace with the links that the domain's front page shows
	Catalog  string `toml:"catalog,omitempty"` // the folder with the list, if it isn't the usual one
}

// Read returns the settings. First: there are none yet, so these are the usual ones.
func Read(file, home string) (s Settings, first bool, err error) {
	s.Projects = filepath.Join(home, "Projects")
	b, err := os.ReadFile(file)
	if errors.Is(err, fs.ErrNotExist) {
		return s, true, nil
	} else if err != nil {
		return s, false, err
	}
	md, err := toml.Decode(string(b), &s)
	if extra := md.Undecoded(); err == nil && len(extra) > 0 {
		err = fmt.Errorf("unknown setting %q", extra[0].String())
	}
	if err == nil {
		s.Projects, err = Folder(s.Projects, home)
	}
	if err == nil {
		s.Domain, err = Domain(s.Domain)
	}
	if err != nil {
		return s, false, fmt.Errorf("%s: %w", file, err)
	}
	if in, ok := strings.CutPrefix(s.Catalog, "~/"); ok {
		s.Catalog = filepath.Join(home, in)
	}
	return s, false, nil
}

// Save writes them down.
func Save(file string, s Settings) error {
	b, err := toml.Marshal(s)
	if err != nil {
		return err
	}
	return keys.Save(file, "# abgen's settings. README.md says what they mean.\n"+strings.TrimSpace(string(b)))
}

// Folder checks a folder for projects. Each folder in it is shown as a project,
// and an agent may get it, so it can't be one with the owner's other things.
func Folder(path, home string) (string, error) {
	if in, ok := strings.CutPrefix(path+"/", "~/"); ok {
		path = filepath.Join(home, in)
	}
	if !filepath.IsAbs(path) {
		return "", errors.New("write the whole path of the folder, such as ~/Projects")
	}
	path = filepath.Clean(path)
	if strings.Contains(path, ":") {
		return "", errors.New("podman doesn't take a folder with a colon in its name")
	}
	real := path // where it leads to, as far as it is there
	for at, rest := path, ""; ; at, rest = filepath.Dir(at), filepath.Join(filepath.Base(at), rest) {
		if to, err := filepath.EvalSymlinks(at); err == nil {
			real = filepath.Join(to, rest)
			break
		} else if !errors.Is(err, fs.ErrNotExist) {
			return "", err
		}
	}
	if to, err := filepath.EvalSymlinks(home); err == nil {
		home = to
	}
	if fi, err := os.Stat(real); err == nil && !fi.IsDir() {
		return "", fmt.Errorf("%s isn't a folder", path)
	}
	if in, err := filepath.Rel(real, home); err != nil || filepath.IsLocal(in) {
		return "", errors.New("choose a folder that is only for projects. This one has everything of yours in it")
	}
	if in, err := filepath.Rel(home, real); err == nil && strings.HasPrefix(in, ".") && !strings.HasPrefix(in, "../") {
		return "", errors.New("choose a folder that isn't hidden. Programs keep their settings in those")
	}
	return path, nil
}

// Domain checks one, and takes it from an address. It may be empty.
func Domain(s string) (string, error) {
	s = strings.ToLower(strings.TrimSpace(s))
	s = strings.TrimPrefix(strings.TrimPrefix(s, "https://"), "http://")
	s = strings.TrimSuffix(strings.TrimPrefix(s, "*."), "/")
	switch {
	case s == "":
		return "", nil
	case s == "workers.dev" || strings.HasSuffix(s, ".workers.dev"):
		return "", errors.New("leave the domain empty for that: new sites then get an address at workers.dev")
	case !catalog.ValidDomain(s):
		return "", fmt.Errorf("%q isn't a domain. Write it like example.org", s)
	}
	return s, nil
}

// Short is a path as people write it.
func Short(path, home string) string {
	if in, err := filepath.Rel(home, path); err == nil && filepath.IsLocal(in) && in != "." {
		return "~/" + in
	}
	return path
}
