package box

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/abno525/abgen/templates"
)

// TestPodmanGo: a new Go program is tested beside the conversation, again when a
// file changes. One from before abgen is only tested when the owner says so.
func TestPodmanGo(t *testing.T) {
	needsPodman(t)
	ctx := context.Background()
	b := pc(t)
	const name, old = "zz-go", "zz-old-go"
	if err := templates.Write(filepath.Join(b.Root, name), "go", templates.Fill{Name: name, Module: "github.com/me/" + name, Date: time.Now()}); err != nil {
		t.Fatal(err)
	}
	put(t, b.Root, map[string]string{
		old + "/go.mod":    "module old\n\ngo 1.23\n",
		old + "/a_test.go": "package old\n\nimport (\n\t\"os\"\n\t\"testing\"\n)\n\nfunc TestX(t *testing.T) { os.WriteFile(\"ran\", nil, 0o644) }\n",
	})
	t.Cleanup(func() { b.Stop(ctx, name); b.Stop(ctx, old) })
	if err := errors.Join(b.Begin(name, ""), b.Open(ctx, name, 7996), b.Open(ctx, old, 7995)); err != nil {
		t.Fatal(err)
	}
	screen := func(n string) string {
		out, _ := exec.Command("podman", "exec", container(n), "tmux", "-L", "preview", "capture-pane", "-p", "-t", "x").Output()
		return string(out)
	}
	wait := func(n string, all ...string) {
		t.Helper()
		var s string
		for range 200 {
			s = strings.Join(strings.Fields(screen(n)), " ")
			missing := false
			for _, want := range all {
				missing = missing || !strings.Contains(s, want)
			}
			if !missing {
				return
			}
			time.Sleep(200 * time.Millisecond)
		}
		t.Fatalf("%s: no %q in %s", n, all, s)
	}
	for _, n := range []string{name, old} {
		if _, err := b.Attach(ctx, n, "preview"); err != nil {
			t.Fatal(err)
		}
	}
	wait(name, "ok github.com/me/zz-go", "All fine at")
	calm := screen(name)

	wait(old, "This Go program has no page to show. Press Enter to start testing it whenever a file changes.")
	if _, err := os.Stat(filepath.Join(b.Root, old, "ran")); err == nil {
		t.Error("an older project's tests ran without a question")
	}
	exec.Command("podman", "exec", container(old), "tmux", "-L", "preview", "send-keys", "-t", "x", "Enter").Run()
	wait(old, "ok old", "All fine at")

	if s := screen(name); s != calm {
		t.Errorf("again, but nothing changed:\n%s", s)
	}
	main := filepath.Join(b.Root, name, "main.go")
	src, _ := os.ReadFile(main)
	os.WriteFile(main, []byte(strings.Replace(string(src), "Hello", "Bye", 1)), 0o644)
	wait(name, `want "Hello, world!`, "FAIL", "Something is wrong at")
	os.WriteFile(main, src, 0o644)
	wait(name, "All fine at")
	// It grew a page: then that is the preview.
	put(t, b.Root, map[string]string{name + "/public/index.html": "a page"})
	wait(name, "Serving HTTP on 127.0.0.1 port 7996")
}
