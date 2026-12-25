package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"

	"github.com/abno525/abgen/internal/catalog"
)

// places says where the list, the conversations and the downloads for each
// folder of projects are. Two folders can have projects of the same name, and
// those have nothing to do with each other.
type places struct {
	Last string            `json:"last"` // the folder that was used the last time
	In   map[string]string `json:"in"`   // by folder: below the data folder. The first one has all of it.
}

// place finds the one for a folder, or makes a new one. A folder that was moved
// or renamed keeps its own.
func (p *panel) place(projects string, save bool) (string, error) {
	file := filepath.Join(p.data, "places.json")
	var all places
	b, err := os.ReadFile(file)
	if err == nil {
		err = json.Unmarshal(b, &all)
	} else if errors.Is(err, fs.ErrNotExist) {
		all, err = places{projects, map[string]string{projects: "."}}, nil
	}
	if err != nil {
		return "", fmt.Errorf("%s: %w", file, err)
	}
	at, known := all.In[projects]
	if !known {
		for other, there := range all.In { // by another path
			if a, err := os.Stat(other); err == nil {
				if b, err := os.Stat(projects); err == nil && os.SameFile(a, b) {
					at, known = there, true
				}
			}
		}
	}
	if was, ok := all.In[all.Last]; !known && ok && p.moved(all.Last, projects, was) {
		at, known = was, true
		delete(all.In, all.Last)
	}
	for n := 2; !known; n++ {
		at = fmt.Sprintf("folders/%d", n)
		_, err := os.Lstat(filepath.Join(p.data, at))
		known = errors.Is(err, fs.ErrNotExist)
	}
	if save {
		all.In[projects], all.Last = at, projects
		now, err := json.MarshalIndent(all, "", "  ")
		if err != nil {
			return "", err
		}
		if string(now) != string(b) {
			if err := errors.Join(os.MkdirAll(filepath.Join(p.data, at), 0o755), os.WriteFile(file+".new", now, 0o644), os.Rename(file+".new", file)); err != nil {
				return "", err
			}
		}
	}
	return filepath.Join(p.data, at), nil
}

// moved: the old folder is gone, and the new one has a project of it, or there
// were none yet. A folder on a disk that isn't plugged in is gone, too.
func (p *panel) moved(old, now, at string) bool {
	if _, err := os.Stat(old); !errors.Is(err, fs.ErrNotExist) {
		return false
	}
	var names []string
	homes, _ := os.ReadDir(filepath.Join(p.data, at, "homes"))
	for _, h := range homes {
		names = append(names, h.Name())
	}
	if store, err := catalog.Open(filepath.Join(p.data, at, "catalog")); err == nil {
		all, _ := store.List()
		for _, c := range all {
			if c.Status != "idea" {
				names = append(names, c.Name)
			}
		}
	}
	return len(names) == 0 || slices.ContainsFunc(names, func(n string) bool {
		_, err := os.Stat(filepath.Join(now, n))
		return err == nil
	})
}
