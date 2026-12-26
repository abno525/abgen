package web

import (
	"bufio"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/abno525/abgen/internal/box"
	"github.com/abno525/abgen/internal/catalog"
	"github.com/abno525/abgen/internal/scan"
	"github.com/gorilla/websocket"
)

// fakeBoxes runs a script on this PC instead of a container.
type fakeBoxes struct {
	script string
	err    error
	open   map[string]int
	gate   int // of all of them
	cmd    *exec.Cmd
	began  []string
	told   []string // which repos they may read
	tabs   []string // what happened to them
	pasted []byte
	notes  fakeNotes
	stays  error // why nothing may be removed
	making box.Making
}

type fakeNotes struct {
	seen  string
	quiet bool
	err   error
}

func (f *fakeNotes) Looks(project string) { f.seen = project }
func (f *fakeNotes) On() bool             { return !f.quiet }
func (f *fakeNotes) Turn(on bool) error   { f.quiet = !on; return f.err }

func (f *fakeBoxes) Making() box.Making { return f.making }

func TestMaking(t *testing.T) {
	t.Parallel()
	h, _ := setupWork(t, &fakeBoxes{making: box.Making{Step: 3, Of: 20}})
	if w := press(h, "GET", "/api/image"); w.Code != 200 || strings.TrimSpace(w.Body.String()) != `{"step":3,"of":20}` {
		t.Errorf("%d %s", w.Code, w.Body)
	}
}

func TestNotes(t *testing.T) {
	t.Parallel()
	f := &fakeBoxes{}
	h, _ := setupWork(t, f)
	if press(h, "GET", "/api/work"); f.notes.seen != "" {
		t.Errorf("looks at %q", f.notes.seen)
	}
	if press(h, "GET", "/api/work?look=new%20one"); f.notes.seen != "new one" {
		t.Errorf("looks at %q", f.notes.seen)
	}
	for _, on := range []string{"false", "true"} {
		if w := ask(h, "PUT", "/api/notes", `{"on":`+on+`}`, nil); w.Code != 200 || strings.TrimSpace(w.Body.String()) != `{"on":`+on+`}` {
			t.Errorf("%d %s", w.Code, w.Body)
		}
		if w := press(h, "GET", "/api/notes"); strings.TrimSpace(w.Body.String()) != `{"on":`+on+`}` {
			t.Errorf("%s", w.Body)
		}
	}
	f.notes.err = errors.New("no space")
	if w := ask(h, "PUT", "/api/notes", `{"on":true}`, nil); w.Code != 502 || !strings.Contains(w.Body.String(), "no space") {
		t.Errorf("%d %s", w.Code, w.Body)
	}
}

func (f *fakeBoxes) New(_ context.Context, name, kind string) (string, error) {
	f.tabs = append(f.tabs, "new "+name+" "+kind)
	return kind + "-2", f.err
}
func (f *fakeBoxes) Close(ctx context.Context, name, tab string) error {
	if ctx.Done() != nil {
		return errors.New("a closed page would cut this short")
	}
	f.tabs = append(f.tabs, "close "+name+" "+tab)
	return f.err
}
func (f *fakeBoxes) Paste(name string, picture []byte) (string, error) {
	f.pasted = picture
	return "/home/ann/" + name + ".png", f.err
}

func (f *fakeBoxes) MayRemove(string) error { return f.stays }
func (f *fakeBoxes) Remove(ctx context.Context, name string, away func(string) error) error {
	delete(f.open, name)
	return errors.Join(f.err, short(ctx), away("folder of "+name))
}

func (f *fakeBoxes) Environments(context.Context) ([]box.Environment, error) {
	return []box.Environment{{Name: "zeta", Home: 5}}, f.err
}
func (f *fakeBoxes) Discard(ctx context.Context, name string, keep bool, away func(string) error) error {
	return errors.Join(f.err, short(ctx), away(fmt.Sprintf("home of %s %v", name, keep)))
}

