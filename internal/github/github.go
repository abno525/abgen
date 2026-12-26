// Package github lets a project's agents read private repos at GitHub. The
// owner's login stays on the PC: git in the container asks the panel, and the
// panel adds the login where the owner allowed it. Nothing can be pushed that way.
package github

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os/exec"
	"path"
	"regexp"
	"strings"
	"sync"
	"time"
)

// All stands for every repo that the owner can read. In its place there can be
// one repo, as OWNER/NAME, or nothing.
const All = "all"

// File has what a project's git needs to ask the panel, in the project's home
// folder. /etc/gitconfig in the image reads it.
const File = ".abgen/github"

// Path is where the panel's relay leads here.
const Path = "/github/"

var (
	address = regexp.MustCompile(`^(?:https://github\.com/|git@github\.com:|ssh://git@github\.com/)([\w-][\w.-]*/[\w.-]+?)(?:\.git)?/?$`)
	valid   = regexp.MustCompile(`^[\w-][\w.-]*/[\w.-]+$`)
	asks    = regexp.MustCompile(`^` + Path + `([\w-][\w.-]*/[\w.-]+?)(?:\.git)?/(info/refs|git-upload-pack|git-receive-pack)$`)
)

// Repo says which repo at GitHub has this address, as OWNER/NAME. It is empty if
// the address leads elsewhere.
func Repo(at string) string {
	if m := address.FindStringSubmatch(at); m != nil && Valid(m[1]) {
		return m[1]
	}
	return ""
}

// Valid: agents may read that, or nothing.
func Valid(may string) bool {
	return may == "" || may == All || valid.MatchString(may) && path.Clean(may) == may && !strings.HasSuffix(may, ".git")
}

// Config is the text of File: git asks the relay on this port for the repos that
// the agents may read. The first line is for the script that starts them.
func Config(may string, port int) []byte {
	if may == "" || port == 0 {
		return nil
	}
	repo := may
	if may == All {
		repo = ""
	}
	return fmt.Appendf(nil, "# %s\n[url \"http://127.0.0.1:%d%s%s\"]\n\tinsteadOf = https://github.com/%[4]s\n\tinsteadOf = git@github.com:%[4]s\n\tinsteadOf = ssh://git@github.com/%[4]s\n", may, port, Path, repo)
}

// Hub is GitHub, with the login that the owner has there. The zero value is ready
// for use.
type Hub struct {
	At    string                                // if it isn't the real one: for tests
	Token func(context.Context) (string, error) // the same

	mu    sync.Mutex
	login string
	asked time.Time
	seen  map[string]look // by repo
}

type look struct {
	public bool
	at     time.Time
}

const fresh = time.Minute

var carrier = &http.Transport{Proxy: http.ProxyFromEnvironment, ForceAttemptHTTP2: true, DisableCompression: true, IdleConnTimeout: 30 * time.Second}

