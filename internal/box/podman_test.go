package box

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestPodman runs a real container, with a program that only looks like Claude.
// Run it outside any sandbox: ABGEN_PODMAN=1 go test -run Podman ./internal/box
func TestPodman(t *testing.T) {
	if os.Getenv("ABGEN_PODMAN") == "" {
		t.Skip("needs podman: set ABGEN_PODMAN=1")
	}
	ctx := context.Background()
	b := pc(t)
	const name, key = "zz +test", "key-that-must-not-show"
	put(t, b.Home, map[string]string{
		"versions/2.0/claude":  "#!/bin/sh\nenv >~/env; echo \"$*\" >~/args; echo waiting >$ABGEN_TAB/state; echo I AM CLAUDE; sleep 600\n",
		".ssh/id":              "SECRET",
		".config/abgen/secret": "SECRET",
	})
	put(t, b.Keys, map[string]string{"claude-token": key + "\n"})
	put(t, b.Root, map[string]string{name + "/index.html": "the page"})
	free, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := free.Addr().(*net.TCPAddr).Port
	free.Close()
	t.Cleanup(func() { b.Stop(ctx, name) })
	if err := b.Open(ctx, name, port); err != nil {
		t.Fatal(err)
	}
	if err := b.Open(ctx, name, port); err != nil {
		t.Fatal("open already:", err)
	}
	in := func(script string) string {
		out, err := exec.Command("podman", "exec", container(name), "bash", "-c", script).CombinedOutput()
		if err != nil {
			return "failed: " + string(out)
		}
		return string(out)
	}

	// What it sees of the PC.
	if got := in("ls " + b.Root); got != name+"\n" {
		t.Errorf("projects: %q", got)
	}
	if got := in("ls -A ~/.ssh ~/.config 2>/dev/null; id -u; cat /etc/hosts"); got != fmt.Sprintf("%d\n127.0.0.1 localhost\n", os.Getuid()) {
		t.Errorf("home: %q", got)
	}
	if got := in("touch /opt/abgen/x"); !strings.Contains(got, "Read-only") {
		t.Errorf("tools: %q", got)
	}
	everywhere, err := net.Listen("tcp", ":0") // like a service that listens on all addresses
	if err != nil {
		t.Fatal(err)
	}
	defer everywhere.Close()
	go http.Serve(everywhere, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { fmt.Fprint(w, "SECRET") }))
	tries := []string{"169.254.1.1", "169.254.1.2", "host.containers.internal", "10.0.2.2"}
	own, _ := net.InterfaceAddrs()
	for _, a := range own {
		ip := a.(*net.IPNet).IP
		if ip.To4() == nil {
			tries = append(tries, "["+ip.String()+"]")
		} else {
			tries = append(tries, ip.String())
		}
	}
	try := fmt.Sprintf("for h in %s; do curl -sg -m 3 http://$h:%d/ && echo \" from $h\" & done; wait", strings.Join(tries, " "), everywhere.Addr().(*net.TCPAddr).Port)
	if got := in(try); got != "" {
		t.Errorf("reaches the PC: %s", got)
	}
	if got := in("curl -s -m 9 -o /dev/null -w %{http_code} https://registry.npmjs.org/"); got != "200" {
		t.Errorf("the internet: %q", got)
	}

	// The tabs, and where the key goes: only to the PC's own Claude, even if the
	// project installed another one.
	in("mkdir -p ~/.local/bin; printf '#!/bin/sh\\ntouch ~/wrong\\n' >~/.local/bin/claude; chmod +x ~/.local/bin/claude")
	for _, tab := range []string{"claude", "shell", "preview"} {
		if _, err := b.Attach(ctx, name, tab); err != nil {
			t.Fatal(tab, err)
		}
	}
	var s State
	for range 50 {
		all, err := b.List(ctx)
		if err != nil {
			t.Fatal(err)
		}
		s = State{}
		for _, x := range all {
			if x.Name == name {
				s = x
			}
		}
		if s.Up && s.Agent != "" {
			break
		}
		time.Sleep(200 * time.Millisecond)
	}
	if s.Port != port || s.Agent != "waiting" || !s.Up || ids(s.Tabs) != "claude:waiting deepseek shell" {
		t.Errorf("state: %+v", s)
	}
	home := filepath.Join(b.Data, "homes", name)
	if env := read(t, home, "env"); !strings.Contains(env, "CLAUDE_CODE_OAUTH_TOKEN="+key+"\n") || strings.Contains(env, "ANTHROPIC") {
		t.Error("Claude's surroundings are wrong")
	}
	if args := read(t, home, "args"); !strings.Contains(args, "--plugin-dir /opt/abgen/plugins/good/") || strings.Contains(args, "--continue") {
		t.Errorf("Claude's arguments: %s", args)
	}
	if _, err := os.Stat(filepath.Join(home, "wrong")); err == nil || !strings.Contains(in("ls ~/.local/bin"), "claude") {
		t.Error("the key went to another program called claude")
	}
	inspect, _ := exec.Command("podman", "inspect", container(name)).Output()
	for what, s := range map[string]string{
		"podman inspect": string(inspect), "the arguments": in("cat /proc/[0-9]*/cmdline"),
		"the other tabs": in(`for t in shell preview; do cat /proc/$(tmux -L $t display -p '#{pid}')/environ; done`),
	} {
		if strings.Contains(s, key) || s == "" || strings.HasPrefix(s, "failed") {
			t.Errorf("the key shows in %s, or nothing was seen (%d bytes)", what, len(s))
		}
	}
	if got := in("tmux -L claude capture-pane -p -t x"); !strings.Contains(got, "I AM CLAUDE") {
		t.Errorf("the tab: %q", got)
	}

	if err := b.Stop(ctx, name); err != nil {
		t.Fatal(err)
	}
	if err := b.Stop(ctx, name); err != nil {
		t.Error("stopped already:", err)
	}
	if _, err := b.Attach(ctx, name, "shell"); err == nil || !strings.Contains(err.Error(), "isn't open") {
		t.Errorf("a tab of a closed project: %v", err)
	}
	if err := b.Open(ctx, name, port); err != nil {
		t.Error("open again:", err)
	}
	if s := ids(b.tabs(name)); s != "claude deepseek shell" {
		t.Errorf("still from before: %s", s)
	}
}

