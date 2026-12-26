package hindsight

import (
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// pc makes up a PC where Claude Code remembers with Hindsight, and a server that
// says what it was asked.
func pc(t *testing.T, settings string) *Memory {
	t.Helper()
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		fmt.Fprintf(w, "%s %s %s %s", r.Method, r.RequestURI, r.Header.Get("Authorization"), b)
	}))
	t.Cleanup(s.Close)
	m := &Memory{Home: t.TempDir(), wake: func() { t.Error("the server was there already") }}
	for file, text := range map[string]string{
		".claude/settings.json":                         `{"hooks":{"Stop":[{"hooks":[{"command":"node \"x/claude-sessionstart-hook.js\""}]}]}}`,
		".hindsight/coding-agents/dist/mcp-server.js":   "x",
		".hindsight/coding-agent.json":                  strings.NewReplacer("URL", s.URL, "PORT", s.URL[strings.LastIndex(s.URL, ":")+1:]).Replace(settings),
		".hindsight/coding-agents/dist/daemon-start.js": "x",
	} {
		file = filepath.Join(m.Home, file)
		os.MkdirAll(filepath.Dir(file), 0o755)
		if err := os.WriteFile(file, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return m
}

func ask(t *testing.T, method string, port int, path, body string, headers ...string) (int, string) {
	t.Helper()
	req, err := http.NewRequest(method, fmt.Sprintf("http://127.0.0.1:%d%s", port, path), strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < len(headers); i += 2 {
		if req.Header.Set(headers[i], headers[i+1]); headers[i] == "Host" {
			req.Host = headers[i+1]
		}
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		return 0, err.Error()
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(res.Body)
	return res.StatusCode, string(b)
}

func TestOnlyItsOwnMemory(t *testing.T) {
	t.Parallel()
	m := pc(t, `{"serverMode":"self-hosted","apiUrl":"URL/","apiToken":"the-token"}`)
	port, err := m.Open("/p/zeta", 0)
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close("/p/zeta")
	const own = "/v1/default/banks/coding-agent%3A%3Azeta"
	for _, c := range []struct{ method, path string }{
		{"GET", "/health"}, {"GET", "/version"}, {"GET", "/v1/version"}, {"GET", own + "/config"}, {"GET", own + "/documents?limit=1"},
		{"GET", own + "/documents/git%3Aabc"}, {"GET", own + "/pages/tree"}, {"GET", own + "/pages/search?query=a%2Fb"}, {"GET", own + "/operations"},
		{"POST", own + "/memories"}, {"POST", own + "/memories/recall"}, {"POST", own + "/reflect"}, {"POST", own + "/import"}, {"POST", own + "/sessions/1-2"},
		{"POST", own + "/pages"}, {"POST", own + "/pages/folders"}, {"PATCH", own + "/pages/nodes/7"}, {"POST", own + "/knowledge-base/pages"}, {"PATCH", own + "/knowledge-base/nodes/7"},
	} {
		// What the container says it is doesn't count, the owner's token does.
		if code, got := ask(t, c.method, port, c.path, `{"x":1}`, "Authorization", "Bearer mine"); code != 200 || got != c.method+" "+c.path+` Bearer the-token {"x":1}` {
			t.Errorf("%s %s: %d %s", c.method, c.path, code, got)
		}
	}
	const other = "/v1/default/banks/coding-agent%3A%3Aother"
	for _, c := range []struct{ method, path string }{
		{"GET", other + "/config"}, {"POST", other + "/memories/recall"}, {"GET", own + "2/config"}, {"GET", "/v1/default/banks"}, {"GET", "/"}, {"GET", "/metrics"},
		{"GET", own + "/../coding-agent%3A%3Aother/config"}, {"GET", own + "/documents/%2e%2e/%2e%2e/coding-agent::other/config"}, {"GET", own + "/documents/..%2F..%2Fcoding-agent::other%2Fconfig"},
		{"GET", own + "//config"}, {"DELETE", own}, {"PUT", own}, {"GET", own}, {"DELETE", own + "/documents/1"}, {"PATCH", own + "/config"}, {"POST", own + "/webhooks"},
		{"POST", own + "/clone"}, {"GET", own + "/export"}, {"POST", own + "/document-transfer"}, {"POST", "/health"}, {"POST", own + "/pages/nodes/7"}, {"GET", "/openapi.json"},
	} {
		if code, got := ask(t, c.method, port, c.path, ""); code != 403 {
			t.Errorf("%s %s got through: %d %s", c.method, c.path, code, got)
		}
	}
	if code, _ := ask(t, "POST", port, own+"/import", `{"bank":{"knowledge_banks":["other"]}}`); code != 403 {
		t.Error("a memory can be told to read from others")
	}
	if code, _ := ask(t, "POST", port, own+"/import", strings.Repeat(" ", 2<<20)); code != 403 {
		t.Error("nobody looked at all of it")
	}
	for _, h := range [][]string{{"Origin", "https://example.org"}, {"Sec-Fetch-Site", "cross-site"}, {"Host", "example.org"}} {
		if code, _ := ask(t, "GET", port, own+"/config", "", h...); code != 403 {
			t.Errorf("a page in the browser can read it, with %q", h)
		}
	}
}

func TestOpenAndClose(t *testing.T) {
	t.Parallel()
	m := pc(t, `{"serverMode":"self-hosted","apiUrl":"URL"}`)
	port, _ := m.Open("/p/zeta", 0)
	if again, err := m.Open("/p/zeta", 0); again != port || err != nil {
		t.Errorf("another one: %d %v", again, err)
	}
	if again, err := m.Open("/p/zeta", port); again != port || err != nil {
		t.Errorf("another one: %d %v", again, err)
	}
	if other, err := m.Open("/p/other", 0); other == port || err != nil {
		t.Errorf("two projects share one: %d %v", other, err)
	}
	m.Close("/p/zeta")
	m.Close("/p/zeta")
	if code, _ := ask(t, "GET", port, "/health", ""); code != 0 {
		t.Error("it still answers")
	}
	// The panel is started again while the project goes on.
	if again, err := m.Open("/p/zeta", port); again != port || err != nil {
		t.Errorf("%d %v", again, err)
	}
	if code, got := ask(t, "GET", port, "/health", "", "Authorization", "Bearer mine"); code != 200 || strings.Contains(got, "mine") {
		t.Errorf("it doesn't answer, or passes on what only looks like a key: %d %s", code, got)
	}
	m.Close("/p/zeta")
	m.Close("/p/other")
}

func TestServer(t *testing.T) {
	t.Setenv("ZZ_TOKEN", "from there")
	for settings, want := range map[string]string{
		`{"serverMode":"daemon"}`:                "http://127.0.0.1:9077 map[] true",
		`{"serverMode":"daemon","apiPort":9078}`: "http://127.0.0.1:9078 map[] true",
		`{}`:                                     "https://api.hindsight.ai map[] false",
		`{"apiTokenEnv":"ZZ_TOKEN"}`:             "https://api.hindsight.ai map[Authorization:Bearer from there] false",
		`{"apiUrl":"https://h.example.org/","apiHeaders":{"X-Pass":"1"},"harnesses":{"claude-code":{"apiToken":"t"},"other":{"apiToken":"no"}}}`: "https://h.example.org map[Authorization:Bearer t X-Pass:1] false",
	} {
		at, headers, local, err := pc(t, settings).server("/p/zeta")
		if got := fmt.Sprint(at, " ", headers, " ", local); got != want || err != nil {
			t.Errorf("%s: %s %v", settings, got, err)
		}
	}
}

func TestConfig(t *testing.T) {
	t.Parallel()
	m := pc(t, `{"serverMode":"daemon","apiToken":"SECRET","apiHeaders":{"a":"SECRET"},"apiHeadersCommand":{"b":"SECRET"},"autoInject":"pages","bankId":"one for all",
		"mapPathToBank":{"/other":"SECRET"},"autoUpdate":true,"harnesses":{"claude-code":{"gitIngest":"none"}},"paths":{"/p":{"seedLimit":7},"/p/zeta":{"seedLimit":8},"/p/ze":{"seedLimit":9}}}`)
	b, err := m.Config("/p/zeta", 4321)
	if err != nil || strings.Contains(string(b), "SECRET") {
		t.Fatalf("%s %v", b, err)
	}
	var got map[string]any
	if err := json.Unmarshal(b, &got); err != nil {
		t.Fatal(err)
	}
	want := map[string]any{"serverMode": "self-hosted", "apiUrl": "http://127.0.0.1:4321", "autoUpdate": false, "codebaseSurvey": false, "autoInject": "pages", "gitIngest": "none", "seedLimit": 8.0}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("got  %v\nwant %v", got, want)
	}
}

func TestNoMemory(t *testing.T) {
	t.Parallel()
	for _, off := range []string{`{"disabled":true}`, `{"harnesses":{"claude-code":{"disabled":true}}}`, `{"banks":{"coding-agent::zeta":{"disabled":true}}}`} {
		if b, err := pc(t, off).Config("/p/zeta", 1); b != nil || err != nil {
			t.Errorf("%s: %s %v", off, b, err)
		}
	}
	home := pc(t, "").Home
	if b, err := pc(t, `{"paths":{"~/work":{"disabled":true}}}`).Config("/p/zeta", 1); b == nil || err != nil {
		t.Errorf("switched off elsewhere: %s %v", b, err)
	}
	m := pc(t, `{"paths":{"~/work":{"disabled":true}}}`)
	if b, _ := m.Config(m.Home+"/work/zeta", 1); b != nil {
		t.Error("switched off for the folder")
	}
	if b, err := pc(t, "{").Config("/p/zeta", 1); b != nil || err == nil {
		t.Error("there is a mistake in the settings, and no word about it")
	}
	for _, gone := range []string{".hindsight/coding-agents", ".claude/settings.json"} {
		m := pc(t, "{}")
		os.RemoveAll(filepath.Join(m.Home, gone))
		if b, err := m.Config("/p/zeta", 1); b != nil || err != nil || m.There() {
			t.Errorf("without %s: %s %v", gone, b, err)
		}
	}
	os.Remove(filepath.Join(home, ".hindsight/coding-agent.json")) // Hindsight then works with its cloud
	if b, err := (&Memory{Home: home}).Config("/p/zeta", 1); b == nil || err != nil {
		t.Errorf("%s %v", b, err)
	}
}

// Hindsight's server on this PC may not run yet: then it is started, once. That
// happens when a project is opened, or later when an agent asks.
func TestWake(t *testing.T) {
	t.Run("when it is opened", func(t *testing.T) { t.Parallel(); wake(t, true) })
	t.Run("when an agent asks", func(t *testing.T) { t.Parallel(); wake(t, false) })
}

func wake(t *testing.T, first bool) {
	free, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	at := free.Addr().String()
	free.Close()
	m := pc(t, fmt.Sprintf(`{"serverMode":"daemon","apiPort":%s}`, at[strings.LastIndex(at, ":")+1:]))
	starts := make(chan bool, 9)
	m.wake = func() {
		starts <- true
		go func() {
			time.Sleep(500 * time.Millisecond)
			l, err := net.Listen("tcp", at)
			if err == nil {
				t.Cleanup(func() { l.Close() })
				http.Serve(l, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { io.Copy(w, r.Body) }))
			}
		}()
	}
	port, _ := m.Open("/p/zeta", 0)
	defer m.Close("/p/zeta")
	if first {
		if m.Wake("/p/zeta"); len(starts) != 1 {
			t.Error("nobody started it")
		}
	}
	if code, got := ask(t, "POST", port, "/v1/default/banks/coding-agent::zeta/memories", "what was said"); code != 200 || got != "what was said" {
		t.Errorf("%d %s", code, got)
	}
	m.Wake("/p/zeta")
	if len(starts) != 1 {
		t.Errorf("started %d times", len(starts))
	}
}
