// Package cloudflare keeps the owner's token for Cloudflare and asks there what
// is online. The token goes nowhere else, and into no error.
package cloudflare

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/abno525/abgen/internal/keys"
)

const (
	api     = "https://api.cloudflare.com/client/v4"
	waiting = 20 * time.Second
	most    = 16 << 20 // bytes in an answer
)

// NewToken is the page where the owner makes a token, with its rights filled in.
var NewToken = "https://dash.cloudflare.com/profile/api-tokens?permissionGroupKeys=" + url.QueryEscape(
	`[{"key":"workers_scripts","type":"edit"},{"key":"workers_routes","type":"edit"},{"key":"workers_kv_storage","type":"edit"},{"key":"account_settings","type":"read"}]`) +
	"&accountId=*&zoneId=all&name=abgen"

// ErrNoToken: the owner didn't save one yet.
var ErrNoToken = errors.New("there is no token for Cloudflare yet")

type Cloud struct {
	File string // with the token
	Base string // of the API, if it isn't Cloudflare's: for tests

	mu      sync.Mutex
	known   string // the token that account belongs to
	account string
}

// Worker is one that runs at Cloudflare, with the host names that lead to it.
type Worker struct {
	Name     string    `json:"name"`
	Modified time.Time `json:"modified"`
	Hosts    []string  `json:"hosts,omitempty"`
}

// Has says whether there is a token.
func (c *Cloud) Has() bool { return keys.Read(c.File) != "" }

// API is where Cloudflare answers.
func (c *Cloud) API() string { return cmp.Or(c.Base, api) }

// Save keeps a token if it works. Otherwise the one before stays.
func (c *Cloud) Save(ctx context.Context, token string) error {
	token = strings.TrimSpace(token)
	if len(token) < 10 || len(token) > 500 || strings.ContainsFunc(token, func(r rune) bool { return r > '~' || unicode.IsSpace(r) || unicode.IsControl(r) }) {
		return errors.New("that isn't a token. It is one long word, which Cloudflare shows once after \"Create Token\"")
	}
	account, err := c.owner(ctx, token)
	if err != nil {
		return err
	}
	if err := errors.Join(c.get(ctx, token, "/accounts/"+account+"/workers/scripts", new([]any)), c.get(ctx, token, "/accounts/"+account+"/workers/domains", new([]any))); err != nil {
		return fmt.Errorf("the token can't be used for Workers: %w", err)
	}
	return keys.Save(c.File, token)
}

// Remove deletes the token from this PC. At Cloudflare it still works.
func (c *Cloud) Remove() error { return keys.Remove(c.File) }

// owner finds the one account that a token is for.
func (c *Cloud) owner(ctx context.Context, token string) (string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.known == token {
		return c.account, nil
	}
	var all []struct{ ID, Name string }
	if err := c.get(ctx, token, "/accounts", &all); err != nil {
		return "", err
	}
	switch len(all) {
	case 0:
		return "", errors.New("the token doesn't say which account it is for. Make a new one with the link, which gives it the right \"Account Settings: Read\"")
	case 1:
		c.known, c.account = token, all[0].ID
		return c.account, nil
	}
	return "", fmt.Errorf("the token is for %d accounts. Make one with a single account under \"Account Resources\"", len(all))
}

// Key returns the token and the account that it is for.
func (c *Cloud) Key(ctx context.Context) (token, account string, err error) {
	if token = keys.Read(c.File); token == "" {
		return "", "", ErrNoToken
	}
	account, err = c.owner(ctx, token)
	return token, account, err
}

// Workers returns all of the account's, sorted by name.
func (c *Cloud) Workers(ctx context.Context) ([]Worker, error) {
	token, account, err := c.Key(ctx)
	if err != nil {
		return nil, err
	}
	var found []struct {
		ID       string
		Modified time.Time `json:"modified_on"`
	}
	var domains []struct{ Hostname, Service string }
	var wg sync.WaitGroup
	var err1, err2 error
	wg.Go(func() { err1 = c.get(ctx, token, "/accounts/"+account+"/workers/scripts", &found) })
	wg.Go(func() { err2 = c.get(ctx, token, "/accounts/"+account+"/workers/domains", &domains) })
	wg.Wait()
	if err := cmp.Or(err1, err2); err != nil {
		return nil, err
	}
	all := make([]Worker, len(found))
	for i, f := range found {
		all[i] = Worker{Name: f.ID, Modified: f.Modified}
		for _, d := range domains {
			if d.Service == f.ID {
				all[i].Hosts = append(all[i].Hosts, d.Hostname)
			}
		}
		slices.Sort(all[i].Hosts)
	}
	slices.SortFunc(all, func(a, b Worker) int { return strings.Compare(a.Name, b.Name) })
	return all, nil
}

