package gitsafe

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"
)

// Busy: something else works with the project's repository right now, or did
// since it was opened.
var Busy = errors.New("something else has changed the project's repository meanwhile")

// SaveCommit gives the first commit, which was made in the copy, to the project.
func (r *Repo) SaveCommit() error {
	root, err := os.OpenRoot(r.Dir)
	if err != nil {
		return err
	}
	defer root.Close()
	if r.fresh {
		tmp := fmt.Sprintf(".git-abgen-%d", time.Now().UnixNano())
		defer root.RemoveAll(tmp)
		if err := give(root, r.at, tmp); err != nil {
			return err
		}
		if err := root.Rename(tmp, ".git"); err != nil {
			return Busy // there is one now
		}
		r.fresh = false
		return nil
	}
	head, err := os.ReadFile(filepath.Join(r.at, "HEAD"))
	if err != nil {
		return err
	}
	now, err := root.ReadFile(".git/HEAD")
	ref, isBranch := strings.CutPrefix(strings.TrimSpace(string(head)), "ref: ")
	if err != nil || string(now) != string(head) || !isBranch {
		return Busy
	}
	tip, err := os.ReadFile(filepath.Join(r.at, filepath.FromSlash(ref)))
	if err != nil {
		return errors.New("git keeps the branches of this project in a way that abgen can't write. Make the first commit in a terminal")
	}
	if _, err := root.Lstat(".git/" + ref); err == nil {
		return Busy
	}
	if err := give(root, filepath.Join(r.at, "objects"), ".git/objects"); err != nil {
		return err
	}
	index, err := os.ReadFile(filepath.Join(r.at, "index"))
	if err != nil {
		return err
	}
	if err := replace(root, ".git/index", func([]byte) []byte { return index }); err != nil {
		return err
	}
	return replace(root, ".git/"+ref, func([]byte) []byte { return tip })
}

// SaveRemote writes a new remote into the project's settings.
func (r *Repo) SaveRemote(name, url string) error {
	return r.add(setting{name: "remote." + name + ".url", value: url}, setting{name: "remote." + name + ".fetch", value: "+refs/heads/*:refs/remotes/" + name + "/*"})
}

// SaveBranch notes that tip is what a branch has at the remote. With upstream,
// it also says that they belong together.
func (r *Repo) SaveBranch(remote, branch, tip string, upstream bool) error {
	if _, err := os.Lstat(filepath.Join(r.at, "reftable")); err == nil {
		return errors.New("git keeps the branches of this project in a way that abgen can't write")
	}
	root, err := os.OpenRoot(r.Dir)
	if err != nil {
		return err
	}
	defer root.Close()
	if err := replace(root, path.Join(".git/refs/remotes", remote, branch), func([]byte) []byte { return []byte(tip + "\n") }); err != nil || !upstream {
		return err
	}
	return r.add(setting{name: "branch." + branch + ".remote", value: remote}, setting{name: "branch." + branch + ".merge", value: "refs/heads/" + branch})
}

func (r *Repo) add(all ...setting) error {
	root, err := os.OpenRoot(r.Dir)
	if err != nil {
		return err
	}
	defer root.Close()
	return replace(root, ".git/config", func(was []byte) []byte {
		if len(was) > 0 && was[len(was)-1] != '\n' {
			was = append(was, '\n')
		}
		for _, s := range all {
			was = append(was, s.String()...)
		}
		return was
	})
}

// replace writes a file in .git as git does: with a lock beside it, which then
// takes its place.
func replace(root *os.Root, name string, change func(was []byte) []byte) error {
	if err := root.MkdirAll(path.Dir(name), 0o755); err != nil {
		return err
	}
	lock := name + ".lock"
	f, err := root.OpenFile(lock, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if errors.Is(err, fs.ErrExist) {
		return Busy
	} else if err != nil {
		return err
	}
	was, err := root.ReadFile(name)
	if errors.Is(err, fs.ErrNotExist) {
		err = nil
	}
	if err == nil {
		_, err = f.Write(change(was))
	}
	if err = errors.Join(err, f.Close()); err == nil {
		err = root.Rename(lock, name)
	}
	if err != nil {
		root.Remove(lock)
	}
	return err
}

// give copies a folder of ours into the project. A file that is there stays: with
// git's objects, the same name means the same content.
func give(root *os.Root, from, to string) error {
	return filepath.WalkDir(from, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(from, p)
		if err != nil {
			return err
		}
		name := path.Join(to, filepath.ToSlash(rel))
		if d.IsDir() {
			return root.MkdirAll(name, 0o755)
		}
		if d.Name() == "alternates" { // that's how the copy reads the project's
			return nil
		}
		fi, err := d.Info()
		if err != nil {
			return err
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		f, err := root.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, fi.Mode().Perm())
		if errors.Is(err, fs.ErrExist) {
			return nil
		} else if err != nil {
			return err
		}
		_, err = f.Write(b)
		return errors.Join(err, f.Close())
	})
}
