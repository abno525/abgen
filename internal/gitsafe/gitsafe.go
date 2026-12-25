// Package gitsafe lets git look at a project without trusting the project's
// repository. An agent can write everything in the folder, .git included, at any
// time. Git would run the hooks and some of the settings that it finds there, and
// would write to wherever a link in there leads.
//
// So git gets a copy of what it needs to know: the settings that can't start
// anything, the branches and the list of files. It writes only there. From the
// project it reads the objects and the files, which are nothing but data. What
// the project should keep is written into it here, inside its folder, by name.
package gitsafe

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
)

const (
	maxConfig = 1 << 20
	maxRef    = 4 << 10
	maxList   = 512 << 20 // the index and the packed branches
	maxRefs   = 200_000
)

// Repo is a project's repository, as it was when it was opened.
type Repo struct {
	Dir string // the project

	tmp, at string // our copy is in tmp/.git
	fresh   bool   // the project has none yet
}

// Open copies what git needs to know about the project in dir. A project without
// a repository gets a new one, which stays in the copy until SaveCommit. If there
// are reasons not to run git there, it returns those instead.
func Open(dir string) (r *Repo, why []string, err error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, nil, err
	}
	defer root.Close()
	tmp, err := os.MkdirTemp("", "abgen-git-")
	if err != nil {
		return nil, nil, err
	}
	r = &Repo{Dir: dir, tmp: tmp, at: filepath.Join(tmp, ".git")}
	if fi, no := root.Lstat(".git"); errors.Is(no, fs.ErrNotExist) {
		r.fresh = true
		err = r.init()
	} else if no != nil || !fi.IsDir() {
		why = []string{".git points to somewhere else"}
	} else if why = dangers(root); len(why) == 0 {
		why, err = r.copy(root)
	}
	if err != nil || len(why) > 0 {
		r.Close()
		return nil, why, err
	}
	return r, nil, nil
}

// Close throws the copy away.
func (r *Repo) Close() {
	if r != nil {
		os.RemoveAll(r.tmp)
	}
}

// Env makes git use the copy, and nothing else, for the project's files. It
// doesn't tidy up there: that would go on in the background after git has ended.
func (r *Repo) Env() []string {
	return []string{"GIT_DIR=" + r.at, "GIT_WORK_TREE=" + r.Dir, "GIT_NO_REPLACE_OBJECTS=1", "GIT_NO_LAZY_FETCH=1",
		"GIT_CONFIG_COUNT=2", "GIT_CONFIG_KEY_0=maintenance.auto", "GIT_CONFIG_VALUE_0=false", "GIT_CONFIG_KEY_1=gc.auto", "GIT_CONFIG_VALUE_1=0"}
}

func (r *Repo) init() error {
	cmd := exec.Command("git", "init", "--quiet", "--initial-branch=main", ".")
	cmd.Dir = r.tmp
	cmd.Env = slices.DeleteFunc(os.Environ(), func(s string) bool {
		return strings.HasPrefix(s, "GIT_DIR=") || strings.HasPrefix(s, "GIT_WORK_TREE=") || strings.HasPrefix(s, "GIT_INDEX_FILE=")
	})
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("git init: %s", strings.TrimSpace(string(out)))
	}
	return nil
}

// dangers finds what would make git behave otherwise than the owner expects, and
// what the copy leaves out: a push without the hook that belongs to it could
// forget half of it.
func dangers(root *os.Root) (out []string) {
	if fi, err := root.Lstat(".git/hooks"); err == nil {
		entries, err := list(root, ".git/hooks")
		if !fi.IsDir() || err != nil {
			out = append(out, ".git/hooks points to somewhere else")
			entries = nil
		}
		for _, e := range entries {
			if !strings.HasSuffix(e.Name(), ".sample") {
				out = append(out, "git would run the hook "+strconv.Quote(e.Name()))
			}
		}
	}
	for _, f := range []string{"objects/info/alternates", "commondir"} {
		// Claude Code's sandbox leaves an empty alternates file in many
		// repositories. It points nowhere.
		if fi, err := root.Lstat(".git/" + f); err == nil && !(fi.Mode().IsRegular() && fi.Size() == 0) {
			out = append(out, ".git/"+f+" makes git read another folder")
		}
	}
	for _, d := range []string{"objects", "refs"} {
		if fi, err := root.Lstat(".git/" + d); err == nil && !fi.IsDir() {
			out = append(out, ".git/"+d+" points to somewhere else")
		}
	}
	return out
}

