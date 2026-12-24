package web

import (
	"context"
	"net/http"

	"github.com/abno525/abgen/internal/setup"
)

// Owner keeps the settings that differ from owner to owner.
type Owner interface {
	Settings() Settings
	// Change checks and saves them, and makes them count. That puts the panel
	// together again, so the page has to load again.
	Change(ctx context.Context, projects, domain string) error
}

// Settings are those that the page shows.
type Settings struct {
	Projects string `json:"projects"` // the folder
	Domain   string `json:"domain"`
	First    bool   `json:"first,omitempty"` // the owner hasn't seen them yet
}

// Setup looks at what abgen needs on this PC, and helps to get it.
type Setup interface {
	Look(ctx context.Context, part string) (setup.Part, bool)
	Plan(what string) setup.Plan
	Install(what string) error
	Job() setup.Job
	Connect() (setup.Login, error)
	Login() setup.Login
	Cancel()
	Who(ctx context.Context) (name, email string)
	Introduce(ctx context.Context, name, email string) error
	Keep(ctx context.Context, what, key string) error
	Forget(what string) error
}

// Switch is something that is on or off.
type Switch interface {
	On() bool
	Turn(on bool) error
}

func (v *server) settings(mux *http.ServeMux) {
	ok := func(w http.ResponseWriter, v any) { send(w, http.StatusOK, v) }
	mux.HandleFunc("GET /api/settings", func(w http.ResponseWriter, _ *http.Request) { ok(w, v.Owner.Settings()) })
	mux.HandleFunc("PUT /api/settings", func(w http.ResponseWriter, r *http.Request) {
		var in struct{ Projects, Domain string }
		if !read(w, r, &in) {
			return
		}
		if err := v.Owner.Change(context.WithoutCancel(r.Context()), in.Projects, in.Domain); err != nil {
			fail(w, http.StatusConflict, err.Error())
			return
		}
		done(w, "", nil)
	})
	mux.HandleFunc("GET /api/setup/{part}", func(w http.ResponseWriter, r *http.Request) {
		p, there := v.Setup.Look(r.Context(), r.PathValue("part"))
		if !there {
			fail(w, http.StatusNotFound, "there is no such part")
			return
		}
		ok(w, p)
	})
	mux.HandleFunc("GET /api/setup/plan/{what}", func(w http.ResponseWriter, r *http.Request) { ok(w, v.Setup.Plan(r.PathValue("what"))) })
	mux.HandleFunc("GET /api/setup/job", func(w http.ResponseWriter, _ *http.Request) { ok(w, v.Setup.Job()) })
	mux.HandleFunc("POST /api/setup/job", func(w http.ResponseWriter, r *http.Request) {
		var in struct{ What string }
		if !read(w, r, &in) {
			return
		}
		if err := v.Setup.Install(in.What); err != nil {
			fail(w, http.StatusConflict, err.Error())
			return
		}
		ok(w, v.Setup.Job())
	})
	mux.HandleFunc("GET /api/setup/github/login", func(w http.ResponseWriter, _ *http.Request) { ok(w, v.Setup.Login()) })
	mux.HandleFunc("POST /api/setup/github/login", func(w http.ResponseWriter, _ *http.Request) {
		l, err := v.Setup.Connect()
		if err != nil {
			fail(w, http.StatusBadGateway, err.Error())
			return
		}
		ok(w, l)
	})
	mux.HandleFunc("DELETE /api/setup/github/login", func(w http.ResponseWriter, _ *http.Request) {
		v.Setup.Cancel()
		done(w, "", nil)
	})
	mux.HandleFunc("GET /api/setup/git/who", func(w http.ResponseWriter, r *http.Request) {
		name, email := v.Setup.Who(r.Context())
		ok(w, map[string]string{"name": name, "email": email})
	})
	mux.HandleFunc("PUT /api/setup/git/who", func(w http.ResponseWriter, r *http.Request) {
		var in struct{ Name, Email string }
		if read(w, r, &in) {
			done(w, "", v.Setup.Introduce(context.WithoutCancel(r.Context()), in.Name, in.Email))
		}
	})
	mux.HandleFunc("PUT /api/setup/keys/{what}", func(w http.ResponseWriter, r *http.Request) {
		var in struct{ Key string }
		if read(w, r, &in) {
			done(w, "", v.Setup.Keep(r.Context(), r.PathValue("what"), in.Key))
		}
	})
	mux.HandleFunc("DELETE /api/setup/keys/{what}", func(w http.ResponseWriter, r *http.Request) {
		done(w, "", v.Setup.Forget(r.PathValue("what")))
	})
	mux.HandleFunc("GET /api/setup/start", func(w http.ResponseWriter, _ *http.Request) { ok(w, map[string]bool{"on": v.Start.On()}) })
	mux.HandleFunc("PUT /api/setup/start", func(w http.ResponseWriter, r *http.Request) {
		var in struct{ On bool }
		if !read(w, r, &in) {
			return
		}
		if err := v.Start.Turn(in.On); err != nil {
			fail(w, http.StatusBadGateway, err.Error())
			return
		}
		ok(w, map[string]bool{"on": in.On})
	})
}
