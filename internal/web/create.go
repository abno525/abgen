package web

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"

	"github.com/abno525/abgen/internal/catalog"
	"github.com/abno525/abgen/internal/create"
	"github.com/abno525/abgen/internal/scan"
)

// Maker makes new projects.
type Maker interface {
	Check(context.Context, create.Order) create.Answer
	Create(context.Context, create.Order) (p catalog.Project, note string, err error)
	Keep(create.Order) (catalog.Project, error)
}

func (v *server) names(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	send(w, http.StatusOK, v.Maker.Check(r.Context(), create.Order{
		Name: q.Get("name"), Idea: q.Get("idea"), Template: q.Get("template"), From: q.Get("from"), GitHub: q.Get("github") == "1",
	}))
}

func (v *server) create(w http.ResponseWriter, r *http.Request) {
	var o create.Order
	if !read(w, r, &o) {
		return
	}
	ctx := context.WithoutCancel(r.Context()) // a closed tab must not cut it short
	p, note, err := v.Maker.Create(ctx, o)
	if err != nil {
		refuse(w, err)
		return
	}
	if err := v.Boxes.Begin(p.Name, o.First()); err != nil {
		note = strings.TrimSpace(note + " Claude won't know the idea yet: " + err.Error())
	}
	if err := v.Machines.Begin(p.Name); err != nil {
		note = strings.TrimSpace(note + " " + err.Error())
	}
	v.answer(ctx, w, p, note)
}

func (v *server) keep(w http.ResponseWriter, r *http.Request) {
	var o create.Order
	if !read(w, r, &o) {
		return
	}
	p, err := v.Maker.Keep(o)
	if err != nil {
		refuse(w, err)
		return
	}
	v.answer(r.Context(), w, p, "")
}

// answer adds a new entry to the list, without a scan of all projects.
func (v *server) answer(ctx context.Context, w http.ResponseWriter, p catalog.Project, note string) {
	e := v.Look(ctx, p)
	v.put(e)
	send(w, http.StatusOK, struct {
		Entry scan.Entry `json:"entry"`
		Note  string     `json:"note,omitempty"`
	}{e, note})
}

func (l *list) put(e scan.Entry) {
	i, found := slices.BinarySearchFunc(l.Entries, e.Project.Name, func(x scan.Entry, name string) int { return cmp.Compare(x.Project.Name, name) })
	if found {
		l.Entries[i] = e
	} else {
		l.Entries = slices.Insert(l.Entries, i, e)
	}
}

func refuse(w http.ResponseWriter, err error) {
	status := http.StatusInternalServerError
	if taken := create.Taken(""); errors.As(err, &taken) {
		status = http.StatusConflict
	}
	fail(w, status, err.Error())
}

// read reads what the page sent. If that fails, it answers.
func read(w http.ResponseWriter, r *http.Request, to any) bool {
	d := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10))
	d.DisallowUnknownFields()
	if err := d.Decode(to); err != nil {
		fail(w, http.StatusBadRequest, "can't read that: "+err.Error())
		return false
	}
	return true
}
