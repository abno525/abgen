package box

import (
	"crypto/rand"
	"crypto/subtle"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"path"
	"strings"
	"time"
)

// wicket is the way to Cloudflare for one upload. wrangler gets its address and a
// pass that opens nothing else, and the wicket puts the owner's token in its
// place. The token itself never enters the container: there, a link in the
// project to wrangler's own environment would be enough to publish it.
func wicket(api, token string) (address, pass string, end func(), err error) {
	to, err := url.Parse(api)
	if err != nil {
		return "", "", nil, err
	}
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return "", "", nil, err
	}
	pass = rand.Text()
	proxy := &httputil.ReverseProxy{Rewrite: func(r *httputil.ProxyRequest) {
		r.SetURL(&url.URL{Scheme: to.Scheme, Host: to.Host})
		if itsMe(r.In, pass) {
			r.Out.Header.Set("Authorization", "Bearer "+token)
		}
	}}
	srv := &http.Server{ReadHeaderTimeout: 10 * time.Second, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Files are sent with a key for just them, which Cloudflare gave before.
		files := strings.HasSuffix(r.URL.Path, "/workers/assets/upload") && r.Header.Get("Authorization") != ""
		if !strings.HasPrefix(path.Clean(r.URL.Path), to.Path+"/") || !itsMe(r, pass) && !files {
			http.Error(w, "not from here", http.StatusForbidden)
			return
		}
		proxy.ServeHTTP(w, r)
	})}
	go srv.Serve(l)
	return "http://" + l.Addr().String() + to.Path, pass, func() { srv.Close() }, nil
}

func itsMe(r *http.Request, pass string) bool {
	return subtle.ConstantTimeCompare([]byte(r.Header.Get("Authorization")), []byte("Bearer "+pass)) == 1
}
