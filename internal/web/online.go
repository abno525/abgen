package web

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"sync"

	"github.com/abno525/abgen/internal/catalog"
	"github.com/abno525/abgen/internal/cloudflare"
	"github.com/abno525/abgen/internal/deploy"
	"github.com/abno525/abgen/internal/push"
	"github.com/abno525/abgen/internal/scan"
)

// Deployer puts projects online, and links to them on the owner's front page.
type Deployer interface {
	Plan(ctx context.Context, name string) (deploy.Plan, error)
	Start(ctx context.Context, name string, o deploy.Order)
	Job(name string) (deploy.Job, bool)
	Stop(name string) error
	FrontPage(ctx context.Context) ([]deploy.Link, error)
	AddLink(ctx context.Context, l deploy.Link) ([]deploy.Link, error)
	RemoveLink(ctx context.Context, address string) ([]deploy.Link, error)
}

// Cloud keeps the token for Cloudflare. The page can give one, and never gets it.
type Cloud interface {
	Has() bool
	Save(ctx context.Context, token string) error
	Workers(ctx context.Context) ([]cloudflare.Worker, error)
}

// Pusher brings projects to GitHub.
type Pusher interface {
	Look(ctx context.Context, name string) (push.Look, error)
	Push(ctx context.Context, name string, o push.Order) (address string, err error)
}

// refused answers what didn't work. The page has a dialog for a missing token.
func refused(w http.ResponseWriter, err error) {
	status := http.StatusBadGateway
	if errors.Is(err, cloudflare.ErrNoToken) {
		status = http.StatusPreconditionRequired
	} else if errors.Is(err, push.Changed) {
		status = http.StatusConflict
	}
	fail(w, status, err.Error())
}

// cloud says what is at Cloudflare besides the projects.
func (v *server) cloud(w http.ResponseWriter, r *http.Request) {
	var out struct {
		Ready    bool                `json:"ready"`
		NewToken string              `json:"newToken"`
		Front    string              `json:"front"` // the owner's front page
		Links    []deploy.Link       `json:"links"`
		Strays   []cloudflare.Worker `json:"strays"`
		Error    string              `json:"error,omitempty"`
	}
	out.Ready, out.NewToken, out.Front = v.Cloud.Has(), cloudflare.NewToken, v.Front
	if out.Ready {
		var workers []cloudflare.Worker
		var err1, err2 error
		var wg sync.WaitGroup
		wg.Go(func() { workers, err1 = v.Cloud.Workers(r.Context()) })
		if v.Front != "" {
			wg.Go(func() { out.Links, err2 = v.Deployer.FrontPage(r.Context()) })
		}
		wg.Wait()
		projects, err3 := v.Store.List()
		if err := errors.Join(err1, err2, err3); err != nil {
			out.Error = err.Error()
		}
		if err3 == nil {
			out.Strays = deploy.Strays(workers, projects)
		}
	}
	send(w, http.StatusOK, out)
}

func (v *server) connect(w http.ResponseWriter, r *http.Request) {
	var in struct{ Token string }
	if !read(w, r, &in) {
		return
	}
	done(w, "", v.Cloud.Save(r.Context(), in.Token))
}

func (v *server) plan(w http.ResponseWriter, r *http.Request) {
	p, err := v.Deployer.Plan(r.Context(), r.PathValue("name"))
	if err != nil {
		refused(w, err)
		return
	}
	send(w, http.StatusOK, p)
}

func (v *server) deploy(w http.ResponseWriter, r *http.Request) {
	var o deploy.Order
	if !read(w, r, &o) {
		return
	}
	name := r.PathValue("name")
	if !v.exists(name) {
		fail(w, http.StatusNotFound, "there is no such project")
		return
	}
	v.Deployer.Start(context.WithoutCancel(r.Context()), name, o) // a closed tab must not cut it short
	v.job(w, r)
}

func (v *server) job(w http.ResponseWriter, r *http.Request) {
	j, ok := v.Deployer.Job(r.PathValue("name"))
	if !ok {
		send(w, http.StatusOK, struct{}{})
		return
	}
	send(w, http.StatusOK, j)
}

func (v *server) halt(w http.ResponseWriter, r *http.Request) {
	done(w, "", v.Deployer.Stop(r.PathValue("name")))
}

func (v *server) link(w http.ResponseWriter, r *http.Request) {
	var l deploy.Link
	if !read(w, r, &l) {
		return
	}
	all, err := v.Deployer.AddLink(context.WithoutCancel(r.Context()), l)
	if err != nil {
		refused(w, err)
		return
	}
	send(w, http.StatusOK, all)
}

func (v *server) unlink(w http.ResponseWriter, r *http.Request) {
	all, err := v.Deployer.RemoveLink(context.WithoutCancel(r.Context()), r.URL.Query().Get("url"))
	if err != nil {
		refused(w, err)
		return
	}
	send(w, http.StatusOK, all)
}

func (v *server) outgoing(w http.ResponseWriter, r *http.Request) {
	l, err := v.Pusher.Look(r.Context(), r.PathValue("name"))
	if err != nil {
		refused(w, err)
		return
	}
	send(w, http.StatusOK, l)
}

func (v *server) push(w http.ResponseWriter, r *http.Request) {
	var o push.Order
	if !read(w, r, &o) {
		return
	}
	address, err := v.Pusher.Push(context.WithoutCancel(r.Context()), r.PathValue("name"), o)
	if err != nil {
		refused(w, err)
		return
	}
	send(w, http.StatusOK, map[string]string{"address": address})
}

// again looks at a single project, and puts what it sees in the list.
func (v *server) again(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	all, err := v.Store.List()
	if err != nil {
		fail(w, http.StatusInternalServerError, err.Error())
		return
	}
	i := slices.IndexFunc(all, func(p catalog.Project) bool { return p.Name == name })
	if i < 0 && !v.exists(name) {
		fail(w, http.StatusNotFound, "there is no such project")
		return
	}
	p := catalog.Project{Name: name}
	if i >= 0 {
		p = all[i]
	}
	e := v.Look(r.Context(), p)
	if e.New = i < 0; r.Context().Err() != nil {
		return // what was cut short says nothing
	}
	v.put(e)
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.last != nil { // the entry may have been edited in the meantime
		v.join()
		if i := slices.IndexFunc(v.last.Entries, func(x scan.Entry) bool { return x.Project.Name == name }); i >= 0 {
			e = v.last.Entries[i]
		}
	}
	send(w, http.StatusOK, e)
}

// put keeps an entry that is newer than the last scan.
func (v *server) put(e scan.Entry) {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.made = append(v.made, e)
	if v.last != nil {
		v.last.put(e)
	}
}