func (f *fakeBoxes) Open(ctx context.Context, name string, port int) error {
	if ctx.Done() != nil {
		return errors.New("a closed tab would cut this short")
	}
	f.open[name] = port
	return f.err
}
func (f *fakeBoxes) Repos(name string) error { f.told = append(f.told, name); return f.err }
func (f *fakeBoxes) Begin(name, first string) error {
	f.began = append(f.began, name+": "+first)
	return f.err
}
func (f *fakeBoxes) Stop(_ context.Context, name string) error { delete(f.open, name); return f.err }
func (f *fakeBoxes) List(context.Context) ([]box.State, error) {
	out := []box.State{}
	for n, p := range f.open {
		out = append(out, box.State{Name: n, Port: p, Gate: f.gate, Tabs: []box.Tab{{ID: "claude", Agent: "working"}}})
	}
	return out, f.err
}
func (f *fakeBoxes) Attach(_ context.Context, name, tab string) (*exec.Cmd, error) {
	if f.err != nil {
		return nil, f.err
	}
	f.cmd = exec.Command("sh", "-c", f.script, "sh", name, tab)
	return f.cmd, nil
}

func setupWork(t *testing.T, f *fakeBoxes, m ...*fakeMachines) (http.Handler, *catalog.Store) {
	t.Helper()
	m = append(m, &fakeMachines{})
	s, err := catalog.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range []catalog.Project{{Name: "zeta", Status: "live", Kind: "site"}, {Name: "gone", Status: "idea", Kind: "site"}, {Name: "has", Status: "active", Kind: "tool", Port: 7500}} {
		if err := s.Save(p); err != nil {
			t.Fatal(err)
		}
	}
	if f.open == nil {
		f.open = map[string]int{}
	}
	return Handler(Parts{Store: s, Port: 7490, Scan: func(_ context.Context, ps []catalog.Project) scan.Result {
		out := []scan.Entry{{Project: catalog.Project{Name: "new one"}, New: true, State: scan.State{Exists: true}}}
		for _, p := range ps {
			out = append(out, scan.Entry{Project: p, State: scan.State{Exists: p.Name != "gone"}})
		}
		return scan.Result{Entries: out}
	}, Pictures: noPictures{}, Boxes: f, Machines: m[0], Notes: &f.notes}), s
}

func press(h http.Handler, method, path string) *httptest.ResponseRecorder {
	return ask(h, method, path, "{}", nil)
}

func TestOpenGivesAPort(t *testing.T) {
	t.Parallel()
	f := &fakeBoxes{}
	h, s := setupWork(t, f)
	port := func(name string) int {
		all, _ := s.List()
		for _, p := range all {
			if p.Name == name {
				return p.Port
			}
		}
		return -1
	}
	for _, name := range []string{"zeta", "zeta", "new%20one", "has"} {
		if w := press(h, "POST", "/api/work/"+name); w.Code != 200 {
			t.Fatalf("%s: %d %s", name, w.Code, w.Body)
		}
	}
	zeta, fresh := port("zeta"), port("new one")
	if zeta < 7501 || zeta > 7999 || fresh < 7501 || fresh == zeta || port("has") != 7500 {
		t.Errorf("ports: zeta %d, new one %d, has %d", zeta, fresh, port("has"))
	}
	if f.open["zeta"] != zeta || f.open["new one"] != fresh || f.open["has"] != 7500 {
		t.Errorf("opened with %v", f.open)
	}
	all, _ := s.List()
	for _, p := range all {
		if p.Name == "new one" && (p.Status != "active" || p.Kind != "tool") {
			t.Errorf("a new folder became %+v", p)
		}
	}
	var got []box.State
	if err := json.Unmarshal(press(h, "GET", "/api/work").Body.Bytes(), &got); err != nil || len(got) != 3 || !slices.ContainsFunc(got, func(s box.State) bool { return s.Name == "zeta" && s.Agent == "waiting" }) {
		t.Errorf("list: %v %+v", err, got)
	}
	if w := press(h, "DELETE", "/api/work/zeta"); w.Code != 200 || f.open["zeta"] != 0 {
		t.Errorf("stop: %d %v", w.Code, f.open)
	}
	for _, name := range []string{"gone", "nobody", "..%2Fzeta"} {
		if w := press(h, "POST", "/api/work/"+name); w.Code != 404 || port(name) > 0 {
			t.Errorf("%s: %d %s", name, w.Code, w.Body)
		}
	}
	f.err = errors.New("no space left")
	if w := press(h, "POST", "/api/work/zeta"); w.Code != 502 || !strings.Contains(w.Body.String(), "no space left") {
		t.Errorf("an error: %d %s", w.Code, w.Body)
	}
}

