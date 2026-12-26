package web

import (
	"bytes"
	"cmp"
	"context"
	"crypto/rand"
	_ "embed"
	"errors"
	"fmt"
	"io"
	"log"
	"mime"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/abno525/abgen/internal/box"
)

var previewHost = regexp.MustCompile(`^p([1-9]\d{0,4})(?:-([1-9]\d{0,4}))?\.abgen\.localhost:(\d+)$`)

// previewPort reads the project's port in p7501.abgen.localhost:7490. With a host
// name of its own, a preview can't read or change anything of the panel's. In
// p7501-3000 there is another port of that project's container, too.
func previewPort(host string, panel int) (port, other int) {
	m := previewHost.FindStringSubmatch(host)
	if m == nil || m[3] != strconv.Itoa(panel) {
		return 0, 0
	}
	port, _ = strconv.Atoi(m[1])
	other, _ = strconv.Atoi(m[2])
	return port, other
}

// gates leads to the other ports of a container. The host is the number of its
// gate, so that a connection is only used again for the same one.
var gates = &http.Transport{
	IdleConnTimeout: 30 * time.Second,
	DialContext: func(ctx context.Context, _, addr string) (net.Conn, error) {
		host, p, err := net.SplitHostPort(addr)
		gate, err1 := strconv.Atoi(strings.TrimPrefix(host, "gate"))
		port, err2 := strconv.Atoi(p)
		if err := cmp.Or(err, err1, err2); err != nil {
			return nil, err
		}
		return box.Through(ctx, gate, port)
	},
}

// guide is a script that the panel adds to a preview's pages. The panel can't see
// where another origin's page is, or go back there. The page has to do that.
//
//go:embed guide.js
var guide []byte

const guidePath = "/.abgen/guide.js"

// jail lets a page beside a conversation do what a page does, except take the
// panel's place. It isn't on the frame, because browsers don't show a PDF then.
const jail = "sandbox allow-scripts allow-same-origin allow-forms allow-popups allow-popups-to-escape-sandbox allow-modals allow-downloads allow-pointer-lock"

const nobody = `<!doctype html><title>Nothing here yet</title><style>
:root { color-scheme: light dark } body { margin: 24px; background: light-dark(#fff, #0b0b0b); color: light-dark(#1e1a17, #ece7e2); font: 14px/1.5 sans-serif }
</style><p>%s</p>`

// preview passes a request on to the project's own server, or with other to
// another one in its container. In the answer, it drops the one rule that would
// keep the page out of the panel's frame, and adds the guide.
func preview(w http.ResponseWriter, r *http.Request, port, gate, other int) {
	if r.URL.Path == guidePath {
		w.Header().Set("Content-Type", "text/javascript; charset=utf-8")
		w.Header().Set("Cache-Control", "no-cache")
		w.Write(guide)
		return
	}
	inFrame := r.Header.Get("Sec-Fetch-Dest") == "iframe"
	framedPage := inFrame && r.Method == http.MethodGet
	to, by := "127.0.0.1:"+strconv.Itoa(port), http.DefaultTransport
	if other != 0 {
		to, by = fmt.Sprintf("gate%d:%d", gate, other), gates
	}
	p := &httputil.ReverseProxy{
		Transport: by,
		Rewrite: func(pr *httputil.ProxyRequest) {
			pr.SetURL(&url.URL{Scheme: "http", Host: to})
			pr.Out.Host = pr.In.Host
			if framedPage {
				pr.Out.Header.Del("Accept-Encoding") // so that Go unpacks the page
			}
		},
		ModifyResponse: func(res *http.Response) error {
			kind, _, _ := mime.ParseMediaType(res.Header.Get("Content-Type"))
			add := framedPage && kind == "text/html" && res.Header.Get("Content-Encoding") == ""
			src, nonce := "http://"+r.Host+guidePath, rand.Text()
			res.Header.Del("X-Frame-Options")
			rules := res.Header.Values("Content-Security-Policy")
			res.Header.Del("Content-Security-Policy")
			for _, line := range rules {
				for one := range strings.SplitSeq(line, ",") {
					if left := framed(one); left != "" {
						if add {
							left = letIn(left, src, nonce)
						}
						res.Header.Add("Content-Security-Policy", left)
					}
				}
			}
			if inFrame && kind != "application/pdf" {
				res.Header.Add("Content-Security-Policy", jail)
			}
			if add {
				res.Header.Del("Content-Length")
				res.ContentLength = -1
				res.Body = &withGuide{ReadCloser: res.Body, tag: fmt.Appendf(nil, `<script src="%s" nonce="%s"></script>`, guidePath, nonce)}
			}
			return nil
		},
		ErrorHandler: func(w http.ResponseWriter, _ *http.Request, err error) {
			say := "The preview's server doesn't answer."
			if other != 0 && gate == 0 {
				say = "This project was opened before abgen was updated. Stop it and open it again to see its other ports."
			} else if errors.Is(err, box.ErrNobody) {
				say = fmt.Sprintf("Nothing listens on port %d in this project's container yet. This page looks again by itself.", other)
			}
			if !framedPage {
				http.Error(w, say, http.StatusBadGateway)
				return
			}
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.Header().Set("Refresh", "3") // it may just be starting
			w.WriteHeader(http.StatusBadGateway)
			fmt.Fprintf(w, nobody, say)
		},
		ErrorLog: log.New(io.Discard, "", 0),
	}
	p.ServeHTTP(w, r)
}

