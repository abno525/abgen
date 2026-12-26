// Package image holds the files of the container images. A change in one of them
// gives its image a new name, so it's built again when it is next needed.
package image

import (
	"crypto/sha256"
	"embed"
	"fmt"
	"io/fs"
)

//go:embed Containerfile documents fonts.conf gate gitconfig hosts preview session tmux.conf
var main embed.FS

//go:embed deploy
var deploy embed.FS

// Image is one that abgen builds.
type Image struct {
	Repo  string
	Files fs.FS
}

// Main is what every project's container uses. Deploy puts projects online.
var (
	Main   = Image{"localhost/abgen", main}
	Deploy = Image{"localhost/abgen-deploy", sub(deploy, "deploy")}
)

func sub(f fs.FS, dir string) fs.FS {
	s, err := fs.Sub(f, dir)
	if err != nil {
		panic(err) // only for a name that is no path
	}
	return s
}

// Tag is the image's name.
func (i Image) Tag() string {
	h := sha256.New()
	fs.WalkDir(i.Files, ".", func(p string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			b, _ := fs.ReadFile(i.Files, p)
			fmt.Fprintf(h, "%s %d\n%s", p, len(b), b)
		}
		return err
	})
	return fmt.Sprintf("%s:%x", i.Repo, h.Sum(nil)[:6])
}
