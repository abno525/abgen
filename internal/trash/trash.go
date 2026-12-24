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
	"syscall"
	"time"
)

// Dir is the trash of the owner's home folder.
func Dir(home string) string {
	return filepath.Join(cmp.Or(os.Getenv("XDG_DATA_HOME"), filepath.Join(home, ".local", "share")), "Trash")
}

// Put moves a file or folder into the trash dir. A link goes by itself, without
// what it leads to. What isn't there needs no trash.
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
	files, infos := filepath.Join(dir, "files"), filepath.Join(dir, "info")
	if err := errors.Join(os.MkdirAll(files, 0o700), os.MkdirAll(infos, 0o700)); err != nil {
		return err
	}
	note := fmt.Sprintf("[Trash Info]\nPath=%s\nDeletionDate=%s\n", (&url.URL{Path: path}).EscapedPath(), time.Now().Format("2006-01-02T15:04:05"))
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
				return fmt.Errorf("%s is on another disk than the trash, so it can't be moved there", path)
			}
			return err
		}
		return nil
	}
}