func TestTabRoutes(t *testing.T) {
	t.Parallel()
	f := &fakeBoxes{}
	h, _ := setupWork(t, f)
	if w := ask(h, "POST", "/api/work/new%20one/tabs", `{"kind":"claude"}`, nil); w.Code != 200 || strings.TrimSpace(w.Body.String()) != `{"id":"claude-2"}` {
		t.Errorf("new: %d %s", w.Code, w.Body)
	}
	if w := press(h, "DELETE", "/api/work/new%20one/claude-2"); w.Code != 200 {
		t.Errorf("close: %d %s", w.Code, w.Body)
	}
	if got := strings.Join(f.tabs, "; "); got != "new new one claude; close new one claude-2" {
		t.Error(got)
	}
	picture := strings.Repeat("\x89PNG", 1<<20) // more than other requests may hold
	body, _ := json.Marshal(map[string][]byte{"data": []byte(picture)})
	if w := ask(h, "POST", "/api/work/zeta/pictures", string(body), nil); w.Code != 200 || strings.TrimSpace(w.Body.String()) != `{"path":"/home/ann/zeta.png"}` || string(f.pasted) != picture {
		t.Errorf("a picture: %d %.200s", w.Code, w.Body)
	}
	if w := ask(h, "POST", "/api/work/zeta/pictures", `{"data":"`+strings.Repeat("A", 30<<20)+`"}`, nil); w.Code != 400 || !strings.Contains(w.Body.String(), "20 MB") {
		t.Errorf("a huge picture: %d %.200s", w.Code, w.Body)
	}
	f.err = errors.New("close one first")
	for _, w := range []*httptest.ResponseRecorder{
		ask(h, "POST", "/api/work/zeta/tabs", `{"kind":"claude"}`, nil), press(h, "DELETE", "/api/work/zeta/claude-2"), ask(h, "POST", "/api/work/zeta/pictures", string(body), nil),
	} {
		if w.Code != 409 || !strings.Contains(w.Body.String(), "close one first") {
			t.Errorf("an error: %d %s", w.Code, w.Body)
		}
	}
}

// dial opens a terminal the way the page does.
func dial(t *testing.T, h http.Handler, path, origin string) (*websocket.Conn, *http.Response, error) {
	t.Helper()
	return dialHost(t, h, "127.0.0.1:7490", path, origin)
}

func dialHost(t *testing.T, h http.Handler, host, path, origin string) (*websocket.Conn, *http.Response, error) {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	d := websocket.Dialer{NetDialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "tcp", srv.Listener.Addr().String())
	}}
	hd := http.Header{}
	if origin != "" {
		hd.Set("Origin", origin)
	}
	c, res, err := d.Dial("ws://"+host+path, hd)
	if err == nil {
		c.SetReadDeadline(time.Now().Add(10 * time.Second))
		t.Cleanup(func() { c.Close() })
	}
	return c, res, err
}

// until reads up to the message with want in it, and returns all of it. Several
// lines can come in one message, so wait for the last one.
func until(t *testing.T, c *websocket.Conn, want string) string {
	t.Helper()
	got := ""
	for !strings.Contains(got, want) {
		_, b, err := c.ReadMessage()
		if err != nil {
			t.Fatalf("waiting for %q, got %q: %v", want, got, err)
		}
		got += string(b)
	}
	return got
}