// Handler passes on what git asks when it reads a repo. may says what the owner
// allows the project's agents right now.
func (h *Hub) Handler(may func() string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		no := func(format string, a ...any) { // git shows it to the agent
			http.Error(w, "abgen: "+fmt.Sprintf(format, a...), http.StatusForbidden)
		}
		m := asks.FindStringSubmatch(r.URL.Path)
		switch {
		case m == nil || path.Clean(r.URL.Path) != r.URL.Path:
			no("only git's own way of reading a repo works here")
			return
		case m[2] == "git-receive-pack" || r.URL.RawQuery == "service=git-receive-pack":
			no("agents can't push. The person does that outside, with Push in abgen")
			return
		case r.Method+" "+m[2]+"?"+r.URL.RawQuery != "GET info/refs?service=git-upload-pack" && r.Method+" "+m[2]+"?"+r.URL.RawQuery != "POST git-upload-pack?":
			no("only git's own way of reading a repo works here")
			return
		}
		repo, login := m[1], ""
		public, err := h.public(r.Context(), repo)
		if err != nil {
			http.Error(w, "abgen: GitHub doesn't answer", http.StatusBadGateway)
			return
		} else if !public {
			if now := may(); now != All && !strings.EqualFold(now, repo) {
				no("%s is private or isn't there, and this project's agents may not read it. The person can allow that in abgen, with Edit", repo)
				return
			}
			if login, err = h.ask(r.Context()); err != nil {
				no("%s is private or isn't there, and abgen isn't connected to GitHub. The person can do that in abgen's Settings", repo)
				return
			}
		}
		out := r.Clone(r.Context())
		out.URL, out.Host = h.url(repo, m[2], r.URL.RawQuery), ""
		out.Header.Del("Authorization")
		out.Header.Del("Cookie")
		if login != "" {
			out.SetBasicAuth("x-access-token", login)
		}
		(&httputil.ReverseProxy{
			FlushInterval: -1,
			Transport:     carrier,
			Rewrite:       func(*httputil.ProxyRequest) {}, // that is done
			ModifyResponse: func(res *http.Response) error {
				res.Header.Del("Set-Cookie")
				if to, ok := strings.CutPrefix(res.Header.Get("Location"), h.home()+"/"); ok { // the repo has another name now
					res.Header.Set("Location", "http://"+r.Host+Path+to)
				}
				if res.StatusCode == http.StatusUnauthorized { // git would ask for a name and a password
					h.forget()
					return errLogin
				}
				return nil
			},
			ErrorHandler: func(w http.ResponseWriter, _ *http.Request, err error) {
				if errors.Is(err, errLogin) {
					no("GitHub doesn't take abgen's login any more. The person can connect it again in abgen's Settings")
					return
				}
				http.Error(w, "abgen: GitHub doesn't answer", http.StatusBadGateway)
			},
		}).ServeHTTP(w, out)
	})
}

var errLogin = errors.New("the login isn't taken")

func (h *Hub) home() string {
	if h.At != "" {
		return h.At
	}
	return "https://github.com"
}

func (h *Hub) url(repo, what, query string) *url.URL {
	u, err := url.Parse(h.home() + "/" + repo + ".git/" + what)
	if err != nil {
		return &url.URL{} // the request fails then
	}
	u.RawQuery = query
	return u
}

// public asks GitHub whether everybody can read a repo. For those, the login stays
// out of it: some organizations refuse one that they don't know, even there.
func (h *Hub) public(ctx context.Context, repo string) (bool, error) {
	key := strings.ToLower(repo)
	h.mu.Lock()
	l, ok := h.seen[key]
	h.mu.Unlock()
	if ok && time.Since(l.at) < fresh {
		return l.public, nil
	}
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, h.url(repo, "info/refs", "service=git-upload-pack").String(), nil)
	if err != nil {
		return false, err
	}
	req.Header.Set("User-Agent", "git/2 (abgen)")
	req.Header.Set("Git-Protocol", "version=2") // a short answer
	res, err := carrier.RoundTrip(req)
	if err != nil {
		return false, err
	}
	res.Body.Close()
	l = look{at: time.Now()}
	switch res.StatusCode {
	case http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound:
	default:
		l.public = true // or GitHub has trouble, and says so itself
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.seen == nil || len(h.seen) > 1000 {
		h.seen = map[string]look{}
	}
	h.seen[key] = l
	return l.public, nil
}

// ask gets the login from gh, which keeps it.
func (h *Hub) ask(ctx context.Context) (string, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.login != "" && time.Since(h.asked) < fresh {
		return h.login, nil
	}
	get := h.Token
	if get == nil {
		get = fromGh
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	t, err := get(ctx)
	if t = strings.TrimSpace(t); err == nil && t == "" {
		err = io.ErrUnexpectedEOF
	}
	if err != nil {
		return "", err
	}
	h.login, h.asked = t, time.Now()
	return t, nil
}

func (h *Hub) forget() {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.login = ""
}

func fromGh(ctx context.Context) (string, error) {
	cmd := exec.CommandContext(ctx, "gh", "auth", "token", "--hostname", "github.com")
	cmd.WaitDelay = time.Second
	out, err := cmd.Output()
	return string(out), err
}
