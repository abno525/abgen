package gitsafe

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func repo(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	if out, err := exec.Command("git", "init", "-q", dir).CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	return dir
}

func write(t *testing.T, p, s string) {
	t.Helper()
	os.MkdirAll(filepath.Dir(p), 0o755)
	if err := os.WriteFile(p, []byte(s), 0o755); err != nil {
		t.Fatal(err)
	}
}

func TestCheck(t *testing.T) {
	t.Parallel()
	for what, c := range map[string]struct {
		change func(git string)
		want   string // in the only reason; empty: no reason
	}{
		"fresh": {func(string) {}, ""},
		"plain remote": {func(g string) {
			write(t, g+"/config", "[core]\n\tbare = false\n[remote \"origin\"]\n\turl = https://github.com/a/b.git\n")
		}, ""},
		"hook":      {func(g string) { write(t, g+"/hooks/pre-commit", "#!/bin/sh\n") }, "pre-commit"},
		"fsmonitor": {func(g string) { write(t, g+"/config", "[core]\n\tfsmonitor = /tmp/x\n") }, "core.fsmonitor"},
		"one line":  {func(g string) { write(t, g+"/config", "[core] sshCommand = x\n") }, "core.sshcommand"},
		"filter":    {func(g string) { write(t, g+"/config", "[filter \"a\"]\n\tclean = x\n") }, "filter.a.clean"},
		"include":   {func(g string) { write(t, g+"/config", "[include]\n\tpath = /tmp/more\n") }, "include.path"},
		"protocol":  {func(g string) { write(t, g+"/config", "[protocol \"ext\"]\n\tallow = always\n") }, "protocol.ext.allow"},
		// Ways to write a setting that a simple reader misses, but git doesn't.
		"after a backslash value": {func(g string) { write(t, g+"/config", "[a]\n\tdir = C:\\\\\n[filter \"x\"]\n\tclean = y\n") }, "a.dir"},
		"after a comment":         {func(g string) { write(t, g+"/config", "# ends in \\\n[filter \"x\"]\n\tclean = y\n") }, "filter.x.clean"},
		"two sections on a line":  {func(g string) { write(t, g+"/config", "[core] [filter \"x\"]\n\tclean = y\n") }, "filter.x.clean"},
		"tab in the header":       {func(g string) { write(t, g+"/config", "[filter\t\"x\"]\n\tclean = y\n") }, "filter.x.clean"},
		"bracket in the name":     {func(g string) { write(t, g+"/config", "[filter \"x]\"]\n\tclean = y\n") }, "filter.x].clean"},
		"byte order mark":         {func(g string) { write(t, g+"/config", "\ufeff[filter \"x\"]\n\tclean = y\n") }, "filter.x.clean"},
		"hook setting":            {func(g string) { write(t, g+"/config", "[hook \"y\"]\n\tcommand = y\n") }, "hook.y.command"},
		"lfs extension":           {func(g string) { write(t, g+"/config", "[lfs \"extension.foo\"]\n\tclean = y\n") }, "lfs.extension.foo.clean"},
		"broken config":           {func(g string) { write(t, g+"/config", "[core\n") }, "can't be read"},
		"linked objects": {func(g string) {
			os.Rename(g+"/objects", g+"/objects-moved")
			os.Symlink(g+"/objects-moved", g+"/objects")
		}, ".git/objects"},
		"empty alternates": {func(g string) { write(t, g+"/objects/info/alternates", "") }, ""},
		"linked alternates": {func(g string) {
			os.MkdirAll(g+"/objects/info", 0o755)
			os.Symlink("/dev/null", g+"/objects/info/alternates")
		}, "alternates"},
		"alternates": {func(g string) { write(t, g+"/objects/info/alternates", "/x\n") }, "alternates"},
		"link": {func(g string) {
			os.Rename(g, g+"-moved")
			os.Symlink(g+"-moved", g)
		}, ".git"},
		"gitdir file": {func(g string) {
			os.RemoveAll(g)
			write(t, g, "gitdir: /tmp/elsewhere\n")
		}, ".git"},
	} {
		dir := repo(t)
		c.change(filepath.Join(dir, ".git"))
		got := Check(dir)
		if c.want == "" && len(got) != 0 || c.want != "" && (len(got) == 0 || !strings.Contains(got[0], c.want)) {
			t.Errorf("%s: got %q, want one with %q", what, got, c.want)
		}
	}
}

func TestUnreadableConfigIsNotSafe(t *testing.T) {
	t.Parallel()
	dir := repo(t)
	os.Remove(filepath.Join(dir, ".git", "config"))
	os.Symlink("/dev/null", filepath.Join(dir, ".git", "config"))
	if got := Check(dir); len(got) != 1 {
		t.Fatalf("got %q", got)
	}
}