func TestTerminal(t *testing.T) {
	t.Parallel()
	f := &fakeBoxes{script: `echo "$1 $2"; stty size; read a; echo "<$a>"; stty size; read b; exec sleep 60`}
	h, _ := setupWork(t, f)
	c, _, err := dial(t, h, "/api/work/zeta/shell?cols=90&rows=20", "http://127.0.0.1:7490")
	if err != nil {
		t.Fatal(err)
	}
	if s := until(t, c, "20 90"); !strings.Contains(s, "zeta shell") {
		t.Errorf("began with %q", s)
	}
	c.WriteMessage(websocket.TextMessage, []byte(`{"cols":101,"rows":31}`))
	c.WriteMessage(websocket.TextMessage, []byte(`nonsense`))
	c.WriteMessage(websocket.TextMessage, []byte(`{"cols":-1,"rows":99999999}`))
	c.WriteMessage(websocket.BinaryMessage, []byte("zażółć\r"))
	if s := until(t, c, "500 10"); !strings.Contains(s, "<zażółć>") {
		t.Errorf("typed, and got %q", s)
	}
	c.Close()
	for range 100 {
		if syscall.Kill(f.cmd.Process.Pid, 0) != nil {
			return
		}
		time.Sleep(30 * time.Millisecond)
	}
	t.Error("the program goes on without the page")
}

func TestTerminalEnds(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		f    *fakeBoxes
		want string
	}{
		"another window": {&fakeBoxes{script: "exit 0"}, `"end":`},
		"no key":         {&fakeBoxes{err: box.NoKey{Tab: "deepseek", File: "/x/deepseek-key"}}, "Settings"},
		"not open":       {&fakeBoxes{err: errors.New("zeta isn't open")}, "zeta isn't open"},
		"cut off":        {&fakeBoxes{script: "echo bye; exit 137"}, "bye"},
	} {
		h, _ := setupWork(t, c.f)
		conn, _, err := dial(t, h, "/api/work/zeta/deepseek", "http://127.0.0.1:7490")
		if err != nil {
			t.Fatal(name, err)
		}
		got := until(t, conn, c.want)
		for err == nil {
			var b []byte
			_, b, err = conn.ReadMessage()
			got += string(b)
		}
		if !websocket.IsCloseError(err, websocket.CloseNormalClosure) {
			t.Errorf("%s: %v", name, err)
		}
		if name == "cut off" && strings.Contains(got, `"end"`) {
			t.Error("the page wouldn't come back by itself")
		}
	}
}

func TestTerminalRefusesOthers(t *testing.T) {
	t.Parallel()
	for _, origin := range []string{"", "http://evil.example", "http://zeta.localhost:7501", "http://p7501.abgen.localhost:7490", "http://127.0.0.1:7501", "https://127.0.0.1:7490", "null"} {
		f := &fakeBoxes{script: "echo no"}
		h, _ := setupWork(t, f)
		if _, res, err := dial(t, h, "/api/work/zeta/shell", origin); err == nil || res == nil || res.StatusCode != 403 || f.cmd != nil {
			t.Errorf("%q got a terminal: %v", origin, err)
		}
	}
}

