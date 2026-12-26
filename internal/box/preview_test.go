package box

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os/exec"
	"strings"
	"testing"
	"time"
)

func TestAddress(t *testing.T) {
	t.Parallel()
	for name, want := range map[string]string{
		"zeta": "http://zeta.localhost:7501/", "Zeta-2": "http://zeta-2.localhost:7501/", "a b": "http://preview.localhost:7501/",
		"-x": "http://preview.localhost:7501/", "x_y": "http://preview.localhost:7501/", strings.Repeat("a", 64): "http://preview.localhost:7501/",
	} {
		if got := Address(name, 7501); got != want {
			t.Errorf("%s: %s", name, got)
		}
	}
}

// TestPodmanPreview: an agent shows a server that abgen doesn't start by itself.
// It is told when the person can't see it, and the server outlives the agent.
func TestPodmanPreview(t *testing.T) {
	needsPodman(t)
	ctx := context.Background()
	b := pc(t)
	const name, port = "zz-preview", 7994
	put(t, b.Root, map[string]string{
		name + "/go.mod": "module zz\n\ngo 1.23\n",
		name + "/server.py": `import http.server, os, sys
class H(http.server.BaseHTTPRequestHandler):
    def do_GET(self):
        ok = self.headers["Host"].split(":")[0] == "localhost" or sys.argv[1] == "all" and ".localhost" in self.headers["Host"]
        self.send_response(200 if ok else 403); self.end_headers(); self.wfile.write(sys.argv[1].encode())
print("hello from the server", flush=True)
http.server.HTTPServer(("127.0.0.1", int(os.environ["PORT"])), H).serve_forever()
`,
	})
	t.Cleanup(func() { b.Stop(ctx, name) })
	if err := errors.Join(b.Begin(name, ""), b.Open(ctx, name, port)); err != nil {
		t.Fatal(err)
	}
	run := func(command string) string { // as an agent's shell does
		out, err := exec.Command("podman", "exec", container(name), "bash", "-c", command).CombinedOutput()
		if err != nil {
			return "FAILED " + string(out)
		}
		return string(out)
	}
	has := func(command, want string) {
		t.Helper()
		if got := run(command); !strings.Contains(got, want) {
			t.Errorf("%s: %q, want %q", command, got, want)
		}
	}
	page := func() string {
		res, err := http.Get(fmt.Sprintf("http://127.0.0.1:%d/", port))
		if err != nil {
			return ""
		}
		defer res.Body.Close()
		s, _ := io.ReadAll(res.Body)
		return string(s)
	}
	comes := func(want string) {
		t.Helper()
		for range 100 {
			if page() == want {
				return
			}
			time.Sleep(200 * time.Millisecond)
		}
		t.Errorf("the page is %q, want %q\n%s", page(), want, run("preview log"))
	}
	has("preview --help", "COMMAND shows the person a server")
	has("preview false", "FAILED Nothing answers on port 7994")
	if _, err := b.Attach(ctx, name, "preview"); err != nil {
		t.Fatal(err)
	}
	has("preview 'python3 server.py some'", "FAILED It answers 200 to the name localhost, but 403 to p7994.abgen.localhost")
	has("cd / && cd - >/dev/null; preview python3 server.py all", "It answers with status 200. The person sees it beside this conversation, and at http://zz-preview.localhost:7994/")
	has("preview log", "hello from the server")
	comes("all")
	has("sed -i 's/hello/welcome/' server.py; preview", "status 200")
	has("preview log", "welcome from the server")
	if s := run("preview log"); strings.Contains(s, "hello") {
		t.Errorf("what the one before said: %s", s)
	}

	if err := errors.Join(b.Stop(ctx, name), b.Open(ctx, name, port)); err != nil {
		t.Fatal(err)
	}
	if _, err := b.Attach(ctx, name, "preview"); err != nil {
		t.Fatal(err)
	}
	comes("all") // without the agent
	run("preview off")
	comes("")
	has("sleep 2; preview log", "go vet and go test")
}