// elsewhere is a file of git's that isn't one.
type elsewhere string

func (e elsewhere) Error() string { return string(e) + " points to somewhere else" }

func (r *Repo) copy(root *os.Root) (why []string, err error) {
	if err := errors.Join(os.MkdirAll(filepath.Join(r.at, "objects", "info"), 0o700), os.Mkdir(filepath.Join(r.at, "info"), 0o700)); err != nil {
		return nil, err
	}
	config, why, err := r.config(root)
	if err != nil || len(why) > 0 {
		return why, err
	}
	objects := strconv.Quote(filepath.Join(r.Dir, ".git", "objects")) + "\n"
	if err := errors.Join(os.WriteFile(filepath.Join(r.at, "config"), []byte(config), 0o600),
		os.WriteFile(filepath.Join(r.at, "objects", "info", "alternates"), []byte(objects), 0o600)); err != nil {
		return nil, err
	}
	files := []string{"HEAD", "packed-refs", "shallow", "index", "info/exclude", "info/attributes"}
	entries, _ := list(root, ".git")
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), "sharedindex.") {
			files = append(files, e.Name())
		}
	}
	left := maxRefs
	for _, err := range []error{r.files(root, files), r.tree(root, "refs", &left), r.tree(root, "reftable", &left)} {
		if e := elsewhere(""); errors.As(err, &e) {
			return []string{e.Error()}, nil
		} else if err != nil {
			return nil, err
		}
	}
	if _, err := os.Lstat(filepath.Join(r.at, "HEAD")); err != nil {
		return nil, errors.New("its .git isn't complete: there is no HEAD")
	}
	return nil, nil
}

func (r *Repo) files(root *os.Root, names []string) error {
	for _, n := range names {
		if err := r.file(root, n, maxList); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
	}
	return nil
}

// tree copies the small files of a folder in .git.
func (r *Repo) tree(root *os.Root, dir string, left *int) error {
	entries, err := list(root, ".git/"+dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	} else if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Join(r.at, dir), 0o700); err != nil {
		return err
	}
	for _, e := range entries {
		n := path.Join(dir, e.Name())
		if *left--; *left < 0 {
			return errors.New("it has too many branches for abgen")
		}
		switch most := int64(maxRef); {
		case n == "refs/replace" || strings.HasSuffix(n, ".lock"):
		case e.IsDir():
			if err := r.tree(root, n, left); err != nil {
				return err
			}
		default:
			if dir == "reftable" {
				most = maxList
			}
			if err := r.file(root, n, most); err != nil && !errors.Is(err, fs.ErrNotExist) {
				return err
			}
		}
	}
	return nil
}