func TestTerminalPage(t *testing.T) {
	t.Parallel()
	h, _ := setupWork(t, &fakeBoxes{})
	csp := func(path string) string {
		w := press(h, "GET", path)
		if w.Code != 200 {
			t.Fatalf("%s: %d", path, w.Code)
		}
		return w.Header().Get("Content-Security-Policy")
	}
	page, term := csp("/app.css"), csp("/terminal.html")
	if strings.Contains(page, "unsafe-inline") || !strings.Contains(page, "frame-ancestors 'none'") || !strings.Contains(page, "frame-src 'self' http://*.abgen.localhost:7490;") {
		t.Errorf("the panel: %s", page)
	}
	if !strings.Contains(term, "style-src 'self' 'unsafe-inline';") || !strings.Contains(term, "frame-ancestors 'self'") || strings.Contains(term, "script-src") {
		t.Errorf("the terminal: %s", term)
	}
	// Without its own font for lines and blocks, there are gaps between them.
	style, font := press(h, "GET", "/terminal.css"), press(h, "GET", "/blocks.ttf")
	if !strings.Contains(style.Body.String(), "url(blocks.ttf)") || font.Code != 200 || !strings.HasPrefix(font.Body.String(), "\x00\x01\x00\x00") {
		t.Errorf("the font: %d", font.Code)
	}
}

// Good sites refuse to be shown in a frame. The preview does it all the same.
func TestPreview(t *testing.T) {
	t.Parallel()
	up := websocket.Upgrader{CheckOrigin: func(*http.Request) bool { return true }}
	site := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/live" {
			if c, err := up.Upgrade(w, r, nil); err == nil {
				c.WriteMessage(websocket.TextMessage, []byte("changed"))
				c.Close()
			}
			return
		}
		w.Header().Set("X-Frame-Options", "DENY")
		w.Header().Add("Content-Security-Policy", "default-src 'self'; frame-ancestors 'none'; img-src *")
		w.Header().Add("Content-Security-Policy", "Frame-Ancestors 'self', script-src 'self'")
		w.Header().Set("X-Seen", r.Method+" "+r.Host+" "+r.URL.String()+" "+r.Header.Get("X-Forwarded-For"))
		w.WriteHeader(http.StatusTeapot)
	}))
	defer site.Close()
	port := site.Listener.Addr().(*net.TCPAddr).Port
	f := &fakeBoxes{open: map[string]int{"zeta": port}}
	h, _ := setupWork(t, f)
	get := func(host, path string) *httptest.ResponseRecorder {
		return ask(h, "GET", path, "", func(r *http.Request) { r.Host = host; r.Header.Set("Sec-Fetch-Site", "cross-site") })
	}
	host := fmt.Sprintf("p%d.abgen.localhost:7490", port)
	if w := get(host, "/"); w.Code != 403 {
		t.Errorf("a port that nobody opened: %d", w.Code)
	}
	press(h, "GET", "/api/work")
	w := get(host, "/api/projects?a=1")
	if w.Code != http.StatusTeapot || w.Header().Get("X-Seen") != "GET "+host+" /api/projects?a=1" {
		t.Errorf("%d %v", w.Code, w.Header())
	}
	if got := strings.Join(w.Header().Values("Content-Security-Policy"), " | "); got != "default-src 'self'; img-src * | script-src 'self'" || w.Header().Get("X-Frame-Options") != "" {
		t.Errorf("rules left: %q %v", got, w.Header())
	}
	if w := ask(h, "GET", "/", "", func(r *http.Request) { r.Host = host; r.Header.Set("Sec-Fetch-Dest", "iframe") }); !slices.Contains(w.Header().Values("Content-Security-Policy"), jail) {
		t.Errorf("beside a conversation, it could take the panel's place: %q", w.Header())
	}
	for _, other := range []string{"p1.abgen.localhost:7490", strings.Replace(host, ".abgen", "", 1), "p" + host, "p0" + host[1:], strings.Replace(host, "7490", "80", 1), host + ".example.com", strings.Replace(host, ".", "-0.", 1), strings.Replace(host, ".", "-.", 1), strings.Replace(host, ".", "-1-2.", 1), "p1-" + host[1:], "zeta.abgen.localhost:7490"} {
		if w := get(other, "/"); w.Code != 403 {
			t.Errorf("%s: %d", other, w.Code)
		}
	}
	c, _, err := dialHost(t, h, host, "/live", "http://"+host)
	if err != nil {
		t.Fatal("live reload:", err)
	}
	until(t, c, "changed")
	press(h, "DELETE", "/api/work/zeta")
	press(h, "GET", "/api/work")
	if w := get(host, "/"); w.Code != 403 {
		t.Errorf("after stopping: %d", w.Code)
	}
}