const noSubdomain = 10007 // what Cloudflare says when an account is new

// Subdomain is the name below which Workers without an address of their own are.
func (c *Cloud) Subdomain(ctx context.Context) (string, error) {
	token, account, err := c.Key(ctx)
	if err != nil {
		return "", err
	}
	var s struct{ Subdomain string }
	err = c.get(ctx, token, "/accounts/"+account+"/workers/subdomain", &s)
	var no refusal
	if errors.As(err, &no) && no.Code == noSubdomain || err == nil && s.Subdomain == "" {
		return "", errors.New("your Cloudflare account has no address at workers.dev yet. Open \"Workers & Pages\" at dash.cloudflare.com once to get one, and then look again")
	} else if err != nil {
		return "", err
	}
	return s.Subdomain + ".workers.dev", nil
}

func (c *Cloud) value(account, namespace, key string) string {
	return "/accounts/" + account + "/storage/kv/namespaces/" + url.PathEscape(namespace) + "/values/" + url.PathEscape(key)
}

// Value reads from Workers KV. It is nil if there is nothing at key.
func (c *Cloud) Value(ctx context.Context, namespace, key string) ([]byte, error) {
	token, account, err := c.Key(ctx)
	if err != nil {
		return nil, err
	}
	status, b, err := c.do(ctx, token, http.MethodGet, c.value(account, namespace, key), nil)
	switch {
	case err != nil:
		return nil, err
	case status == http.StatusOK:
		return b, nil
	}
	if e := said(status, b); e.Code != 10009 { // the key isn't there
		return nil, e
	}
	return nil, nil
}

// Put writes to Workers KV.
func (c *Cloud) Put(ctx context.Context, namespace, key string, value []byte) error {
	token, account, err := c.Key(ctx)
	if err != nil {
		return err
	}
	status, b, err := c.do(ctx, token, http.MethodPut, c.value(account, namespace, key), value)
	if err != nil {
		return err
	}
	return read(status, b, new(any))
}

func (c *Cloud) get(ctx context.Context, token, path string, to any) error {
	status, b, err := c.do(ctx, token, http.MethodGet, path, nil)
	if err != nil {
		return err
	}
	return read(status, b, to)
}

// client goes nowhere else, even if it is told to.
var client = &http.Client{Timeout: waiting, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}

func (c *Cloud) do(ctx context.Context, token, method, path string, body []byte) (status int, b []byte, err error) {
	req, err := http.NewRequestWithContext(ctx, method, c.API()+path, bytes.NewReader(body))
	if err != nil {
		return 0, nil, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	if body != nil {
		req.Header.Set("Content-Type", "application/octet-stream")
	}
	res, err := client.Do(req)
	if err != nil {
		var u *url.Error
		if errors.As(err, &u) {
			err = u.Err // without the address
		}
		return 0, nil, fmt.Errorf("Cloudflare can't be asked: %w", err)
	}
	defer res.Body.Close()
	b, err = io.ReadAll(io.LimitReader(res.Body, most))
	if err != nil {
		return 0, nil, fmt.Errorf("Cloudflare's answer broke off: %w", err)
	}
	return res.StatusCode, b, nil
}

// refusal is what Cloudflare says when it doesn't do something.
type refusal struct {
	Code    int
	Message string
	status  int
}

func (r refusal) Error() string {
	if r.Message == "" {
		return fmt.Sprintf("Cloudflare gave an answer that makes no sense (%d). Is this PC online?", r.status)
	}
	return fmt.Sprintf("Cloudflare says: %s (%d)", r.Message, r.Code)
}

func said(status int, b []byte) refusal {
	var in struct{ Errors []refusal }
	if json.Unmarshal(b, &in) != nil || len(in.Errors) == 0 {
		return refusal{status: status}
	}
	return in.Errors[0]
}

func read(status int, b []byte, to any) error {
	var in struct {
		Success bool
		Result  json.RawMessage
	}
	if json.Unmarshal(b, &in) != nil || !in.Success || json.Unmarshal(in.Result, to) != nil {
		return said(status, b)
	}
	return nil
}
