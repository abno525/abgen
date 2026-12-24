package web

import (
	"context"
	"net/http"
	"os/exec"

	"github.com/abno525/abgen/internal/box"
	"github.com/abno525/abgen/internal/machines"
)

// Machines are other computers, reached with ssh.
type Machines interface {
	List() ([]machines.Machine, error)
	Forget(name string) error
	Begin(project string) error
	Tabs(project string) []box.Tab
	New(project, machine, kind string) (tab string, err error)
	Attach(project, tab string) (*exec.Cmd, error)
	Ended(project, tab string, code int) string
	Close(ctx context.Context, project, tab string) (note string, err error)
	Paste(ctx context.Context, project, tab string, picture []byte) (path string, err error)
	Access() (map[string][]machines.Access, error)
	Drop(project, machine string) error
	Allow(ctx context.Context, project, machine string) error
	Revoke(ctx context.Context, project, machine string) (note string, err error)
}

// done answers a change. The note is what the owner should know about it.
func done(w http.ResponseWriter, note string, err error) {
	if err != nil {
		fail(w, http.StatusConflict, err.Error())
	} else if note != "" {
		send(w, http.StatusOK, map[string]string{"note": note})
	} else {
		send(w, http.StatusOK, struct{}{})
	}
}

func (v *server) machines(w http.ResponseWriter, r *http.Request) {
	all, err := v.Machines.List()
	if err != nil {
		fail(w, http.StatusInternalServerError, err.Error())
		return
	}
	send(w, http.StatusOK, map[string]any{"machines": all})
}

func (v *server) forget(w http.ResponseWriter, r *http.Request) {
	done(w, "", v.Machines.Forget(r.PathValue("machine")))
}

func (v *server) access(w http.ResponseWriter, r *http.Request) {
	all, err := v.Machines.Access()
	if err != nil {
		done(w, "", err)
		return
	}
	send(w, http.StatusOK, all)
}

func (v *server) allow(w http.ResponseWriter, r *http.Request) {
	// A closed page must not cut it short between the two machines.
	done(w, "", v.Machines.Allow(context.WithoutCancel(r.Context()), r.PathValue("name"), r.PathValue("machine")))
}

func (v *server) revoke(w http.ResponseWriter, r *http.Request) {
	if r.URL.Query().Get("only") == "list" {
		done(w, "", v.Machines.Drop(r.PathValue("name"), r.PathValue("machine")))
		return
	}
	note, err := v.Machines.Revoke(context.WithoutCancel(r.Context()), r.PathValue("name"), r.PathValue("machine"))
	done(w, note, err)
}
