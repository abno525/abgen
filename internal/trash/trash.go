// Package trash moves things to the desktop's trash, from where the owner can
// get them back. It follows the rules that all desktops share:
// https://specifications.freedesktop.org/trash-spec/latest/
package trash

import (
	"cmp"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"syscall"
	"time"
)

// Dir is the trash of the owner's home folder.
func Dir(home string) string {
	return filepath.Join(cmp.Or(os.Getenv("XDG_DATA_HOME"), filepath.Join(home, ".local", "share")), "Trash")
}

// place is the trash for what is at path: dir, or on another disk that disk's
// own, because things are moved there and not copied. top is where that disk
// begins.
func place(dir, path string) (trash, top string, err error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", "", err
	}
	here, err := disk(dir)
	if err != nil {
		return "", "", err
	}
	top = filepath.Dir(path)
	its, err := disk(top)
	if err != nil || its == here {
		return dir, "", err
	}
	for top != "/" {
		if above, err := disk(filepath.Dir(top)); err != nil {
			return "", "", err
		} else if above != its {
			break
		}
		top = filepath.Dir(top)
	}
	me := strconv.Itoa(os.Getuid())
	// One for all users has to be made so that nobody can take another one's place.
	if fi, err := os.Lstat(filepath.Join(top, ".Trash")); err == nil && fi.IsDir() && fi.Mode()&fs.ModeSticky != 0 {
		at := filepath.Join(top, ".Trash", me)
		if os.MkdirAll(at, 0o700) == nil && mine(at) {
			return at, top, nil
		}
	}
	at := filepath.Join(top, ".Trash-"+me)
	if err := os.MkdirAll(at, 0o700); err != nil {
		return "", "", fmt.Errorf("%s is on another disk than your trash, and that one has no trash of its own: %w", path, err)
	}
	if !mine(at) {
		return "", "", fmt.Errorf("%s isn't a trash of yours", at)
	}
	return at, top, nil
}

// disk is a variable for tests, where there is just one.
var disk = func(path string) (uint64, error) {
	fi, err := os.Stat(path)
	if err != nil {
		return 0, err
	}
	return fi.Sys().(*syscall.Stat_t).Dev, nil
}

func mine(dir string) bool {
	fi, err := os.Lstat(dir)
	return err == nil && fi.IsDir() && int(fi.Sys().(*syscall.Stat_t).Uid) == os.Getuid()
}

// Ready checks that Put can move a folder, before anything else is done to it.
func Ready(dir, path string) error {
	if _, err := os.Lstat(path); errors.Is(err, fs.ErrNotExist) {
		return nil
	} else if err != nil {
		return err
	}
	if _, _, err := place(dir, path); err != nil {
		return err
	}
	const write, search = 2, 1
	if err := syscall.Access(filepath.Dir(path), write|search); err != nil {
		return fmt.Errorf("nothing can be moved out of %s: %w", filepath.Dir(path), err)
	}
	return nil
}

// Put moves a file or folder into the trash dir, or into the one of the disk that
// it is on. A link goes by itself, without what it leads to. What isn't there
// needs no trash.
func Put(dir, path string) error {
	path, err := filepath.Abs(path)
	if err != nil {
		return err
	}
	if _, err := os.Lstat(path); errors.Is(err, fs.ErrNotExist) {
		return nil
	} else if err != nil {
		return err
	}
	dir, top, err := place(dir, path)
	if err != nil {
		return err
	}
	from := path
	if top != "" { // the disk may be somewhere else the next time
		from, _ = filepath.Rel(top, path)
	}
	files, infos := filepath.Join(dir, "files"), filepath.Join(dir, "info")
	if err := errors.Join(os.MkdirAll(files, 0o700), os.MkdirAll(infos, 0o700)); err != nil {
		return err
	}
	note := fmt.Sprintf("[Trash Info]\nPath=%s\nDeletionDate=%s\n", (&url.URL{Path: from}).EscapedPath(), time.Now().Format("2006-01-02T15:04:05"))
	for i := 1; ; i++ {
		name := filepath.Base(path)
		if i > 1 {
			name = fmt.Sprintf("%s (%d)", name, i)
		}
		// Whoever makes the note has the name.
		info, to := filepath.Join(infos, name+".trashinfo"), filepath.Join(files, name)
		f, err := os.OpenFile(info, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if errors.Is(err, fs.ErrExist) {
			continue
		} else if err != nil {
			return err
		}
		_, err = f.WriteString(note)
		if err := errors.Join(err, f.Close()); err != nil {
			os.Remove(info)
			return err
		}
		if _, err := os.Lstat(to); err == nil { // it has lost its note
			os.Remove(info)
			continue
		}
		if err := os.Rename(path, to); err != nil {
			os.Remove(info)
			if errors.Is(err, syscall.EXDEV) {
				return fmt.Errorf("%s is on another disk than its trash, so it can't be moved there", path)
			}
			return err
		}
		return nil
	}
}
