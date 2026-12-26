package web

import (
	"context"
	"net/http"
	"slices"
	"strings"

	"github.com/abno525/abgen/internal/catalog"
	"github.com/abno525/abgen/internal/scan"
)

// remove deletes a project from this PC: its folder, its home and its file in the
// catalog go to the trash. What is online or on GitHub stays. Keys that open
// other machines come first, because afterwards nothing would say where they are.
func (v *server) remove(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	all, err := v.Store.List()
	if err != nil {
		fail(w, http.StatusInternalServerError, err.Error())
		return
	}
	if !slices.ContainsFunc(all, func(p catalog.Project) bool { return p.Name == name }) && !v.exists(name) {
		fail(w, http.StatusNotFound, "there is no such project")
		return
	}
	if err := v.Boxes.MayRemove(name); err != nil {
		fail(w, http.StatusConflict, err.Error())
		return
	}
	if j, ok := v.Deployer.Job(name); ok && !j.Ended {
		fail(w, http.StatusConflict, "it is being deployed right now. Wait until that has ended")
		return
	}
	if err := v.Room(name); err != nil {
		fail(w, http.StatusConflict, "Nothing was deleted: "+err.Error())
		return
	}
	ctx := context.WithoutCancel(r.Context()) // a closed tab must not cut it short
	access, err := v.Machines.Access()
	if err != nil {
		fail(w, http.StatusBadGateway, err.Error())
		return
	}
	for _, a := range access[name] {
		note, err := v.Machines.Revoke(ctx, name, a.Machine)
		if err != nil {
			note = err.Error()
		}
		if note != "" {
			fail(w, http.StatusConflict, "Nothing was deleted, because the project's key for "+a.Machine+" is still there. "+note+" Or forget that machine in the project's details.")
			return
		}
	}
	var notes []string
	for _, t := range v.Machines.Tabs(name) {
		note, err := v.Machines.Close(ctx, name, t.ID)
		if err != nil {
			note = err.Error()
		}
		if note != "" {
			notes = append(notes, note)
		}
	}
	if err := v.Boxes.Remove(ctx, name, v.Away); err != nil {
		fail(w, http.StatusBadGateway, err.Error())
		return
	}
	if err := v.Store.Remove(name, v.Away); err != nil {
		fail(w, http.StatusBadGateway, err.Error())
		return
	}
	v.mu.Lock()
	v.deleted = append(v.deleted, name)
	v.made = slices.DeleteFunc(v.made, named(name))
	if v.last != nil {
		v.last.drop(name)
	}
	v.mu.Unlock()
	send(w, http.StatusOK, map[string]string{"note": strings.Join(notes, " ")})
}

func (v *server) environments(w http.ResponseWriter, r *http.Request) {
	all, err := v.Boxes.Environments(r.Context())
	if err != nil {
		fail(w, http.StatusBadGateway, err.Error())
		return
	}
	send(w, http.StatusOK, all)
}

// discard removes a project's environment, and leaves the project as it is.
func (v *server) discard(w http.ResponseWriter, r *http.Request) {
	var in struct{ Keep bool } // the conversations
	if !read(w, r, &in) {
		return
	}
	name := r.PathValue("name")
	if j, ok := v.Deployer.Job(name); ok && !j.Ended { // its tests run in there
		fail(w, http.StatusConflict, "it is being deployed right now. Wait until that has ended")
		return
	}
	if err := v.Boxes.Discard(context.WithoutCancel(r.Context()), name, in.Keep, v.Away); err != nil {
		fail(w, http.StatusBadGateway, err.Error())
		return
	}
	send(w, http.StatusOK, struct{}{})
}

func named(name string) func(scan.Entry) bool {
	return func(e scan.Entry) bool { return e.Project.Name == name }
}

func (l *list) drop(name string) { l.Entries = slices.DeleteFunc(l.Entries, named(name)) }
