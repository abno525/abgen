// Package keys keeps the owner's keys, each in a file that only the owner can
// read.
package keys

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// Read returns the key, or nothing if there is none.
func Read(file string) string {
	b, _ := os.ReadFile(file)
	return strings.TrimSpace(string(b))
}

// Save writes the file in one step: whoever reads it gets the old key or the new.
func Save(file, key string) error {
	dir := filepath.Dir(file)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".key-") // only the owner can read it
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	_, err = tmp.WriteString(key + "\n")
	if err := errors.Join(err, tmp.Close()); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), file)
}

// Remove deletes a key. It may be gone already.
func Remove(file string) error {
	if err := os.Remove(file); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}
