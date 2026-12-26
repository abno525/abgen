package web

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os/exec"
	"slices"
	"strconv"
	"time"

	"github.com/abno525/abgen/internal/box"
	"github.com/abno525/abgen/internal/catalog"
	"github.com/abno525/abgen/internal/machines"
	"github.com/abno525/abgen/internal/scan"
	"github.com/creack/pty"
	"github.com/gorilla/websocket"
)

// Boxes opens projects, each in a container of its own.
type Boxes interface {
	Begin(name, first string) error
	Open(ctx context.Context, name string, port int) error
	Stop(ctx context.Context, name string) error
	List(ctx context.Context) ([]box.State, error)
	New(ctx context.Context, name, kind string) (tab string, err error)
	Close(ctx context.Context, name, tab string) error
	Attach(ctx context.Context, name, tab string) (*exec.Cmd, error)
	Paste(name string, picture []byte) (path string, err error)
	Repos(name string) error
	Making() box.Making
	MayRemove(name string) error
	Remove(ctx context.Context, name string, away func(path string) error) error
	Environments(ctx context.Context) ([]box.Environment, error)
	Discard(ctx context.Context, name string, keep bool, away func(path string) error) error
}

// Notes tells the owner on the desktop what the agents need.
type Notes interface {
	Looks(project string)
	On() bool
	Turn(on bool) error
}

func (v *server) notes(w http.ResponseWriter, _ *http.Request) {
	send(w, http.StatusOK, map[string]bool{"on": v.Notes.On()})
}

func (v *server) turn(w http.ResponseWriter, r *http.Request) {
	var in struct{ On bool }
	if !read(w, r, &in) {
		return
	}
	if err := v.Notes.Turn(in.On); err != nil {
		fail(w, http.StatusBadGateway, err.Error())
		return
	}
	v.notes(w, r)
}

func (v *server) work(w http.ResponseWriter, r *http.Request) {
	if n := r.URL.Query().Get("look"); n != "" { // the page is in front, with this project
		v.Notes.Looks(n)
	}
	open, err := v.list(r.Context())
	if err != nil {
		fail(w, http.StatusBadGateway, err.Error())
		return
	}
	for i := range open {
		s := &open[i]
		s.Tabs = append(s.Tabs, v.Machines.Tabs(s.Name)...)
		s.Agent = box.Summary(s.Tabs)
	}
	send(w, http.StatusOK, open)
}

