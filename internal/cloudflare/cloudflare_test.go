package cloudflare

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/abno525/abgen/internal/cloudflare/standin"
)

const token = "a-token-for-tests"

func cloud(t *testing.T, h http.Handler) *Cloud {
	t.Helper()
	s := httptest.NewServer(h)
	t.Cleanup(s.Close)
	return &Cloud{File: filepath.Join(t.TempDir(), "new", "cloudflare-token"), Base: s.URL + "/client/v4"}
}

func TestSave(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	c := cloud(t, standin.New(token))
	if _, _, err := c.Key(ctx); !errors.Is(err, ErrNoToken) || c.Has() {
		t.Errorf("without a token: %v", err)
	}
	for _, wrong := range []string{"", "  ", "another-token-for-tests", "two words", "a\nb"} {
		if err := c.Save(ctx, wrong); err == nil || wrong != "" && strings.TrimSpace(wrong) != "" && strings.Contains(err.Error(), wrong) || c.Has() {
			t.Errorf("%q: %v", wrong, err)
		}
	}
	if err := c.Save(ctx, " "+token+"\n"); err != nil {
		t.Fatal(err)
	}
	if fi, err := os.Stat(c.File); err != nil || fi.Mode().Perm() != 0o600 || !c.Has() {
		t.Errorf("the file: %v %v", fi, err)
	}
	if fi, err := os.Stat(filepath.Dir(c.File)); err != nil || fi.Mode().Perm() != 0o700 {
		t.Errorf("its folder: %v %v", fi, err)
	}
	if err := c.Save(ctx, "another-token-for-tests"); err == nil {
		t.Error("a wrong one was taken")
	}
	if got, account, err := c.Key(ctx); err != nil || got != token || account != standin.Account {
		t.Errorf("the one before must stay: %q %q %v", got, account, err)
	}
	if again := (&Cloud{File: c.File, Base: c.Base}); !again.Has() {
		t.Error("it is gone after a restart")
	}
	for range 2 { // it may be gone already
		if err := c.Remove(); err != nil || c.Has() {
			t.Errorf("it can't be removed: %v", err)
		}
	}
	if _, _, err := c.Key(ctx); !errors.Is(err, ErrNoToken) {
		t.Errorf("after removing it: %v", err)
	}
}

func TestSaveNeedsOneAccountAndItsRights(t *testing.T) {
	t.Parallel()
	for what, c := range map[string]struct{ accounts, refuse string }{
		"no account":   {accounts: `[]`},
		"two accounts": {accounts: `[{"id":"1","name":"One"},{"id":"2","name":"Two"}]`},
		"no Workers":   {accounts: `[{"id":"1","name":"One"}]`, refuse: "/workers/"},
	} {
		got := cloud(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if c.refuse != "" && strings.Contains(r.URL.Path, c.refuse) {
				w.WriteHeader(403)
				w.Write([]byte(`{"success":false,"errors":[{"code":10000,"message":"Authentication error"}],"result":null}`))
				return
			}
			w.Write([]byte(`{"success":true,"errors":[],"result":` + c.accounts + `}`))
		}))
		if err := got.Save(context.Background(), token); err == nil || got.Has() {
			t.Errorf("%s: %v", what, err)
		}
	}
}

func TestWorkers(t *testing.T) {
	t.Parallel()
	ctx, s := context.Background(), standin.New(token)
	day := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	s.Put("shop", standin.Worker{Modified: day}, "www.example.org", "shop.example.org")
	s.Put("alone", standin.Worker{Modified: day})
	c := cloud(t, s)
	if err := c.Save(ctx, token); err != nil {
		t.Fatal(err)
	}
	all, err := c.Workers(ctx)
	if err != nil || len(all) != 2 || all[0].Name != "alone" || len(all[0].Hosts) != 0 ||
		all[1].Name != "shop" || strings.Join(all[1].Hosts, " ") != "shop.example.org www.example.org" || !all[1].Modified.Equal(day) {
		t.Errorf("%+v %v", all, err)
	}
	if sub, err := c.Subdomain(ctx); err != nil || sub != "owner.workers.dev" {
		t.Errorf("%q %v", sub, err)
	}
	s.Break("workers/domains")
	if _, err := c.Workers(ctx); err == nil || !strings.Contains(err.Error(), "Authentication error") {
		t.Errorf("half an answer isn't one: %v", err)
	}
}

func TestValues(t *testing.T) {
	t.Parallel()
	ctx, s := context.Background(), standin.New(token)
	c := cloud(t, s)
	if err := c.Save(ctx, token); err != nil {
		t.Fatal(err)
	}
	if b, err := c.Value(ctx, "ns", "links"); b != nil || err != nil {
		t.Errorf("none: %q %v", b, err)
	}
	if err := c.Put(ctx, "ns", "links", []byte(`[{"title":"ż"}]`)); err != nil {
		t.Fatal(err)
	}
	if b, err := c.Value(ctx, "ns", "links"); string(b) != `[{"title":"ż"}]` || err != nil {
		t.Errorf("%q %v", b, err)
	}
	s.Break("GET /accounts/" + standin.Account + "/storage")
	if b, err := c.Value(ctx, "ns", "links"); err == nil {
		t.Errorf("an error must not look like an empty value: %q", b)
	}
}

func TestTheTokenStaysHere(t *testing.T) {
	t.Parallel()
	elsewhere := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("asked another server, with %q", r.Header.Get("Authorization"))
	}))
	defer elsewhere.Close()
	c := cloud(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, elsewhere.URL, http.StatusFound)
	}))
	if err := c.Save(context.Background(), token); err == nil || strings.Contains(err.Error(), token) {
		t.Errorf("%v", err)
	}
	c = cloud(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write([]byte("<html>a login page of the hotel")) }))
	if err := c.Save(context.Background(), token); err == nil || strings.Contains(err.Error(), "hotel") {
		t.Errorf("not an answer from Cloudflare: %v", err)
	}
}

func TestNewToken(t *testing.T) {
	t.Parallel()
	u, err := url.Parse(NewToken)
	if err != nil || u.Host != "dash.cloudflare.com" {
		t.Fatal(u, err)
	}
	want := `[{"key":"workers_scripts","type":"edit"},{"key":"workers_routes","type":"edit"},{"key":"workers_kv_storage","type":"edit"},{"key":"account_settings","type":"read"}]`
	if q := u.Query(); q.Get("permissionGroupKeys") != want || q.Get("accountId") != "*" || q.Get("zoneId") != "all" || q.Get("name") != "abgen" {
		t.Errorf("%v", q)
	}
}

// TestNoSubdomain: an account that never had a Worker has no address for one.
func TestNoSubdomain(t *testing.T) {
	t.Parallel()
	for _, answer := range []string{`{"success":false,"errors":[{"code":10007,"message":"not found"}]}`, `{"success":true,"result":{"subdomain":""}}`} {
		full := standin.New(token)
		c := cloud(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if !strings.HasSuffix(r.URL.Path, "/workers/subdomain") {
				full.ServeHTTP(w, r)
				return
			}
			if strings.Contains(answer, "false") {
				w.WriteHeader(404)
			}
			w.Write([]byte(answer))
		}))
		if err := c.Save(t.Context(), token); err != nil {
			t.Fatal(err)
		}
		if got, err := c.Subdomain(t.Context()); err == nil || !strings.Contains(err.Error(), "dash.cloudflare.com") {
			t.Errorf("%s: %q %v", answer, got, err)
		}
	}
}