func (r *Repo) file(root *os.Root, name string, most int64) error {
	in, fi, err := plain(root, ".git/"+name, most)
	if err != nil {
		return err
	}
	defer in.Close()
	to := filepath.Join(r.at, name)
	out, err := os.OpenFile(to, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	_, err = io.Copy(out, io.LimitReader(in, most))
	if err := errors.Join(err, out.Close()); err != nil {
		return err
	}
	// Git takes a file that is older than the index for unchanged. A copy that
	// looks younger would hide a change.
	return os.Chtimes(to, fi.ModTime(), fi.ModTime())
}

// plain opens a file that is nothing but a file.
func plain(root *os.Root, name string, most int64) (*os.File, fs.FileInfo, error) {
	if fi, err := root.Lstat(name); err != nil {
		return nil, nil, err
	} else if !fi.Mode().IsRegular() {
		return nil, nil, elsewhere(name)
	}
	f, err := root.OpenFile(name, os.O_RDONLY|syscall.O_NONBLOCK, 0) // it may be a pipe by now
	if err != nil {
		return nil, nil, err
	}
	fi, err := f.Stat()
	if err == nil && !fi.Mode().IsRegular() {
		err = elsewhere(name)
	} else if err == nil && fi.Size() > most {
		err = fmt.Errorf("%s is too large", name)
	}
	if err != nil {
		f.Close()
		return nil, nil, err
	}
	return f, fi, nil
}

func list(root *os.Root, name string) ([]fs.DirEntry, error) {
	d, err := root.OpenFile(name, os.O_RDONLY|syscall.O_NONBLOCK|syscall.O_DIRECTORY, 0)
	if err != nil {
		return nil, err
	}
	defer d.Close()
	return d.ReadDir(-1)
}

// config writes the project's settings anew, if all of them are harmless.
func (r *Repo) config(root *os.Root) (text string, why []string, err error) {
	var out strings.Builder
	for _, f := range []string{"config", "config.worktree"} {
		all, err := r.settings(root, f)
		if err != nil && (f == "config" || !errors.Is(err, fs.ErrNotExist)) {
			why = append(why, ".git/"+f+" can't be read")
		}
		for _, s := range all {
			if !isHarmless(s.name) {
				why = append(why, ".git/"+f+" sets "+strconv.Quote(s.name)+", which might start a program")
			} else if s.name != "extensions.worktreeconfig" { // both are in one file now
				out.WriteString(s.String())
			}
		}
	}
	return out.String(), why, nil
}

type setting struct {
	name, value string
	bare        bool // without a value, which means yes
}

var inQuotes = strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\n", `\n`, "\t", `\t`, "\b", `\b`)

// String is a section of its own, as in a config file.
func (s setting) String() string {
	section, rest, _ := strings.Cut(s.name, ".")
	i := strings.LastIndexByte(rest, '.')
	if i >= 0 {
		section += ` "` + strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(rest[:i]) + `"`
	}
	line := "[" + section + "]\n\t" + rest[i+1:]
	if !s.bare {
		line += ` = "` + inQuotes.Replace(s.value) + `"`
	}
	return line + "\n"
}

// settings returns what is in a git config file. It is read by git itself: a
// reader of our own would disagree with it somewhere. Git is started outside the
// folder, with a copy of the file, and told not to follow includes.
func (r *Repo) settings(root *os.Root, name string) ([]setting, error) {
	in, _, err := plain(root, ".git/"+name, maxConfig)
	if err != nil {
		return nil, err
	}
	defer in.Close()
	b, err := io.ReadAll(io.LimitReader(in, maxConfig))
	if err != nil {
		return nil, err
	}
	p := filepath.Join(r.tmp, name)
	if err := os.WriteFile(p, b, 0o600); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "git", "config", "--file", p, "--no-includes", "-z", "--list")
	cmd.Dir = "/"
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "LC_ALL=C", "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null"}
	out, err := cmd.Output()
	if err != nil {
		return nil, err
	}
	var all []setting
	for s := range strings.SplitSeq(strings.TrimSuffix(string(out), "\x00"), "\x00") {
		if name, value, has := strings.Cut(s, "\n"); name != "" {
			all = append(all, setting{name, value, !has})
		}
	}
	return all, nil
}

// harmless settings only change what git shows or where it looks for branches.
// Everything else is refused: a list of the dangerous ones would miss some.
var harmless = map[string]string{
	"core":       "repositoryformatversion filemode bare logallrefupdates ignorecase precomposeunicode symlinks autocrlf safecrlf eol quotepath",
	"extensions": "objectformat refstorage worktreeconfig partialclone",
	"remote":     "url pushurl fetch push tagopt prune mirror promisor partialclonefilter gh-resolved",
	"branch":     "remote merge rebase pushremote description vscode-merge-base gh-merge-base",
	"user":       "name email",
	"init":       "defaultbranch",
	"pull":       "rebase ff",
	"push":       "default autosetupremote",
	"fetch":      "prune",
	"submodule":  "url active",
	"lfs":        "repositoryformatversion access",
}

func isHarmless(name string) bool {
	section, rest, _ := strings.Cut(name, ".")
	key := rest[strings.LastIndexByte(rest, '.')+1:]
	return slices.Contains(strings.Fields(harmless[section]), key)
}