// Another server in the container shows, too: through the container's gate.
func TestOtherPorts(t *testing.T) {
	t.Parallel()
	up := websocket.Upgrader{CheckOrigin: func(*http.Request) bool { return true }}
	site := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/live" {
			if c, err := up.Upgrade(w, r, nil); err == nil {
				c.WriteMessage(websocket.TextMessage, []byte("changed"))
				c.Close()
			}
			return
		}
		fmt.Fprint(w, "from ", r.Host, r.URL)
	}))
	defer site.Close()
	port := site.Listener.Addr().(*net.TCPAddr).Port
	gate, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer gate.Close()
	go func() { // it does what image/gate does
		for {
			c, err := gate.Accept()
			if err != nil {
				return
			}
			go func() {
				defer c.Close()
				in := bufio.NewReader(c)
				if line, _ := in.ReadString('\n'); line != fmt.Sprintf("%d\n", port) {
					c.Write([]byte("-"))
					return
				}
				to, err := net.Dial("tcp", site.Listener.Addr().String())
				if err != nil {
					return
				}
				defer to.Close()
				c.Write([]byte("+"))
				go io.Copy(to, in)
				io.Copy(c, to)
			}()
		}
	}()
	f := &fakeBoxes{open: map[string]int{"zeta": 7501}, gate: gate.Addr().(*net.TCPAddr).Port}
	h, _ := setupWork(t, f)
	get := func(host string) *httptest.ResponseRecorder {
		return ask(h, "GET", "/a?b", "", func(r *http.Request) { r.Host = host; r.Header.Set("Sec-Fetch-Dest", "iframe") })
	}
	host := fmt.Sprintf("p7501-%d.abgen.localhost:7490", port)
	if w := get(host); w.Code != 403 {
		t.Errorf("a project that nobody opened: %d", w.Code)
	}
	press(h, "GET", "/api/work")
	if w := get(host); w.Code != 200 || w.Body.String() != "from "+host+"/a?b" {
		t.Errorf("%d %s", w.Code, w.Body)
	}
	if w := get(strings.Replace(host, "p7501", "p7502", 1)); w.Code != 403 {
		t.Errorf("by the port of another project: %d", w.Code)
	}
	if w := get("p7501-1.abgen.localhost:7490"); w.Code != 502 || !strings.Contains(w.Body.String(), "Nothing listens on port 1 ") || w.Header().Get("Refresh") == "" || !strings.HasPrefix(w.Header().Get("Content-Type"), "text/html") {
		t.Errorf("%d %s %v", w.Code, w.Body, w.Header())
	}
	c, _, err := dialHost(t, h, host, "/live", "http://"+host)
	if err != nil {
		t.Fatal("live reload:", err)
	}
	until(t, c, "changed")
	f.gate = 0
	press(h, "GET", "/api/work")
	if w := get(host); w.Code != 502 || !strings.Contains(w.Body.String(), "Stop it and open it again") {
		t.Errorf("from before there were gates: %d %s", w.Code, w.Body)
	}
}

