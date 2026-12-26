package box

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/abno525/abgen/internal/catalog"
)

// Environment is what abgen keeps for a project outside its folder: a home folder
// with conversations, logins and what was installed, downloads, and a container
// while it is open.
type Environment struct {
	Name      string    `json:"name"`
	Open      bool      `json:"open,omitempty"`
	Gone      bool      `json:"gone,omitempty"` // the project itself isn't there any more
	Home      int64     `json:"home"`           // bytes on the disk
	Downloads int64     `json:"downloads"`
	Used      time.Time `json:"used"`
}

// Environments returns all of them, the largest first.
func (b *Boxes) Environments(ctx context.Context) ([]Environment, error) {
	open, err := b.List(ctx)
	if err != nil {
		return nil, err
	}
	var all []Environment
	for _, dir := range []string{"homes", "caches"} {
		found, err := os.ReadDir(filepath.Join(b.Data, dir))
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return nil, err
		}
		for _, d := range found {
			n := d.Name()
			if d.IsDir() && n[0] != '.' && !slices.ContainsFunc(all, func(e Environment) bool { return e.Name == n }) {
				_, no := os.Stat(filepath.Join(b.Root, n))
				all = append(all, Environment{Name: n, Gone: no != nil, Open: slices.ContainsFunc(open, func(s State) bool { return s.Name == n })})
			}
		}
	}
	var wg sync.WaitGroup
	for i := range all {
		e := &all[i]
		wg.Go(func() {
			var home, cache time.Time
			e.Home, home = size(filepath.Join(b.Data, "homes", e.Name))
			e.Downloads, cache = size(b.cache(e.Name))
			if e.Used = home; cache.After(home) {
				e.Used = cache
			}
		})
	}
	wg.Wait()
	slices.SortFunc(all, func(a, b Environment) int {
		if a.Home+a.Downloads != b.Home+b.Downloads {
			return int(max(-1, min(1, b.Home+b.Downloads-a.Home-a.Downloads)))
		}
		return strings.Compare(a.Name, b.Name)
	})
	return all, nil
}

// size is what a folder takes on the disk, and when something in it last changed.
func size(dir string) (bytes int64, changed time.Time) {
	seen := map[uint64]bool{}
	filepath.WalkDir(dir, func(_ string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil // it was just deleted
		}
		fi, err := d.Info()
		if err != nil {
			return nil
		}
		st := fi.Sys().(*syscall.Stat_t)
		if st.Nlink > 1 && !d.IsDir() {
			if seen[st.Ino] {
				return nil // the same file under another name
			}
			seen[st.Ino] = true
		}
		bytes += st.Blocks * 512
		if fi.ModTime().After(changed) {
			changed = fi.ModTime()
		}
		return nil
	})
	return bytes, changed
}

// What stays of a project's home when its environment is removed. The keys for
// other machines are a permission that the owner gave, and takes back elsewhere.
var (
	staysAlways = []string{".ssh"}
	talks       = []string{".claude/projects", ".claude/history.jsonl", deepSeek + "/projects", deepSeek + "/history.jsonl", ".abgen/tabs", ".abgen/preview"}
)

// Discard ends a project's container and removes its environment, which is made
// anew when the project is opened again. The project's folder isn't touched. The
// home goes where away puts it, without Claude's login, and the downloads are
// deleted. With keep, the conversations stay.
func (b *Boxes) Discard(ctx context.Context, name string, keep bool, away func(path string) error) error {
	if !catalog.ValidName(name) {
		return fmt.Errorf("%q can't be a project name", name)
	}
	defer b.lock(name)()
	if err := b.stop(ctx, name); err != nil {
		return err
	}
	if err := logout(filepath.Join(b.Data, "homes", name)); err != nil {
		return err
	}
	stays := staysAlways
	if keep {
		stays = slices.Concat(staysAlways, talks)
	}
	old, err := setAside(b.Data, name, stays)
	if err != nil {
		return err
	}
	return errors.Join(away(old), b.dropCache(name))
}

// setAside gives a project a new home that has only what stays of the old one,
// and returns where the old one is now. Its name there says in the trash what it is.
func setAside(data, name string, stays []string) (string, error) {
	home, aside := path.Join("homes", name), path.Join("removed", name+" environment "+time.Now().Format("2006-01-02 150405"))
	old := filepath.Join(data, aside)
	root, err := os.OpenRoot(data)
	if err != nil {
		return "", err
	}
	defer root.Close()
	if err := root.MkdirAll("removed", 0o700); err != nil {
		return "", err
	}
	if err := root.Rename(home, aside); errors.Is(err, fs.ErrNotExist) {
		return old, nil // there are only downloads
	} else if err != nil {
		return "", err
	}
	for _, s := range stays {
		if !noLinks(root, path.Join(aside, s)) {
			continue
		}
		err := root.MkdirAll(path.Join(home, path.Dir(s)), 0o700)
		if err = errors.Join(err, root.Rename(path.Join(aside, s), path.Join(home, s))); err != nil {
			return "", fmt.Errorf("the rest is in %s: %w", old, err)
		}
	}
	return old, nil
}

// noLinks: a file or folder is there, and no part of its path is a link. An agent
// could make one that leads into another project's home.
func noLinks(root *os.Root, p string) bool {
	for at := p; at != "."; at = path.Dir(at) {
		fi, err := root.Lstat(at)
		if err != nil || !fi.IsDir() && !(at == p && fi.Mode().IsRegular()) {
			return false
		}
	}
	return true
}