// framed returns a policy without its rule about frames.
func framed(policy string) string {
	var left []string
	for d := range strings.SplitSeq(policy, ";") {
		if f := strings.Fields(d); len(f) > 0 && !strings.EqualFold(f[0], "frame-ancestors") {
			left = append(left, strings.TrimSpace(d))
		}
	}
	return strings.Join(left, "; ")
}

// letIn returns a policy that also allows the guide, and nothing else more.
func letIn(policy, src, nonce string) string {
	all := strings.Split(policy, "; ")
	for _, name := range []string{"script-src-elem", "script-src", "default-src"} { // the first one that there is counts
		i := slices.IndexFunc(all, func(d string) bool { return strings.EqualFold(strings.Fields(d)[0], name) })
		if i < 0 {
			continue
		}
		var allowed []string
		for _, s := range strings.Fields(all[i])[1:] {
			if !strings.EqualFold(s, "'none'") {
				allowed = append(allowed, s)
			}
		}
		if slices.ContainsFunc(allowed, func(s string) bool { return strings.EqualFold(s, "'strict-dynamic'") }) {
			src = "'nonce-" + nonce + "'" // addresses don't count then
		}
		rule := strings.Join(append(allowed, src), " ")
		if name == "default-src" {
			all = append(all, "script-src "+rule)
		} else {
			all[i] = name + " " + rule
		}
		break
	}
	return strings.Join(all, "; ")
}

// withGuide puts the tag at the beginning of a page, after its doctype: without
// that in the first place, browsers would show the page as those of 1999.
type withGuide struct {
	io.ReadCloser
	tag, head []byte // head was read, and not yet passed on
	done      bool
}

var doctype = regexp.MustCompile(`(?is)^(?:\x{FEFF}|\s|<!--.*?-->)*<!doctype[^>]*>`)

func (g *withGuide) Read(p []byte) (int, error) {
	for !g.done {
		part := make([]byte, 4096)
		n, err := g.ReadCloser.Read(part)
		g.head = append(g.head, part[:n]...)
		at := doctype.FindIndex(g.head)
		start := bytes.ToLower(bytes.TrimLeft(bytes.TrimPrefix(g.head, []byte("\uFEFF")), " \t\r\n"))
		if at == nil && err == nil && len(g.head) < 1<<16 && (len(start) < len("<!doctype") || bytes.HasPrefix(start, []byte("<!"))) {
			continue // it may still come
		}
		if g.done = true; at == nil {
			at = []int{0, 0}
		}
		if len(g.head) > 0 {
			g.head = slices.Concat(g.head[:at[1]], g.tag, g.head[at[1]:])
		}
	}
	if len(g.head) > 0 {
		n := copy(p, g.head)
		g.head = g.head[n:]
		return n, nil
	}
	return g.ReadCloser.Read(p)
}