// TestPodmanBegin: a new project's Claude gets the idea, and its preview comes
// up without a question.
func TestPodmanBegin(t *testing.T) {
	if os.Getenv("ABGEN_PODMAN") == "" {
		t.Skip("needs podman: set ABGEN_PODMAN=1")
	}
	ctx := context.Background()
	b := pc(t)
	const name, first = "zz-begin", "Make $(touch ~/ran) `it`\n\n\"nice\" żółw"
	put(t, b.Home, map[string]string{"versions/2.0/claude": `#!/bin/bash
printf %s "${@: -1}" >~/last; echo "$*" >>~/args
mkdir -p ~/.claude/projects/x; touch ~/.claude/projects/x/1.jsonl
`})
	put(t, b.Keys, map[string]string{"claude-token": "key\n"})
	put(t, b.Root, map[string]string{
		name + "/package.json":     `{"scripts":{"dev":"node dev.js"},"dependencies":{"dep":"file:./dep"}}`,
		name + "/dep/package.json": `{"name":"dep","version":"1.0.0"}`,
		name + "/dep/index.js":     "module.exports = 'works'",
		name + "/dev.js":           "require('http').createServer((q, r) => r.end(require('dep'))).listen(process.env.PORT, '127.0.0.1')",
	})
	free, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := free.Addr().(*net.TCPAddr).Port
	free.Close()
	t.Cleanup(func() { b.Stop(ctx, name) })
	if err := errors.Join(b.Begin(name, first), b.Open(ctx, name, port)); err != nil {
		t.Fatal(err)
	}
	for _, tab := range []string{"claude", "preview"} {
		if _, err := b.Attach(ctx, name, tab); err != nil {
			t.Fatal(tab, err)
		}
	}
	home := filepath.Join(b.Data, "homes", name)
	wait := func(what string, ok func() bool) {
		t.Helper()
		for range 75 {
			if ok() {
				return
			}
			time.Sleep(200 * time.Millisecond)
		}
		out, _ := exec.Command("podman", "exec", container(name), "sh", "-c", "for t in claude preview; do tmux -L $t capture-pane -p -t x; done").Output()
		t.Fatalf("%s: no\n%s", what, out)
	}
	has := func(file, s string) func() bool {
		return func() bool { b, _ := os.ReadFile(filepath.Join(home, file)); return strings.Contains(string(b), s) }
	}
	wait("Claude gets the idea", has("last", first))
	if _, err := os.Stat(filepath.Join(home, "ran")); err == nil {
		t.Error("something in the idea was run")
	}
	if has("args", "--continue")() {
		t.Error("a new project continues a conversation")
	}
	wait("the preview installs and starts", func() bool {
		res, err := http.Get(fmt.Sprintf("http://127.0.0.1:%d/", port))
		if err != nil {
			return false
		}
		defer res.Body.Close()
		s, _ := io.ReadAll(res.Body)
		return string(s) == "works"
	})
	if _, err := os.Stat(filepath.Join(home, ".abgen/install")); err == nil {
		t.Error("it would install without asking again")
	}
	exec.Command("podman", "exec", container(name), "tmux", "-L", "claude", "send-keys", "-t", "x", "Enter").Run()
	wait("the second time it continues", has("args", "--continue"))
}

