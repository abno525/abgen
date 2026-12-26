package box

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"

	"github.com/abno525/abgen/internal/github"
)

// put writes files, given as path and content, below dir.
// Projects in the tests have names that the owner's can have too. So the tests
// get a podman that does nothing, except those for the real one.
func TestMain(m *testing.M) {
	if os.Getenv("ABGEN_PODMAN") == "" {
		dir, err := os.MkdirTemp("", "no-podman-")
		if err == nil {
			err = os.WriteFile(filepath.Join(dir, "podman"), []byte("#!/bin/sh\necho there is no podman in tests >&2\nexit 125\n"), 0o755)
		}
		if err != nil {
			panic(err)
		}
		os.Setenv("PATH", dir+":"+os.Getenv("PATH"))
		defer os.RemoveAll(dir)
	}
	m.Run()
}

func put(t *testing.T, dir string, files map[string]string) {
	t.Helper()
	for name, s := range files {
		p := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(s), 0o755); err != nil {
			t.Fatal(err)
		}
	}
}

// pc makes up a PC: a home folder with Claude, skills, plugins and
// settings that hold secrets, and one project.
func pc(t *testing.T) *Boxes {
	t.Helper()
	if os.Getenv("ABGEN_PODMAN") != "" && !strings.HasPrefix(t.Name(), "TestPodman") {
		t.Skip("could reach the owner's containers: run it without ABGEN_PODMAN")
	}
	dir := t.TempDir()
	home := filepath.Join(dir, "home")
	plugin := func(name string) string { return filepath.Join(home, ".claude/plugins/cache/m", name, "1.0") }
	installed, _ := json.Marshal(map[string]any{"plugins": map[string]any{
		"good@m": []any{map[string]string{"installPath": plugin("good")}},
		"off@m":  []any{map[string]string{"installPath": plugin("off")}},
		"mcp@m":  []any{map[string]string{"installPath": plugin("mcp")}},
		"bare@m": []any{map[string]string{"installPath": plugin("bare")}},
		"own@m":  []any{map[string]string{"installPath": plugin("own")}},
		"up@m":   []any{map[string]string{"installPath": "/etc"}},
	}})
	put(t, home, map[string]string{
		"versions/2.0/claude":                                         "the claude program",
		".local/bin/other":                                            "another program",
		".claude/skills/poems/SKILL.md":                               "how to write poems",
		".claude/skills/poems/more/a.md":                              "more",
		".claude/skills/hindsight-x/SKILL.md":                         "no",
		".claude/skills/synced/x/SKILL.md":                            "no",
		".claude/plugins/installed_plugins.json":                      string(installed),
		".claude/plugins/cache/m/good/1.0/.claude-plugin/plugin.json": `{"name":"good"}`,
		".claude/plugins/cache/m/good/1.0/skills/a/SKILL.md":          "a",
		".claude/plugins/cache/m/off/1.0/.claude-plugin/plugin.json":  `{"name":"off"}`,
		".claude/plugins/cache/m/mcp/1.0/.claude-plugin/plugin.json":  `{"name":"mcp"}`,
		".claude/plugins/cache/m/mcp/1.0/.mcp.json":                   `{}`,
		".claude/plugins/cache/m/own/1.0/.claude-plugin/plugin.json":  `{"name":"own","mcpServers":{"x":{}}}`,
		".claude/plugins/cache/m/bare/1.0/README.md":                  "bare",
		".gitconfig": "[user]\n\tname = Ann\n\temail = ann@example.com\n[credential]\n\thelper = SECRET\n",
		".claude/settings.json": `{"theme":"dark-daltonized","model":"opus","effortLevel":"xhigh","tui":"fullscreen",
			"env":{"GITHUB_TOKEN":"SECRET"},"hooks":{"Stop":[{"hooks":[{"type":"command","command":"SECRET"}]}]},"permissions":{"deny":["SECRET"]},
			"enabledPlugins":{"good@m":true,"off@m":false,"mcp@m":true,"bare@m":true,"own@m":true,"up@m":true,"gone@m":true}}`,
	})
	link(t, filepath.Join(home, "versions/2.0/claude"), filepath.Join(home, ".local/bin/claude"))
	link(t, "/etc/hostname", filepath.Join(home, ".claude/skills/poems/link"))
	put(t, dir, map[string]string{"root/zeta/index.html": "hello", "root/other/a": "other"})
	return &Boxes{Root: filepath.Join(dir, "root"), Data: filepath.Join(dir, "data"), Keys: filepath.Join(dir, "keys"), Home: home}
}

