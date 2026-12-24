package deploy

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/abno525/abgen/internal/catalog"
	"github.com/abno525/abgen/internal/cloudflare"
)

const (
	linksKey = "links"         // what the front page reads
	settles  = 2 * time.Minute // until Workers KV shows a change everywhere
	copies   = 30              // of the links before a change
)

// Link is one on the owner's front page.
type Link struct {
	Title string `json:"title"`
	URL   string `json:"url"`
}

// written is what the links are since the last change, and what they were before
// that and before other changes shortly before. For a while KV may still give any
// of those.
type written struct {
	before [][]byte
	now    []byte
	at     time.Time
}

// raw reads the links, each as it is: it may have a note or more.
func (d *Deployer) raw(ctx context.Context) (value []byte, all []json.RawMessage, err error) {
	if d.Links == "" {
		return nil, nil, errors.New("there is no front page in the settings")
	}
	value, err = d.Cloud.Value(ctx, d.Links, linksKey)
	if err != nil {
		return nil, nil, err
	}
	if w := d.wrote; time.Since(w.at) < settles && slices.ContainsFunc(w.before, func(b []byte) bool { return bytes.Equal(b, value) }) {
		value = w.now
	}
	if value == nil {
		return nil, nil, nil
	}
	if err := json.Unmarshal(value, &all); err != nil {
		return nil, nil, errors.New("the links on your front page aren't a list, so they are left alone")
	}
	return value, all, nil
}

func links(all []json.RawMessage) []Link {
	out := []Link{}
	for _, r := range all {
		var l Link
		if json.Unmarshal(r, &l) == nil && l.URL != "" {
			out = append(out, l)
		}
	}
	return out
}

// same: two addresses for the same page.
func same(a, b string) bool {
	return strings.EqualFold(strings.TrimSuffix(a, "/"), strings.TrimSuffix(b, "/"))
}

// FrontPage returns the links on the owner's front page.
func (d *Deployer) FrontPage(ctx context.Context) ([]Link, error) {
	d.links.Lock()
	defer d.links.Unlock()
	_, all, err := d.raw(ctx)
	return links(all), err
}

// AddLink puts a link at the end. One to the same address gets the new title.
func (d *Deployer) AddLink(ctx context.Context, l Link) ([]Link, error) {
	l.Title = strings.TrimSpace(l.Title)
	u, err := url.Parse(l.URL)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil {
		return nil, fmt.Errorf("%q can't be linked to", l.URL)
	}
	if l.Title == "" || utf8.RuneCountInString(l.Title) > 80 || strings.ContainsFunc(l.Title, unicode.IsControl) {
		return nil, errors.New("a link needs a title of at most 80 characters")
	}
	return d.change(ctx, func(all []json.RawMessage) ([]json.RawMessage, error) {
		for i, r := range all {
			fields, old := map[string]json.RawMessage{}, Link{}
			if json.Unmarshal(r, &old) != nil || !same(old.URL, l.URL) || json.Unmarshal(r, &fields) != nil {
				continue
			}
			var err error
			if fields["title"], err = encode(l.Title); err != nil {
				return nil, err
			}
			all[i], err = encode(fields)
			return all, err
		}
		b, err := encode(l)
		return append(all, b), err
	})
}

// RemoveLink takes off every link to an address.
func (d *Deployer) RemoveLink(ctx context.Context, address string) ([]Link, error) {
	return d.change(ctx, func(all []json.RawMessage) ([]json.RawMessage, error) {
		return slices.DeleteFunc(all, func(r json.RawMessage) bool {
			var l Link
			return json.Unmarshal(r, &l) == nil && l.URL != "" && same(l.URL, address)
		}), nil
	})
}

func (d *Deployer) change(ctx context.Context, f func([]json.RawMessage) ([]json.RawMessage, error)) ([]Link, error) {
	d.links.Lock()
	defer d.links.Unlock()
	before, all, err := d.raw(ctx)
	if err != nil {
		return nil, err
	}
	if all, err = f(slices.Clone(all)); err != nil {
		return nil, err
	}
	if all == nil {
		all = []json.RawMessage{}
	}
	after, err := encode(all)
	if err != nil {
		return nil, err
	}
	if before != nil {
		if err := d.keep(before); err != nil {
			return nil, fmt.Errorf("the links were left alone, because a copy of them can't be kept: %w", err)
		}
	}
	if err := d.Cloud.Put(ctx, d.Links, linksKey, after); err != nil {
		return nil, err
	}
	if time.Since(d.wrote.at) > settles {
		d.wrote.before = nil
	}
	d.wrote = written{append(d.wrote.before, before), after, time.Now()}
	return links(all), nil
}

// keep saves the links as they were, and drops the oldest copies.
func (d *Deployer) keep(value []byte) error {
	dir := filepath.Join(d.Data, "backups", "links")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(dir, time.Now().UTC().Format("2006-01-02T15-04-05.000")+".json"), value, 0o600); err != nil {
		return err
	}
	old, _ := filepath.Glob(filepath.Join(dir, "*.json")) // sorted, so by date
	for len(old) > copies {
		os.Remove(old[0])
		old = old[1:]
	}
	return nil
}

// encode writes JSON as a person would, for whoever edits it by hand.
func encode(v any) ([]byte, error) {
	var b bytes.Buffer
	e := json.NewEncoder(&b)
	e.SetEscapeHTML(false)
	e.SetIndent("", "  ")
	err := e.Encode(v)
	return bytes.TrimSpace(b.Bytes()), err
}

// Strays are the Workers at Cloudflare that belong to no project.
func Strays(workers []cloudflare.Worker, projects []catalog.Project) []cloudflare.Worker {
	return slices.DeleteFunc(slices.Clone(workers), func(w cloudflare.Worker) bool {
		return slices.ContainsFunc(projects, func(p catalog.Project) bool {
			return w.Name == worker(p) || p.Domain != "" && slices.Contains(w.Hosts, p.Domain)
		})
	})
}