// list asks which projects are open, and lets the browser see their previews.
func (v *server) list(ctx context.Context) ([]box.State, error) {
	open, err := v.Boxes.List(ctx)
	if err != nil {
		return nil, err
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	clear(v.opened)
	for _, s := range open {
		v.opened[s.Port] = s.Gate
	}
	return open, nil
}

func (v *server) isOpen(port int) (gate int, open bool) {
	v.mu.Lock()
	defer v.mu.Unlock()
	gate, open = v.opened[port]
	return gate, open
}

func (v *server) open(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	if !v.exists(name) {
		fail(w, http.StatusNotFound, "there is no such project")
		return
	}
	port, err := v.port(name)
	if err != nil {
		fail(w, http.StatusConflict, err.Error())
		return
	}
	// The first time takes minutes: a closed tab must not cut it short.
	if err := v.Boxes.Open(context.WithoutCancel(r.Context()), name, port); err != nil {
		fail(w, http.StatusBadGateway, err.Error())
		return
	}
	if _, err := v.list(context.WithoutCancel(r.Context())); err != nil { // it is open all the same
		v.mu.Lock()
		v.opened[port] = 0
		v.mu.Unlock()
	}
	send(w, http.StatusOK, box.State{Name: name, Port: port, URL: box.Address(name, port)})
}

func (v *server) stop(w http.ResponseWriter, r *http.Request) {
	if err := v.Boxes.Stop(context.WithoutCancel(r.Context()), r.PathValue("name")); err != nil {
		fail(w, http.StatusBadGateway, err.Error())
		return
	}
	send(w, http.StatusOK, struct{}{})
}

func (v *server) newTab(w http.ResponseWriter, r *http.Request) {
	var in struct{ Kind, Machine string }
	if !read(w, r, &in) {
		return
	}
	var id string
	var err error
	if in.Machine != "" {
		id, err = v.Machines.New(r.PathValue("name"), in.Machine, in.Kind)
	} else {
		id, err = v.Boxes.New(r.Context(), r.PathValue("name"), in.Kind)
	}
	if err != nil {
		fail(w, http.StatusConflict, err.Error())
		return
	}
	send(w, http.StatusOK, map[string]string{"id": id})
}

func (v *server) closeTab(w http.ResponseWriter, r *http.Request) {
	ctx, name, tab := context.WithoutCancel(r.Context()), r.PathValue("name"), r.PathValue("tab")
	if machines.Is(tab) {
		note, err := v.Machines.Close(ctx, name, tab)
		done(w, note, err)
		return
	}
	done(w, "", v.Boxes.Close(ctx, name, tab))
}

// paste takes a picture from the clipboard, which no agent can see from inside.
func (v *server) paste(w http.ResponseWriter, r *http.Request) {
	const mb = 20
	var in struct {
		Tab  string
		Data []byte
	}
	err := json.NewDecoder(http.MaxBytesReader(w, r.Body, mb<<20*4/3+100)).Decode(&in)
	var big *http.MaxBytesError
	if errors.As(err, &big) {
		err = fmt.Errorf("a picture can have at most %d MB", mb)
	}
	if err != nil {
		fail(w, http.StatusBadRequest, err.Error())
		return
	}
	var path string
	if name := r.PathValue("name"); machines.Is(in.Tab) {
		path, err = v.Machines.Paste(r.Context(), name, in.Tab, in.Data)
	} else {
		path, err = v.Boxes.Paste(name, in.Data)
	}
	if err != nil {
		fail(w, http.StatusConflict, err.Error())
		return
	}
	send(w, http.StatusOK, map[string]string{"path": path})
}

// exists: the last look at the projects saw a folder with this name.
func (v *server) exists(name string) bool {
	v.mu.Lock()
	scanned := v.last != nil
	v.mu.Unlock()
	if !scanned {
		v.reply(discard{}, false)
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	return slices.ContainsFunc(v.last.Entries, func(e scan.Entry) bool { return e.Project.Name == name && e.State.Exists })
}

// port returns the project's preview port. The first time, it picks a free one
// and keeps it in the catalog.
func (v *server) port(name string) (int, error) {
	v.ports.Lock()
	defer v.ports.Unlock()
	all, err := v.Store.List()
	if err != nil {
		return 0, err
	}
	used := map[int]bool{}
	for _, p := range all {
		used[p.Port] = true
	}
	p, err := v.Store.Edit(name, func(p *catalog.Project) error {
		if p.Status == "" { // a new folder
			p.Status, p.Kind = "active", "tool"
		}
		for port := 7500; p.Port == 0; port++ {
			if port > 7999 {
				return errors.New("all preview ports from 7500 to 7999 are taken")
			}
			if used[port] {
				continue
			}
			if l, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", port)); err == nil {
				l.Close()
				p.Port = port
			}
		}
		return nil
	})
	return p.Port, err
}

// ping finds out that a browser is gone without a word: a PC that slept.
const ping = 20 * time.Second

// terminal connects the page with a tab of an open project. Bytes go both ways
// in binary messages. In text messages, the page tells its size, and the server
// why the terminal ended if the page shouldn't come back by itself.
func (v *server) terminal(w http.ResponseWriter, r *http.Request) {
	conn, err := v.upgrader.Upgrade(w, r, nil) // refuses other origins
	if err != nil {
		return
	}
	defer conn.Close()
	name, tab := r.PathValue("name"), r.PathValue("tab")
	var cmd *exec.Cmd
	if machines.Is(tab) {
		cmd, err = v.Machines.Attach(name, tab)
	} else {
		cmd, err = v.Boxes.Attach(r.Context(), name, tab)
	}
	var no box.NoKey
	switch {
	case errors.As(err, &no):
		bye(conn, "This tab needs a key for DeepSeek. Open \"Settings\" at the top right, and choose \"Add key…\" beside DeepSeek.")
		return
	case err != nil:
		bye(conn, err.Error())
		return
	}
	show(conn, r, cmd, func(err error) string {
		if machines.Is(tab) {
			return v.Machines.Ended(name, tab, cmd.ProcessState.ExitCode())
		} else if err == nil {
			return "This tab was opened in another window, or its program has ended."
		}
		return ""
	})
}

// bye tells the page why the terminal ended, if it shouldn't come back by itself.
func bye(conn *websocket.Conn, why string) {
	conn.SetWriteDeadline(time.Now().Add(5 * time.Second))
	if why != "" {
		conn.WriteJSON(map[string]string{"end": why})
	}
	conn.WriteMessage(websocket.CloseMessage, websocket.FormatCloseMessage(websocket.CloseNormalClosure, ""))
}

// show runs a program on a terminal that the page shows, until it ends or the
// page is gone. Then why says what the page is told.
func show(conn *websocket.Conn, r *http.Request, cmd *exec.Cmd, why func(err error) string) {
	q := r.URL.Query()
	cols, _ := strconv.Atoi(q.Get("cols"))
	rows, _ := strconv.Atoi(q.Get("rows"))
	tty, err := pty.StartWithSize(cmd, size(cols, rows))
	if err != nil {
		bye(conn, err.Error())
		return
	}
	defer tty.Close()

	conn.SetReadLimit(1 << 20)
	alive := func(string) error { return conn.SetReadDeadline(time.Now().Add(ping * 5 / 2)) }
	alive("")
	conn.SetPongHandler(alive)
	gone := make(chan struct{})
	go func() { // from the page to the program
		defer close(gone)
		defer cmd.Process.Kill() // only this view of it: tmux keeps the program
		for {
			kind, b, err := conn.ReadMessage()
			if err != nil {
				return
			}
			var s struct{ Cols, Rows int }
			if kind == websocket.BinaryMessage {
				tty.Write(b)
			} else if json.Unmarshal(b, &s) == nil {
				pty.Setsize(tty, size(s.Cols, s.Rows))
			}
		}
	}()
	go func() {
		t := time.NewTicker(ping)
		defer t.Stop()
		for {
			select {
			case <-gone:
				return
			case <-t.C:
				conn.WriteControl(websocket.PingMessage, nil, time.Now().Add(ping))
			}
		}
	}()
	io.Copy(binary{conn}, tty) // until the program ends or the page is gone
	cmd.Process.Kill()
	bye(conn, why(cmd.Wait()))
	conn.Close()
	<-gone
}

func size(cols, rows int) *pty.Winsize {
	in := func(n int) uint16 { return uint16(max(10, min(500, n))) }
	return &pty.Winsize{Cols: in(cols), Rows: in(rows)}
}

type binary struct{ conn *websocket.Conn }

func (b binary) Write(p []byte) (int, error) {
	b.conn.SetWriteDeadline(time.Now().Add(30 * time.Second))
	return len(p), b.conn.WriteMessage(websocket.BinaryMessage, p)
}