// TestPodmanTabs: more tabs of one kind, each with a conversation of its own.
func TestPodmanTabs(t *testing.T) {
	if os.Getenv("ABGEN_PODMAN") == "" {
		t.Skip("needs podman: set ABGEN_PODMAN=1")
	}
	ctx := context.Background()
	b := pc(t)
	const name = "zz-tabs"
	put(t, b.Home, map[string]string{"versions/2.0/claude": `#!/bin/bash
me=talk-$(basename "$ABGEN_TAB"); echo "$*" >>"$ABGEN_TAB/args"; echo "$me" >"$ABGEN_TAB/talk"
d=${CLAUDE_CONFIG_DIR:-~/.claude}/projects/x; mkdir -p $d; touch $d/$me.jsonl; echo "${#CLAUDE_CODE_OAUTH_TOKEN}" >"$ABGEN_TAB/key"; env >"$ABGEN_TAB/env"; sleep 0.2
`})
	put(t, b.Keys, map[string]string{"claude-token": "12345\n", "deepseek-key": "sk-6\n"})
	put(t, b.Root, map[string]string{name + "/a": ""})
	t.Cleanup(func() { b.Stop(ctx, name) })
	if err := errors.Join(b.Begin(name, "THE IDEA"), b.Open(ctx, name, 7998)); err != nil {
		t.Fatal(err)
	}
	in := func(script string) string {
		out, err := exec.Command("podman", "exec", container(name), "bash", "-c", script).CombinedOutput()
		return strings.TrimSpace(fmt.Sprint(string(out), err))
	}
	home := filepath.Join(b.Data, "homes", name, ".abgen/tabs")
	wait := func(what string, ok func() bool) {
		t.Helper()
		for range 75 {
			if ok() {
				return
			}
			time.Sleep(100 * time.Millisecond)
		}
		t.Fatalf("%s: no\n%s", what, in("head -99 ~/.abgen/tabs/*/*; tmux -L claude-2 capture-pane -p -t x"))
	}
	has := func(file, s string) func() bool {
		return func() bool { b, _ := os.ReadFile(filepath.Join(home, file)); return strings.Contains(string(b), s) }
	}
	for _, kind := range []string{"claude", "shell"} {
		if id, err := b.New(ctx, name, kind); id != kind+"-2" || err != nil {
			t.Fatal(id, err)
		}
	}
	for _, tab := range []string{"claude", "claude-2", "deepseek", "shell", "shell-2"} {
		if _, err := b.Attach(ctx, name, tab); err != nil {
			t.Fatal(tab, err)
		}
	}
	wait("both start", func() bool { return has("claude/key", "5")() && has("claude-2/key", "5")() })
	if !has("claude/args", "THE IDEA")() || has("claude-2/args", "THE IDEA")() || has("claude-2/args", "--continue")() {
		t.Errorf("the idea is for the first one: %s", in("head -99 ~/.abgen/tabs/*/args"))
	}
	// The one that works with DeepSeek has its key and nothing of the
	// subscription, and the others have nothing of DeepSeek.
	wait("DeepSeek starts", has("deepseek/env", "ABGEN_TAB"))
	for _, want := range []string{"ANTHROPIC_BASE_URL=https://api.deepseek.com/anthropic\n", "ANTHROPIC_AUTH_TOKEN=sk-6\n", "ANTHROPIC_MODEL=deepseek-flash[1m]\n", "CLAUDE_CONFIG_DIR=" + b.Home + "/.claude-deepseek\n"} {
		if !has("deepseek/env", want)() {
			t.Errorf("DeepSeek starts without %s", want)
		}
	}
	if has("deepseek/env", "OAUTH")() || has("claude/env", "ANTHROPIC")() || has("claude/env", "CLAUDE_CONFIG_DIR")() || has("deepseek/args", "THE IDEA")() {
		t.Errorf("the two are mixed up: %s", in("head -99 ~/.abgen/tabs/*/env ~/.abgen/tabs/deepseek/args"))
	}
	for _, tab := range []string{"claude", "claude-2", "deepseek"} {
		wait(tab+" ends", func() bool { return strings.Contains(in("tmux -L "+tab+" capture-pane -p -t x"), "Press Enter") })
		in("tmux -L " + tab + " send-keys -t x Enter")
		wait(tab+" goes on with its own conversation", has(tab+"/args", "--resume talk-"+tab+"\n"))
	}
	if got := in(`ABGEN_TAB=$HOME/.abgen/tabs/claude; export ABGEN_TAB; echo '{"session_id":"abc-1"}' | sh -c "$(jq -r '.hooks.SessionStart[0].hooks[0].command' /opt/abgen/claude.json)"; sh -c "$(jq -r '.hooks.Stop[0].hooks[0].command' /opt/abgen/claude.json)"`); got != "<nil>" || !has("claude/talk", "abc-1\n")() || !has("claude/state", "waiting\n")() {
		t.Errorf("Claude's hooks: %s", got)
	}

	if err := b.Close(ctx, name, "claude-2"); err != nil {
		t.Error(err)
	}
	if got := in("tmux -L claude-2 has-session -t =x; ls ~/.claude/projects/x"); !strings.Contains(got, "talk-claude-2.jsonl") || !strings.Contains(got, "no server") && !strings.Contains(got, "error connecting") {
		t.Errorf("after closing: %s", got)
	}
	in("tmux -L shell-2 send-keys -t x exit Enter; tmux -L shell send-keys -t x exit Enter")
	wait("an added shell that ends closes its tab", func() bool { return ids(b.tabs(name)) == "claude:waiting deepseek shell" })
	if _, err := b.Attach(ctx, name, "shell"); err != nil {
		t.Error("the first shell starts again:", err)
	}
}

