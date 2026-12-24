package machines

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

var (
	word = `[A-Za-z0-9_][A-Za-z0-9._-]*`
	own  = regexp.MustCompile(`^(?:` + word + `@)?` + word + `(?::(\d{1,5}))?$`)
	bare = regexp.MustCompile(`^` + word + `$`)
)

// destination checks a machine's name, as the owner writes it, and turns it into
// what ssh takes: "workbox", "ann@10.0.0.2" or "ann@box:2222".
func destination(name string) (string, error) {
	m := own.FindStringSubmatch(name)
	if m == nil {
		return "", fmt.Errorf("%q isn't a machine's name. It looks like workbox, ann@10.0.0.2 or ann@box:2222", name)
	}
	if m[1] == "" {
		return name, nil
	}
	if port, _ := strconv.Atoi(m[1]); port < 1 || port > 65535 {
		return "", fmt.Errorf("there is no port %s", m[1])
	}
	return "ssh://" + name, nil
}

const letters = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ"

// hosts returns the machines that ssh's settings name, in their order: not
// patterns, and not places that are only there for git. dir is where files that
// are included come from.
func hosts(file, dir string) []string {
	var out, block []string
	git := false
	end := func() {
		for _, h := range block {
			if !git && !slices.Contains(out, h) {
				out = append(out, h)
			}
		}
		block, git = nil, false
	}
	var read func(file string, depth int)
	read = func(file string, depth int) {
		b, err := os.ReadFile(file)
		if err != nil || depth > 16 { // as ssh does it, files that aren't there don't count
			return
		}
		for l := range strings.Lines(string(b)) {
			l = strings.TrimSpace(l)
			key := l[:len(l)-len(strings.TrimLeft(l, letters))]
			rest := strings.TrimPrefix(strings.TrimSpace(l[len(key):]), "=") // "Host x" or "Host=x"
			args := strings.Fields(strings.ReplaceAll(rest, `"`, " "))
			switch strings.ToLower(key) {
			case "host":
				end()
				for _, h := range args {
					if bare.MatchString(h) && h != "github.com" && h != "gitlab.com" && h != "codeberg.org" {
						block = append(block, h)
					}
				}
			case "match":
				end()
			case "user":
				git = git || len(args) > 0 && args[0] == "git"
			case "include":
				for _, p := range args {
					if home, err := os.UserHomeDir(); err == nil && strings.HasPrefix(p, "~/") {
						p = filepath.Join(home, p[2:])
					} else if !filepath.IsAbs(p) {
						p = filepath.Join(dir, p)
					}
					found, _ := filepath.Glob(p)
					for _, f := range found {
						read(f, depth+1)
					}
				}
			}
		}
	}
	read(file, 0)
	end()
	return out
}