func link(t *testing.T, to, at string) {
	t.Helper()
	if err := os.Symlink(to, at); err != nil {
		t.Fatal(err)
	}
}

// tree lists the files below dir.
func tree(t *testing.T, dir string) []string {
	t.Helper()
	out := []string{}
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			rel, _ := filepath.Rel(dir, p)
			out = append(out, rel)
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func read(t *testing.T, elem ...string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(elem...))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// The owner may tell git their name after the first project was opened, and in a
// file that the usual one includes.
func TestIdentity(t *testing.T) {
	t.Parallel()
	b := pc(t)
	dir := filepath.Join(b.Data, "homes/zeta")
	is := func(what, want string) {
		t.Helper()
		if err := b.prepareHome("zeta"); err != nil {
			t.Fatal(err)
		}
		if s := read(t, dir, ".gitconfig"); s != want {
			t.Errorf("%s: %q", what, s)
		}
	}
	const main = "[init]\n\tdefaultBranch = main\n"
	put(t, b.Home, map[string]string{".gitconfig": "[core]\n\tpager = less\n"})
	is("nobody", main)
	put(t, dir, map[string]string{".gitconfig": "[user]\n\tname = \"\"\n\temail = \"\"\n" + main}) // by an earlier version
	put(t, b.Home, map[string]string{".gitconfig": "[include]\n\tpath = ~/me\n", "me": "[user]\n\tname = Ann Łu\n\temail = ann@example.com\n"})
	ann := "[user]\n\tname = \"Ann Łu\"\n\temail = \"ann@example.com\"\n" + main
	is("Ann", ann)
	put(t, dir, map[string]string{".gitconfig": main})
	is("Ann, later", ann)
	put(t, dir, map[string]string{".gitconfig": main + "[pull]\n\trebase = true\n"})
	is("changed inside", main+"[pull]\n\trebase = true\n")
}

func TestTools(t *testing.T) {
	t.Parallel()
	b := pc(t)
	dir := filepath.Join(b.Data, "tools")
	put(t, dir, map[string]string{"omp": "from before", "omp.ts": "from before"})
	if err := b.syncTools(); err != nil {
		t.Fatal(err)
	}
	want := []string{"claude", "claude.json", "plugins/good/.claude-plugin/plugin.json", "plugins/good/skills/a/SKILL.md", "skills/poems/SKILL.md", "skills/poems/more/a.md"}
	if got := tree(t, dir); !slices.Equal(got, want) {
		t.Fatalf("got  %q\nwant %q", got, want)
	}
	if read(t, dir, "claude") != "the claude program" || read(t, dir, "skills/poems/SKILL.md") != "how to write poems" {
		t.Error("the content differs")
	}
	inode := func() uint64 {
		fi, err := os.Stat(filepath.Join(dir, "claude"))
		if err != nil || fi.Mode().Perm()&0o111 == 0 {
			t.Fatal("claude can't be started:", err)
		}
		return fi.Sys().(*syscall.Stat_t).Ino
	}
	before := inode()
	if err := os.RemoveAll(filepath.Join(b.Home, ".claude/skills/poems/more")); err != nil {
		t.Fatal(err)
	}
	if err := b.syncTools(); err != nil {
		t.Fatal(err)
	}
	if inode() != before {
		t.Error("copied again without a change")
	}
	if slices.Contains(tree(t, dir), "skills/poems/more/a.md") {
		t.Error("a file that is gone on the PC is still there")
	}
	os.RemoveAll(filepath.Join(b.Home, ".claude/skills/poems")) // a file turns into a folder, and a folder into a file
	os.Remove(filepath.Join(b.Home, ".claude/plugins/cache/m/good/1.0/skills/a/SKILL.md"))
	put(t, b.Home, map[string]string{".claude/skills/poems/SKILL.md/x": "x", ".claude/plugins/cache/m/good/1.0/skills/a/SKILL.md/x": "x"})
	if err := b.syncTools(); err != nil || read(t, dir, "skills/poems/SKILL.md/x") != "x" {
		t.Error("a file that became a folder:", err)
	}
	os.RemoveAll(filepath.Join(b.Home, ".claude/skills/poems/SKILL.md"))
	put(t, b.Home, map[string]string{".claude/skills/poems/SKILL.md": "back"})
	if err := b.syncTools(); err != nil || read(t, dir, "skills/poems/SKILL.md") != "back" {
		t.Error("a folder that became a file:", err)
	}
	put(t, b.Home, map[string]string{"versions/2.1/claude": "a newer program"})
	os.Remove(filepath.Join(b.Home, ".local/bin/claude"))
	link(t, filepath.Join(b.Home, "versions/2.1/claude"), filepath.Join(b.Home, ".local/bin/claude"))
	if err := b.syncTools(); err != nil || read(t, dir, "claude") != "a newer program" || inode() == before {
		t.Error("the newer version isn't there, or was written over the running one:", err)
	}
}

// With Hindsight on the PC, its plugin comes along, and each project gets its own
// memory.
func TestMemory(t *testing.T) {
	t.Parallel()
	b := pc(t)
	if port, mind := b.lead("zeta"); port == 0 || mind {
		t.Errorf("there is no Hindsight, but a relay: %d %v", port, mind)
	}
	put(t, b.Home, map[string]string{
		".hindsight/coding-agents/dist/mcp-server.js":    "x",
		".hindsight/coding-agents/package.json":          `{"type":"module"}`,
		".hindsight/coding-agent.json":                   `{"serverMode":"self-hosted","apiUrl":"http://127.0.0.1:9","apiToken":"SECRET"}`,
		".claude/skills/hindsight-coding-agent/SKILL.md": "how to remember",
		".claude/settings.json":                          `{"hooks":{"SessionStart":[{"hooks":[{"command":"node x/claude-sessionstart-hook.js"}]}]}}`,
	})
	if err := errors.Join(b.syncTools(), b.prepareHome("zeta")); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(b.Data, "tools")
	if got := tree(t, dir); !slices.Contains(got, "hindsight/plugin/package.json") || !slices.Contains(got, "mind.json") || !slices.Contains(got, "skills/hindsight-coding-agent/SKILL.md") || slices.Contains(got, "skills/hindsight-x/SKILL.md") {
		t.Errorf("%q", got)
	}
	var set struct {
		Hooks map[string][]struct{ Hooks []struct{ Command string } }
	}
	if err := json.Unmarshal([]byte(read(t, dir, "claude.json")), &set); err != nil {
		t.Fatal(err)
	}
	for event, file := range map[string]string{"SessionStart": "claude-sessionstart-hook.js", "UserPromptSubmit": "claude-hook.js", "Stop": "claude-stop-hook.js"} {
		if all := set.Hooks[event]; len(all) != 2 || strings.Contains(all[0].Hooks[0].Command, "hindsight") || !strings.HasSuffix(all[1].Hooks[0].Command, plugin+"/dist/"+file) {
			t.Errorf("%s: %+v", event, all)
		}
	}
	port, mind := b.lead("zeta")
	if s := read(t, b.Data, "homes/zeta", mindFile); port == 0 || !mind || !strings.Contains(s, fmt.Sprintf(`"http://127.0.0.1:%d"`, port)) || strings.Contains(s, "SECRET") {
		t.Errorf("%d: %s", port, s)
	}
	if again, _ := b.lead("zeta"); again != port {
		t.Errorf("another port: %d", again)
	}
	if other, _ := b.lead("other"); other == port {
		t.Error("two projects share a port")
	}
	outside := t.TempDir()
	os.RemoveAll(filepath.Join(b.Data, "homes/zeta/.hindsight"))
	link(t, outside, filepath.Join(b.Data, "homes/zeta/.hindsight"))
	if _, mind := b.lead("zeta"); mind || len(tree(t, outside)) != 0 {
		t.Error("followed a link that an agent made")
	}
	os.RemoveAll(filepath.Join(b.Home, ".hindsight"))
	if err := b.syncTools(); err != nil || slices.ContainsFunc(tree(t, dir), func(f string) bool { return strings.HasPrefix(f, "hindsight/") }) {
		t.Errorf("it is still there, but not on the PC: %v", err)
	}
}

func TestToolsOfLittle(t *testing.T) {
	t.Parallel()
	b := pc(t)
	os.RemoveAll(filepath.Join(b.Home, ".claude/plugins"))
	os.RemoveAll(filepath.Join(b.Home, ".claude/skills"))
	if err := b.syncTools(); err != nil {
		t.Fatal(err)
	}
	os.Remove(filepath.Join(b.Home, ".local/bin/claude"))
	if err := b.syncTools(); err == nil {
		t.Error("no Claude on the PC, and no word about it")
	}
}

func TestHome(t *testing.T) {
	t.Parallel()
	b := pc(t)
	if err := b.prepareHome("zeta"); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(b.Data, "homes/zeta")
	var got map[string]any
	if err := json.Unmarshal([]byte(read(t, dir, ".claude/settings.json")), &got); err != nil {
		t.Fatal(err)
	}
	if len(got) != 4 || got["theme"] != "dark-daltonized" || got["model"] != "opus" || got["effortLevel"] != "xhigh" || got["tui"] != "fullscreen" {
		t.Errorf("settings: %v", got)
	}
	// The model and the effort are for the subscription. DeepSeek has its own.
	if s := read(t, dir, ".claude-deepseek/settings.json"); !strings.Contains(s, "dark-daltonized") || strings.Contains(s, "opus") || strings.Contains(s, "xhigh") || !strings.Contains(s, `"disableAutoMode": "disable"`) || strings.Contains(read(t, dir, ".claude/settings.json"), "disableAutoMode") {
		t.Errorf("settings for DeepSeek: %s", s)
	}
	for _, at := range []string{".claude", ".claude-deepseek"} {
		if to, _ := os.Readlink(filepath.Join(dir, at, "skills")); to != "/opt/abgen/skills" {
			t.Errorf("%s has no skills: %q", at, to)
		}
	}
	for _, f := range tree(t, dir) {
		if fi, _ := os.Lstat(filepath.Join(dir, f)); fi.Mode().IsRegular() && strings.Contains(read(t, dir, f), "SECRET") {
			t.Errorf("%s holds a secret of the PC", f)
		}
	}
	for _, f := range []string{".claude.json", ".claude-deepseek/.claude.json"} {
		if !strings.Contains(read(t, dir, f), `"hasCompletedOnboarding":true`) {
			t.Errorf("Claude will ask for its first settings, without them in %s", f)
		}
	}
	if s := read(t, dir, ".gitconfig"); !strings.Contains(s, "Ann") || !strings.Contains(s, "ann@example.com") {
		t.Errorf("git: %s", s)
	}

	put(t, dir, map[string]string{".claude/settings.json": `{"theme":"light"}`})
	if err := b.prepareHome("zeta"); err != nil || read(t, dir, ".claude/settings.json") != `{"theme":"light"}` {
		t.Error("a choice made inside was overwritten:", err)
	}
}

// An agent can put links into its own home folder.
func TestHomeDoesNotFollowLinks(t *testing.T) {
	t.Parallel()
	b := pc(t)
	outside := t.TempDir()
	dir := filepath.Join(b.Data, "homes/zeta")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	link(t, outside, filepath.Join(dir, ".claude"))
	link(t, filepath.Join(outside, "new"), filepath.Join(dir, ".gitconfig"))
	if err := b.prepareHome("zeta"); err == nil {
		t.Error("no error")
	}
	if got := tree(t, outside); len(got) != 0 {
		t.Errorf("written outside: %q", got)
	}
}

func TestBegin(t *testing.T) {
	t.Parallel()
	b := pc(t)
	put(t, filepath.Join(b.Data, "homes/zeta"), map[string]string{".claude/projects/x/1.jsonl": "old talk", ".claude/.credentials.json": "a login"})
	put(t, b.Root, map[string]string{"zeta/package.json": "{}"})
	if err := b.Begin("zeta", "Build it\n\"now\""); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(b.Data, "homes/zeta")
	if s := read(t, dir, ".abgen/first"); s != "Build it\n\"now\"" {
		t.Errorf("first: %q", s)
	}
	read(t, dir, ".abgen/install")
	for _, f := range []string{".claude.json", ".claude-deepseek/.claude.json"} {
		var got struct {
			HasCompletedOnboarding bool
			Projects               map[string]map[string]bool
		}
		if err := json.Unmarshal([]byte(read(t, dir, f)), &got); err != nil {
			t.Fatal(err)
		}
		if !got.HasCompletedOnboarding || len(got.Projects) != 1 || !got.Projects[filepath.Join(b.Root, "zeta")]["hasTrustDialogAccepted"] {
			t.Errorf("%s: %+v", f, got)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, ".claude/projects")); err == nil {
		t.Error("the conversation of an older project goes on in this one")
	}
	old, _ := filepath.Glob(filepath.Join(b.Data, "homes/.zeta-*"))
	if len(old) != 1 || read(t, old[0], ".claude/projects/x/1.jsonl") != "old talk" {
		t.Errorf("the old home: %q", old)
	} else if _, err := os.Stat(filepath.Join(old[0], ".claude/.credentials.json")); err == nil {
		t.Error("the old home still has a login")
	}
	if err := b.Begin("new", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(b.Data, "homes/new/.abgen/first")); err == nil {
		t.Error("Claude gets a first message, but there is none")
	}
	if _, err := os.Stat(filepath.Join(b.Data, "homes/new/.abgen/install")); err == nil {
		t.Error("nothing is there to install, but Claude is told to wait for it")
	}
	if _, err := os.Stat(filepath.Join(b.Data, "homes/new/.abgen/watch")); err == nil {
		t.Error("nothing is there to test")
	}
	put(t, b.Root, map[string]string{"gopher/go.mod": "module x\n"})
	if err := b.Begin("gopher", ""); err != nil {
		t.Fatal(err)
	}
	read(t, filepath.Join(b.Data, "homes/gopher"), ".abgen/watch")
	if b.Begin("../x", "") == nil {
		t.Error("began outside")
	}
}

// What the owner allows gets to the project's git at once, and the relay asks the
// owner's list for each request.
func TestRepos(t *testing.T) {
	t.Parallel()
	b, may := pc(t), ""
	if err := b.prepareHome("zeta"); err != nil {
		t.Fatal(err)
	}
	if err := b.Repos("zeta"); err != nil {
		t.Errorf("it isn't open: %v", err)
	}
	port, _ := b.lead("zeta")
	if got := read(t, b.Data, "homes/zeta", github.File); port == 0 || got != "" {
		t.Errorf("nothing is allowed: %q", got)
	}
	b.GitHub = func(project string) string { return map[string]string{"zeta": may}[project] }
	hub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, pass, _ := r.BasicAuth(); pass != "the-login" {
			w.WriteHeader(401)
		}
		fmt.Fprint(w, r.URL.Path)
	}))
	t.Cleanup(hub.Close)
	b.hub.At, b.hub.Token = hub.URL, func(context.Context) (string, error) { return "the-login", nil }
	ask := func(path string) string {
		res, err := http.Get(fmt.Sprintf("http://127.0.0.1:%d%s", port, path))
		if err != nil {
			return err.Error()
		}
		defer res.Body.Close()
		s, _ := io.ReadAll(res.Body)
		return fmt.Sprint(res.StatusCode, " ", string(s))
	}
	const read1 = "/github/ann/zeta/info/refs?service=git-upload-pack"
	if got := ask(read1); !strings.HasPrefix(got, "403 abgen: ann/zeta is private") {
		t.Error(got)
	}
	may = "ann/zeta"
	if err := b.Repos("zeta"); err != nil {
		t.Fatal(err)
	}
	if got, want := read(t, b.Data, "homes/zeta", github.File), fmt.Sprintf("# ann/zeta\n[url \"http://127.0.0.1:%d/github/ann/zeta\"]\n", port); !strings.HasPrefix(got, want) {
		t.Errorf("%q", got)
	}
	if got := ask(read1); got != "200 /ann/zeta.git/info/refs" {
		t.Error(got)
	}
	if got := ask("/v1/default/banks"); !strings.HasPrefix(got, "403 ") || strings.Contains(got, "abgen: ") {
		t.Errorf("that is for the memory: %s", got)
	}
	outside := t.TempDir()
	os.RemoveAll(filepath.Join(b.Data, "homes/zeta/.abgen"))
	link(t, outside, filepath.Join(b.Data, "homes/zeta/.abgen"))
	if err := b.Repos("zeta"); err == nil || len(tree(t, outside)) != 0 {
		t.Error("followed a link that an agent made")
	}
	b.ways.Close("zeta")
	if got := ask(read1); strings.HasPrefix(got, "2") {
		t.Error("it is closed")
	}
}
