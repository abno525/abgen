package box

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestWicket(t *testing.T) {
	t.Parallel()
	got := ""
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		got = r.Method + " " + r.Host + r.URL.String() + " " + r.Header.Get("Authorization") + " " + string(b)
	}))
	defer srv.Close()
	host := strings.TrimPrefix(srv.URL, "http://")
	at, pass, end, err := wicket(srv.URL+"/client/v4", "the-token")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(at+pass, "the-token") || len(pass) < 20 {
		t.Errorf("%q %q", at, pass)
	}
	for _, c := range []struct{ path, auth, want string }{
		{"/accounts/a/workers/x?y=z", "Bearer " + pass, "PUT " + host + "/client/v4/accounts/a/workers/x?y=z Bearer the-token body"},
		{"/accounts/a/workers/assets/upload?base64=true", "Bearer for-these", "PUT " + host + "/client/v4/accounts/a/workers/assets/upload?base64=true Bearer for-these body"},
		{"/accounts/a/workers/x", "Bearer other", ""},
		{"/accounts/a/workers/x", "", ""},
		{"/accounts/a/workers/assets/upload", "", ""},
		{"/../../elsewhere", "Bearer " + pass, ""},
	} {
		got = ""
		req, _ := http.NewRequest("PUT", at+c.path, strings.NewReader("body"))
		if c.auth != "" {
			req.Header.Set("Authorization", c.auth)
		}
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		if got != c.want || (c.want == "") != (res.StatusCode == http.StatusForbidden) {
			t.Errorf("%s with %q: %d, %q", c.path, c.auth, res.StatusCode, got)
		}
	}
	end()
	if _, err := http.Get(at + "/"); err == nil {
		t.Error("it is still open")
	}
}