// The panel can go back in a preview only with the help of a script in its pages.
func TestGuide(t *testing.T) {
	t.Parallel()
	var page, policy, kind string
	how := "" // the server sends it
	site := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", kind)
		if policy != "" {
			w.Header().Set("Content-Security-Policy", policy)
		}
		if strings.Contains(r.Header.Get("Accept-Encoding"), "br") {
			w.Header().Set("Content-Encoding", "br") // which Go can't unpack
		} else if how == "whole" {
			io.WriteString(w, strings.ReplaceAll(page, "|", "")) // and says how long it is
			return
		} else if how == "zipped" {
			w.Header().Set("Content-Encoding", "gzip")
			z := gzip.NewWriter(w)
			defer z.Close()
			io.WriteString(z, strings.ReplaceAll(page, "|", ""))
			return
		}
		for part := range strings.SplitSeq(page, "|") { // it comes in pieces
			io.WriteString(w, part)
			w.(http.Flusher).Flush()
		}
	}))
	defer site.Close()
	port := site.Listener.Addr().(*net.TCPAddr).Port
	h, _ := setupWork(t, &fakeBoxes{open: map[string]int{"zeta": port}})
	press(h, "GET", "/api/work")
	host := fmt.Sprintf("p%d.abgen.localhost:7490", port)
	get := func(path, dest string) (string, string) {
		w := ask(h, "GET", path, "", func(r *http.Request) {
			r.Host = host
			r.Header.Set("Sec-Fetch-Dest", dest)
			r.Header.Set("Accept-Encoding", "gzip, br")
		})
		if n := w.Header().Get("Content-Length"); n != "" && n != strconv.Itoa(w.Body.Len()) {
			t.Errorf("%s: %d bytes, and it says %s", path, w.Body.Len(), n)
		}
		rules := w.Header().Values("Content-Security-Policy")
		if left := slices.DeleteFunc(slices.Clone(rules), func(s string) bool { return s == jail }); (len(left) < len(rules)) != (dest == "iframe" && kind != "application/pdf") {
			t.Errorf("%s as %s for %s: %q", path, kind, dest, rules)
		} else {
			rules = left
		}
		return w.Body.String(), strings.Join(rules, " | ")
	}
	if s, _ := get("/.abgen/guide.js", "script"); !strings.Contains(s, "canGoBack") {
		t.Errorf("the script: %q", s)
	}
	nonce := regexp.MustCompile(`nonce(="|-)[A-Z2-7]+`)
	const tag = `<script src="/.abgen/guide.js" nonce="N"></script>`
	kind = "text/html; charset=utf-8"
	for in, want := range map[string]string{
		"<!DOCTYPE html>\n<html lang=pl><head>":  "<!DOCTYPE html>" + tag + "\n<html lang=pl><head>",
		"<!-- a > b --> \n<!do|ctype ht|ml><p>x": "<!-- a > b --> \n<!do|ctype ht|ml>" + tag + "<p>x",
		"\uFEFF<!doctype html>x":                 "\uFEFF<!doctype html>" + tag + "x",
		"<p>a|b</p><!doctype html>":              tag + "<p>a|b</p><!doctype html>",
		"":                                       "",
		"<!-- never closed":                      tag + "<!-- never closed",
	} {
		page = in
		for _, how = range []string{"whole", "zipped", "in pieces"} {
			if got, _ := get("/", "iframe"); nonce.ReplaceAllString(got, "nonce${1}N") != strings.ReplaceAll(want, "|", "") {
				t.Errorf("%q\n got %q\nwant %q", in, got, want)
			}
		}
	}
	page = "<!doctype html><script>"
	if s, _ := get("/", "document"); strings.Contains(s, "guide") {
		t.Error("in a tab of its own, the page isn't as it is")
	}
	kind = "text/plain"
	if s, _ := get("/", "iframe"); s != page {
		t.Errorf("not a page: %q", s)
	}
	kind = "application/pdf" // browsers show none in a jail
	if s, rules := get("/", "iframe"); s != page || rules != "" {
		t.Errorf("a PDF: %q %q", s, rules)
	}
	kind = "text/html"
	src := "http://" + host + "/.abgen/guide.js"
	for in, want := range map[string]string{
		"":                                      "",
		"img-src *":                             "img-src *",
		"default-src 'none'; img-src *":         "default-src 'none'; img-src *; script-src " + src,
		"default-src 'self' x.org":              "default-src 'self' x.org; script-src 'self' x.org " + src,
		"Script-Src 'none'; default-src *":      "script-src " + src + "; default-src *",
		"script-src 'self' 'unsafe-inline'":     "script-src 'self' 'unsafe-inline' " + src,
		"script-src a; script-src-elem b":       "script-src a; script-src-elem b " + src,
		"script-src 'nonce-X' 'strict-dynamic'": "script-src 'nonce-N' 'strict-dynamic' 'nonce-N'",
	} {
		policy = in
		s, got := get("/", "iframe")
		if nonce.ReplaceAllString(got, "nonce${1}N") != want {
			t.Errorf("%q\n got %q\nwant %q", in, got, want)
		}
		if n := nonce.FindString(s); strings.Contains(in, "dynamic") && !strings.Contains(got, strings.Replace(n, `="`, "-", 1)) {
			t.Errorf("another nonce than in the page: %s, %s", n, got)
		}
	}
}