// TestPodmanAccess: what goes wrong inside counts as wrong, and taking a key back
// ends the connections that are open with it.
func TestPodmanAccess(t *testing.T) {
	if os.Getenv("ABGEN_PODMAN") == "" {
		t.Skip("needs podman: set ABGEN_PODMAN=1")
	}
	ctx := context.Background()
	b := pc(t)
	const name = "zz-access"
	put(t, b.Home, map[string]string{"versions/2.0/claude": "#!/bin/sh\n"})
	put(t, b.Root, map[string]string{name + "/a": ""})
	t.Cleanup(func() { b.Stop(ctx, name) })
	if err := b.Open(ctx, name, 7997); err != nil {
		t.Fatal(err)
	}
	in := func(script string) string {
		out, err := exec.Command("podman", "exec", container(name), "bash", "-c", script).CombinedOutput()
		return strings.TrimSpace(fmt.Sprint(string(out), err))
	}
	if err := b.Give(name, "ann@workbox:2222", Key{Alias: "workbox", Host: "127.0.0.1", User: "ann", Port: "9", Private: "x"}); err != nil {
		t.Fatal(err)
	}
	if got := in("ssh -G workbox | grep -E '^(user|port|hostname|identityfile|stricthostkeychecking) ' | sort | tr '\\n' ' '"); !strings.Contains(got, "hostname 127.0.0.1 identityfile ~/.ssh/abgen/ann@workbox:2222.key port 9 stricthostkeychecking accept-new user ann") {
		t.Errorf("ssh inside sees %s", got)
	}
	if err := b.Try(ctx, name, "workbox"); err == nil || !strings.Contains(err.Error(), "refused") {
		t.Errorf("nobody is there, but: %v", err)
	}
	exec.Command("podman", "exec", "--detach", container(name), "bash", "-c", "cp /bin/sleep /tmp/ssh; exec /tmp/ssh 600").Run()
	for i := 0; in("pgrep -x ssh >/dev/null; echo $?") != "0\n<nil>"; i++ {
		if time.Sleep(50 * time.Millisecond); i > 60 {
			t.Fatal("no connection to end")
		}
	}
	if err := b.Take(ctx, name, "ann@workbox:2222"); err != nil {
		t.Fatal(err)
	}
	time.Sleep(200 * time.Millisecond)
	if got := in("pgrep -x ssh; ls ~/.ssh/abgen"); got != "<nil>" {
		t.Errorf("left: %s", got)
	}
	in("rm -r ~/.ssh/abgen; echo x >~/.ssh/abgen")
	if err := b.Take(ctx, name, "ann@workbox:2222"); err != nil {
		t.Error(err)
	}
}

