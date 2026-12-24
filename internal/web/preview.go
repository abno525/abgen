package web

import (
	"io"
	"log"
	"net/http"
	"net/http/httputil"
	"net/url"
	"strconv"
	"strings"
)

// previewPort reads the port in p7501.abgen.localhost:7490. With a host name of
// its own, a preview can't read or change anything of the panel's.
func previewPort(host string, panel int) int {
	p, ok := strings.CutSuffix(host, ".abgen.localhost:"+strconv.Itoa(panel))
	n, err := strconv.Atoi(strings.TrimPrefix(p, "p"))
	if !ok || err != nil || p != "p"+strconv.Itoa(n) {
		return 0
	}
	return n
}

// preview passes a request on to the project's own server, and drops the one
// rule in the answer that would keep the page out of the panel's frame.
func preview(w http.ResponseWriter, r *http.Request, port int) {
	p := &httputil.ReverseProxy{
		Rewrite: func(pr *httputil.ProxyRequest) {
			pr.SetURL(&url.URL{Scheme: "http", Host: "127.0.0.1:" + strconv.Itoa(port)})
			pr.Out.Host = pr.In.Host
		},
		ModifyResponse: func(res *http.Response) error {
			res.Header.Del("X-Frame-Options")
			rules := res.Header.Values("Content-Security-Policy")
			res.Header.Del("Content-Security-Policy")
			for _, line := range rules {
				for one := range strings.SplitSeq(line, ",") {
					if left := framed(one); left != "" {
						res.Header.Add("Content-Security-Policy", left)
					}
				}
			}
			return nil
		},
		ErrorHandler: func(w http.ResponseWriter, _ *http.Request, _ error) {
			http.Error(w, "The preview's server doesn't answer.", http.StatusBadGateway)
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
