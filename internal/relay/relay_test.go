package relay

import (
	"fmt"
	"io"
	"net/http"
	"testing"
)

func says(text string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { io.WriteString(w, text) })
}

func ask(t *testing.T, port int, headers ...string) (int, string) {
	t.Helper()
	req, err := http.NewRequest("GET", fmt.Sprintf("http://127.0.0.1:%d/x", port), nil)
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

func TestRelays(t *testing.T) {
	t.Parallel()
	var r Relays
	port, err := r.Open("zeta", 0, says("zeta"))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []int{0, port} {
		if again, err := r.Open("zeta", want, says("another")); again != port || err != nil {
			t.Errorf("another one: %d %v", again, err)
		}
	}
	other, err := r.Open("other", 0, says("other"))
	if other == port || err != nil {
		t.Errorf("two projects share one: %d %v", other, err)
	}
	if _, got := ask(t, port); got != "zeta" || r.Port("zeta") != port {
		t.Errorf("%q", got)
	}
	if _, got := ask(t, other); got != "other" {
		t.Errorf("%q", got)
	}
	for _, h := range [][]string{{"Origin", "https://example.org"}, {"Sec-Fetch-Site", "cross-site"}, {"Host", "example.org"}} {
		if code, _ := ask(t, port, h...); code != 403 {
			t.Errorf("a page in the browser gets through, with %q", h)
		}
	}
	r.Close("zeta")
	r.Close("zeta")
	if code, _ := ask(t, port); code != 0 || r.Port("zeta") != 0 {
		t.Error("it still answers")
	}
	// The panel is started again while the project goes on.
	if again, err := r.Open("zeta", port, says("again")); again != port || err != nil {
		t.Errorf("%d %v", again, err)
	}
	if _, got := ask(t, port); got != "again" {
		t.Errorf("%q", got)
	}
	r.Close("zeta")
	r.Close("other")
}