// The panel and its previews are parts of one site, so that logins work in the
// preview. The browser then calls a preview's request "same-site": still no.
func TestPanelAddress(t *testing.T) {
	t.Parallel()
	h, _ := setupWork(t, &fakeBoxes{})
	from := func(host, path, site string) *httptest.ResponseRecorder {
		return ask(h, "GET", path, "", func(r *http.Request) { r.Host = host; r.Header.Set("Sec-Fetch-Site", site) })
	}
	for _, host := range []string{"127.0.0.1:7490", "localhost:7490"} {
		if w := from(host, "/", "none"); w.Code != http.StatusFound || w.Header().Get("Location") != "http://abgen.localhost:7490/" {
			t.Errorf("%s: %d %s", host, w.Code, w.Header().Get("Location"))
		}
	}
	if w := from("abgen.localhost:7490", "/", "none"); w.Code != 200 {
		t.Errorf("the panel: %d", w.Code)
	}
	if w := from("abgen.localhost:7490", "/api/projects", "same-origin"); w.Code != 200 {
		t.Errorf("its API: %d", w.Code)
	}
	if w := from("abgen.localhost:7490", "/api/projects", "same-site"); w.Code != 403 {
		t.Errorf("a preview got the list: %d", w.Code)
	}
}

// Which private repos the agents may read is the owner's choice, and an open
// project knows it at once.
func TestMayRead(t *testing.T) {
	f := &fakeBoxes{open: map[string]int{}}
	h, s := setupWork(t, f)
	was := s.Get("zeta")
	body := func(before, now string) string {
		b, _ := json.Marshal(map[string]any{"purpose": was.Purpose, "status": "active", "kind": was.Kind, "domain": was.Domain, "github": now,
			"was": map[string]string{"purpose": was.Purpose, "status": was.Status, "kind": was.Kind, "domain": was.Domain, "github": before}})
		was.Status = "active"
		return string(b)
	}
	if w := ask(h, "PUT", "/api/projects/zeta", body("", "ann/zeta"), nil); w.Code != 200 || !strings.Contains(w.Body.String(), `"github":"ann/zeta"`) {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	if s.Get("zeta").GitHub != "ann/zeta" || len(f.told) != 1 {
		t.Errorf("%+v, told %q", s.Get("zeta"), f.told)
	}
	if w := ask(h, "PUT", "/api/projects/zeta", body("ann/zeta", "ann/zeta"), nil); w.Code != 200 || len(f.told) != 1 {
		t.Errorf("nothing has changed: %d, told %q", w.Code, f.told)
	}
	if w := ask(h, "PUT", "/api/projects/zeta", body("", "all"), nil); w.Code != 409 || s.Get("zeta").GitHub != "ann/zeta" {
		t.Errorf("the page showed something else: %d", w.Code)
	}
	if w := ask(h, "PUT", "/api/projects/zeta", body("ann/zeta", "some"), nil); w.Code != 400 {
		t.Errorf("%d", w.Code)
	}
	f.err = errors.New("no")
	if w := ask(h, "PUT", "/api/projects/zeta", body("ann/zeta", ""), nil); w.Code != 200 || s.Get("zeta").GitHub != "" || len(f.told) != 2 {
		t.Errorf("%d, told %q", w.Code, f.told)
	}
}