// TestPodmanLogin: without a token, Claude Code asks for its login itself, once.
func TestPodmanLogin(t *testing.T) {
	if os.Getenv("ABGEN_PODMAN") == "" {
		t.Skip("needs podman: set ABGEN_PODMAN=1")
	}
	ctx := context.Background()
	b := pc(t)
	const name = "zz-login"
	put(t, b.Home, map[string]string{"versions/2.0/claude": `#!/bin/bash
echo "$* ${CLAUDE_CODE_OAUTH_TOKEN-none}" >>~/log
case "$1 $2" in
  "auth status") [ -e ~/.claude/.credentials.json ] ;;
  "auth login") read -rp "code? " x; [ "$x" = good ] && echo in >~/.claude/.credentials.json ;;
  *) echo I AM CLAUDE ;;
esac
`})
	put(t, b.Root, map[string]string{name + "/x": ""})
	free, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := free.Addr().(*net.TCPAddr).Port
	free.Close()
	t.Cleanup(func() { b.Stop(ctx, name) })
	if err := b.Open(ctx, name, port); err != nil {
		t.Fatal(err)
	}
	if _, err := b.Attach(ctx, name, "claude"); err != nil {
		t.Fatal(err)
	}
	tmux := func(args ...string) string {
		out, _ := exec.Command("podman", append([]string{"exec", container(name), "tmux", "-L", "claude"}, args...)...).Output()
		return string(out)
	}
	see := func(words string) {
		t.Helper()
		for range 75 {
			if strings.Contains(tmux("capture-pane", "-p", "-t", "x"), words) {
				return
			}
			time.Sleep(100 * time.Millisecond)
		}
		t.Fatalf("no %q in\n%s", words, tmux("capture-pane", "-p", "-t", "x"))
	}
	see("code?")
	see("needs your login")
	tmux("send-keys", "-t", "x", "wrong", "Enter")
	see("the login again")
	tmux("send-keys", "-t", "x", "Enter")
	see("code?")
	tmux("send-keys", "-t", "x", "good", "Enter")
	see("I AM CLAUDE")
	see("Claude has ended.")
	tmux("send-keys", "-t", "x", "Enter")
	home := filepath.Join(b.Data, "homes", name)
	for range 75 {
		if s, _ := os.ReadFile(filepath.Join(home, "log")); strings.Count(string(s), "--settings") == 2 {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if s := read(t, home, "log"); strings.Count(s, "auth login") != 2 || strings.Count(s, "--settings") != 2 || strings.Count(s, "none\n") != strings.Count(s, "\n") {
		t.Errorf("once is enough, and there is no token:\n%s", s)
	}
	if err := b.Remove(ctx, name, func(path string) error {
		if _, err := os.Stat(filepath.Join(path, ".claude/.credentials.json")); err == nil {
			t.Errorf("%s goes to the trash with a login in it", path)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

// TestPodmanWays: the only two ways between a container and the PC, besides the
// preview. By the gate, the panel reaches every port inside. By the relay, the
// container reaches its own memory.
func TestPodmanWays(t *testing.T) {
	if os.Getenv("ABGEN_PODMAN") == "" {
		t.Skip("needs podman: set ABGEN_PODMAN=1")
	}
	ctx := context.Background()
	b := pc(t)
	const name = "zz-ways"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, "%s %s %s", r.Method, r.URL.Path, r.Header.Get("Authorization"))
	}))
	defer server.Close()
	put(t, b.Home, map[string]string{
		"versions/2.0/claude":                                       "#!/bin/sh\necho \"$*\" >$ABGEN_TAB/args; sleep 600\n",
		".hindsight/coding-agents/dist/mcp-server.js":               "x",
		".hindsight/coding-agents/dist/claude-sessionstart-hook.js": "console.log('started with ' + process.env.HINDSIGHT_CONFIG)",
		".hindsight/coding-agent.json":                              `{"serverMode":"self-hosted","apiUrl":"` + server.URL + `","apiToken":"SECRET"}`,
		".claude/settings.json":                                     `{"hooks":{"SessionStart":[{"hooks":[{"command":"node x/claude-sessionstart-hook.js"}]}]}}`,
	})
	put(t, b.Keys, map[string]string{"claude-token": "12345\n"})
	put(t, b.Root, map[string]string{name + "/index.html": "the page"})
	t.Cleanup(func() { b.Stop(ctx, name) })
	if err := b.Open(ctx, name, 7993); err != nil {
		t.Fatal(err)
	}
	in := func(script string) string {
		out, err := exec.Command("podman", "exec", container(name), "bash", "-c", script).CombinedOutput()
		if err != nil {
			return "failed: " + string(out)
		}
		return string(out)
	}
	gate := func(b *Boxes) int {
		all, err := b.List(ctx)
		if err != nil {
			t.Fatal(err)
		}
		for _, s := range all {
			if s.Name == name {
				return s.Gate
			}
		}
		return 0
	}

	in("mkdir -p /tmp/a && echo other >/tmp/a/index.html && (python3 -m http.server --bind 127.0.0.1 --directory /tmp/a 3000 >/dev/null 2>&1 & python3 -m http.server --bind ::1 --directory /tmp/a 3001 >/dev/null 2>&1 &)")
	for _, port := range []int{3000, 3001} {
		var c net.Conn
		var err error
		for range 50 {
			if c, err = Through(ctx, gate(b), port); err == nil {
				break
			}
			time.Sleep(100 * time.Millisecond)
		}
		if err != nil {
			t.Fatal(port, err)
		}
		fmt.Fprint(c, "GET / HTTP/1.0\r\n\r\n")
		if got, _ := io.ReadAll(c); !strings.HasSuffix(string(got), "other\n") {
			t.Errorf("port %d: %q", port, got)
		}
		c.Close()
	}
	if _, err := Through(ctx, gate(b), 3002); err != ErrNobody {
		t.Errorf("nobody is there: %v", err)
	}
	in("pkill -f /usr/local/bin/gate")
	time.Sleep(1500 * time.Millisecond)
	if _, err := Through(ctx, gate(b), 3000); err != nil {
		t.Errorf("the gate doesn't come back: %v", err)
	}

	const ask = `curl -s -m 9 "$(jq -r .apiUrl $HINDSIGHT_CONFIG)/v1/default/banks/coding-agent::`
	if got := in(ask + `zz-ways/config"`); got != "GET /v1/default/banks/coding-agent::zz-ways/config Bearer SECRET" {
		t.Errorf("its memory: %q", got)
	}
	if got := in(ask + `other/config"`); !strings.Contains(got, "only to the project's own memory") {
		t.Errorf("another project's memory: %q", got)
	}
	if got := in("curl -s -m 5 " + server.URL); !strings.HasPrefix(got, "failed") {
		t.Errorf("the server itself: %q", got)
	}
	if got := in("grep -r SECRET ~ /opt/abgen /proc/[0-9]*/environ"); !strings.HasPrefix(got, "failed") {
		t.Errorf("the key for it is inside: %s", got)
	}
	if got := in(`sh -c "$(jq -r '.hooks.SessionStart[1].hooks[0].command' /opt/abgen/claude.json)"`); got != "started with "+b.Home+"/.hindsight/coding-agent.json\n" {
		t.Errorf("its hook: %q", got)
	}
	if _, err := b.Attach(ctx, name, "claude"); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 50 && !strings.Contains(in("cat ~/.abgen/tabs/claude/args"), "--mcp-config /opt/abgen/mind.json"); i++ {
		if time.Sleep(100 * time.Millisecond); i == 49 {
			t.Errorf("Claude starts without its tools: %s", in("cat ~/.abgen/tabs/claude/args"))
		}
	}

	// The panel is started again, and the container goes on.
	b.ways.Close(name)
	if got := in(ask + `zz-ways/config"`); !strings.HasPrefix(got, "failed") {
		t.Errorf("without a panel: %q", got)
	}
	again := &Boxes{Root: b.Root, Data: b.Data, Keys: b.Keys, Home: b.Home}
	if gate(again) == 0 {
		t.Error("the gate is gone")
	}
	if got := in(ask + `zz-ways/config"`); !strings.HasPrefix(got, "GET ") {
		t.Errorf("after a restart of the panel: %q", got)
	}
	again.Stop(ctx, name)
}

// Git inside reads the repos that the owner allows, by the panel and with the
// owner's login, which is nowhere in the container.
func TestPodmanRepos(t *testing.T) {
	if os.Getenv("ABGEN_PODMAN") == "" {
		t.Skip("needs podman: set ABGEN_PODMAN=1")
	}
	ctx, b, may := context.Background(), pc(t), ""
	const name, key = "zz-repos", "login-that-must-not-show"
	put(t, b.Home, map[string]string{"versions/2.0/claude": "#!/bin/sh\necho \"$*\" >~/args; sleep 600\n"})
	put(t, b.Root, map[string]string{name + "/a": "1"})
	put(t, b.Keys, map[string]string{"claude-token": "x"})
	ref := strings.Repeat("a", 40) + " refs/heads/seen-it\x00 "
	hub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, pass, _ := r.BasicAuth(); pass != key {
			w.Header().Set("WWW-Authenticate", "Basic")
			w.WriteHeader(401)
			return
		}
		w.Header().Set("Content-Type", "application/x-git-upload-pack-advertisement")
		fmt.Fprint(w, "001e# service=git-upload-pack\n0000", fmt.Sprintf("%04x%s\n0000", 5+len(ref), ref))
	}))
	defer hub.Close()
	b.hub.At, b.hub.Token = hub.URL, func(context.Context) (string, error) { return key, nil }
	b.GitHub = func(string) string { return may }
	free, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := free.Addr().(*net.TCPAddr).Port
	free.Close()
	t.Cleanup(func() { b.Stop(ctx, name) })
	if err := b.Open(ctx, name, port); err != nil {
		t.Fatal(err)
	}
	in := func(script string) string {
		out, _ := exec.Command("podman", "exec", container(name), "bash", "-c", script).CombinedOutput()
		return string(out)
	}
	if got := in("git config core.fsync; git config --get-regexp url"); got != "committed\n" {
		t.Errorf("%q", got)
	}
	may = "ann/zeta"
	if err := b.Repos(name); err != nil {
		t.Fatal(err)
	}
	for _, at := range []string{"https://github.com/ann/zeta", "git@github.com:ann/zeta.git"} {
		if got := in("cd /tmp; GIT_TERMINAL_PROMPT=0 git ls-remote " + at); !strings.Contains(got, "refs/heads/seen-it") {
			t.Errorf("%s: %s", at, got)
		}
	}
	if got := in("cd ~ && git init -q x && cd x && git -c user.name=a -c user.email=a@example.com commit -q --allow-empty -m x && git push https://github.com/ann/zeta HEAD:main"); !strings.Contains(got, "agents can't push") {
		t.Error(got)
	}
	if _, err := b.Attach(ctx, name, "claude"); err != nil {
		t.Fatal(err)
	}
	args := ""
	for i := 0; i < 50 && args == ""; i++ {
		time.Sleep(100 * time.Millisecond)
		args = in("cat ~/args 2>/dev/null")
	}
	if !strings.Contains(args, "lets you read the repo ann/zeta at GitHub") {
		t.Errorf("Claude isn't told: %s", args)
	}
	if got := in("grep -rl -e " + key + " --exclude-dir=self ~ /tmp /opt/abgen; env | grep -e " + key); got != "" {
		t.Errorf("the login is inside: %s", got)
	}
	may = ""
	if got := in("cd /tmp; GIT_TERMINAL_PROMPT=0 git ls-remote https://github.com/ann/zeta"); !strings.Contains(got, "may not read it") {
		t.Errorf("taken back, and it still works: %s", got)
	}
}
