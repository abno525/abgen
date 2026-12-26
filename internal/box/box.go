// Package box runs one container per open project. An agent inside can do what
// it wants with its project, and reaches nothing else on the PC.
package box

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/abno525/abgen/image"
	"github.com/abno525/abgen/internal/catalog"
	"github.com/abno525/abgen/internal/github"
	"github.com/abno525/abgen/internal/hindsight"
	"github.com/abno525/abgen/internal/relay"
)

// Boxes knows where things are on the PC.
type Boxes struct {
	Root    string // the folder with the projects
	Data    string // tools, caches and the projects' home folders
	Keys    string // deepseek-key, and claude-token if there is one
	Catalog string // read-only, also for the project that it is part of
	Home    string // the owner's home folder. Inside, a project's own is in its place.

	// GitHub says which private repos there a project's agents may read: see
	// catalog.Project. Without it, none.
	GitHub func(project string) string

	locks  sync.Map   // by project: it is opened or stopped, not both at once
	shared sync.Mutex // the image and the tools belong to all
	making making
	busy   atomic.Int32
	know   sync.Once
	mind   hindsight.Memory
	hub    github.Hub
	ways   relay.Relays // from the open projects to those two
}

// State is an open project.
type State struct {
	Name  string `json:"name"`
	Port  int    `json:"port"`
	URL   string `json:"url"`             // the preview, for a browser tab of its own
	Agent string `json:"agent,omitempty"` // what Summary says about its tabs
	Up    bool   `json:"up"`              // the preview answers
	Tabs  []Tab  `json:"tabs"`
	Old   bool   `json:"old,omitempty"` // opened before abgen's image changed
	Gate  int    `json:"-"`             // the way to its other ports: see Through. An old one may have none.
}

var hostname = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)

// Address is where the owner can open a project's preview. Each has a host name of
// its own, because cookies of 127.0.0.1 go to every port.
func Address(name string, port int) string {
	host := strings.ToLower(name)
	if !hostname.MatchString(host) {
		host = "preview"
	}
	return fmt.Sprintf("http://%s.localhost:%d/", host, port)
}

// container turns a project's name into one that podman takes. No two names
// become the same.
func container(name string) string {
	var b strings.Builder
	b.WriteString("abgen-")
	for _, c := range []byte(name) {
		if c == '-' || c == '_' || c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' {
			b.WriteByte(c)
		} else {
			fmt.Fprintf(&b, ".%02x", c)
		}
	}
	return b.String()
}

// online returns the network interface that leads to the internet.
func online() (string, error) {
	table, err := os.ReadFile("/proc/net/route")
	if err != nil {
		return "", err
	}
	return outside(string(table))
}

// outside finds the network interface that leads to the internet, in the
// kernel's table of routes.
func outside(table string) (string, error) {
	best, metric := "", 1<<62
	for l := range strings.Lines(table) {
		f := strings.Fields(l)
		if len(f) < 8 || f[1] != "00000000" || f[7] != "00000000" {
			continue
		}
		if m, err := strconv.Atoi(f[6]); err == nil && m < metric {
			best, metric = f[0], m
		}
	}
	if best == "" {
		return "", errors.New("the PC isn't connected to a network, and the agents need one")
	}
	return best, nil
}

// runArgs are for the container of an open project. way is the port of its relay,
// or 0, and mind says whether that leads to a memory.
func (b *Boxes) runArgs(name string, port, way int, mind bool, netif string, memory bool) []string {
	p := strconv.Itoa(port)
	if way != 0 {
		netif += ",-T," + strconv.Itoa(way) // the only port of the PC that it reaches
	}
	args := append(b.args(name, netif, memory), "--detach", "--replace", "--name="+container(name), "--label=abgen="+name, "--label=abgen.port="+p,
		"--publish=127.0.0.1:"+p+":"+p, "--publish=127.0.0.1::"+strconv.Itoa(gatePort), "--env=PORT="+p, "--env=ABGEN_URL="+Address(name, port))
	if way != 0 {
		args = append(args, "--label=abgen.way="+strconv.Itoa(way))
	}
	if mind {
		args = append(args, "--env=HINDSIGHT_CONFIG="+filepath.Join(b.Home, mindFile))
	}
	return append(append(args, image.Main.Tag()), keep...)
}

// args are for any container that a project's code runs in.
func (b *Boxes) args(name, netif string, memory bool) []string {
	project := filepath.Join(b.Root, name)
	args := []string{"run", "--rm", "--init", "--hostname=abgen",
		"--userns=keep-id", "--cap-drop=all", "--security-opt=no-new-privileges", "--pids-limit=2048", "--oom-score-adj=600",
		// SELinux would keep it out of the project, unless all its files got another label.
		"--security-opt=label=disable",
		// Without a way back to the PC: not by its own address, nor by those it has
		// for other containers and VMs (what goes out must leave through netif), nor
		// by name. A server inside that only listens on 127.0.0.1 still has a preview.
		"--no-hosts", "--network=pasta:--map-guest-addr,none,--outbound-if4," + netif + ",--ipv4-only,--host-lo-to-ns-lo",
		"--tz=local", "--env=COLORTERM=truecolor", "--env=HOME=" + b.Home,
		"--passwd-entry=$USERNAME:*:$UID:$GID:$NAME:" + b.Home + ":/bin/sh", // ssh doesn't ask HOME
		"--volume=" + filepath.Join(b.Data, "homes", name) + ":" + b.Home,
		"--volume=" + filepath.Join(b.Data, "tools") + ":/opt/abgen:ro",
		"--volume=" + b.cache(name) + ":/cache",
		"--volume=" + project + ":" + project, "--workdir=" + project,
	}
	if in, err := filepath.Rel(project, b.Catalog); b.Catalog != "" && err == nil && filepath.IsLocal(in) {
		args = append(args, "--volume="+b.Catalog+":"+b.Catalog+":ro")
	}
	if memory {
		args = append(args, "--memory=4g")
	}
	return args
}

// Open starts the project's container, unless it runs already. The first time
// after a change to the image, that takes a few minutes.
func (b *Boxes) Open(ctx context.Context, name string, port int) error {
	if err := b.folder(name); err != nil {
		return err
	}
	defer b.lock(name)()
	if b.running(ctx, name) {
		return nil
	}
	l, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", port))
	if err != nil {
		return fmt.Errorf("the preview's port %d is used by another program. Stop that one, or change the port in the project's catalog file", port)
	}
	l.Close()
	netif, memory, err := b.prepare(ctx, name)
	if err != nil {
		return err
	}
	way, mind := b.lead(name)
	if _, err = podman(ctx, nil, b.runArgs(name, port, way, mind, netif, memory)...); err != nil {
		b.ways.Close(name)
	}
	return err
}

// prepare makes what a project's container needs, and says how it gets online and
// whether its memory can be limited.
func (b *Boxes) prepare(ctx context.Context, name string) (netif string, memory bool, err error) {
	if err := b.common(ctx); err != nil {
		return "", false, err
	}
	if err := errors.Join(b.prepareHome(name), os.MkdirAll(b.cache(name), 0o755)); err != nil {
		return "", false, err
	}
	limits, _ := podman(ctx, nil, "info", "--format={{.Host.CgroupControllers}}")
	netif, err = online()
	return netif, strings.Contains(limits, "memory"), err
}

// Busy: a project is being opened, stopped or deleted right now.
func (b *Boxes) Busy() bool { return b.busy.Load() > 0 }

// folder checks that a container can have the project's folder.
func (b *Boxes) folder(name string) error {
	if !catalog.ValidName(name) || strings.Contains(name, ":") {
		return fmt.Errorf("%q can't be opened: podman doesn't take a name with a colon or a slash", name)
	}
	if fi, err := os.Lstat(filepath.Join(b.Root, name)); err != nil || !fi.IsDir() {
		return fmt.Errorf("there is no folder %s in %s", name, b.Root)
	}
	return nil
}

// lock takes a project's lock and returns what gives it back.
func (b *Boxes) lock(name string) func() {
	l, _ := b.locks.LoadOrStore(name, new(sync.Mutex))
	b.busy.Add(1)
	l.(*sync.Mutex).Lock()
	return func() { l.(*sync.Mutex).Unlock(); b.busy.Add(-1) }
}

// common prepares what all containers share.
func (b *Boxes) common(ctx context.Context) error {
	b.shared.Lock()
	defer b.shared.Unlock()
	if err := b.syncTools(); err != nil { // first, because it says soon what is missing
		return err
	}
	return b.build(ctx, image.Main)
}

// cache is where a project's downloads are. No other project uses them: a program
// or a setting in there would run or count in all of them.
func (b *Boxes) cache(name string) string { return filepath.Join(b.Data, "caches", name) }

// dropCache deletes a project's downloads. Go makes the folders of its own
// read-only.
func (b *Boxes) dropCache(name string) error {
	dir := b.cache(name)
	filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if d != nil && d.IsDir() {
			os.Chmod(p, 0o700)
		}
		return nil
	})
	return os.RemoveAll(dir)
}

func (b *Boxes) running(ctx context.Context, name string) bool {
	out, err := podman(ctx, nil, "container", "inspect", "--format={{.State.Running}}", container(name))
	return err == nil && out == "true"
}

// Making is an image that is being made: how far it is.
type Making struct {
	Step int `json:"step"`
	Of   int `json:"of"` // 0: none is being made
}

// making reads that from what podman says.
type making struct {
	mu   sync.Mutex
	now  Making
	line []byte
}

var step = regexp.MustCompile(`^(?:\[\d+/\d+\] )?STEP (\d+)/(\d+):`)

func (m *making) Write(p []byte) (int, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, c := range p {
		if c != '\n' {
			if len(m.line) < 100 {
				m.line = append(m.line, c)
			}
			continue
		}
		if at := step.FindSubmatch(m.line); at != nil {
			m.now.Step, _ = strconv.Atoi(string(at[1]))
			m.now.Of, _ = strconv.Atoi(string(at[2]))
		}
		m.line = m.line[:0]
	}
	return len(p), nil
}

func (m *making) set(now Making) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.now, m.line = now, nil
}

// Making says how far the image is that somebody waits for.
func (b *Boxes) Making() Making {
	b.making.mu.Lock()
	defer b.making.mu.Unlock()
	return b.making.now
}

// build makes an image if its files changed, and removes the one before.
func (b *Boxes) build(ctx context.Context, i image.Image) error {
	if _, err := podman(ctx, nil, "image", "exists", i.Tag()); err == nil {
		return nil
	}
	dir, err := os.MkdirTemp("", "abgen-image-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	if err := os.CopyFS(dir, i.Files); err != nil {
		return err
	}
	b.making.set(Making{1, 1}) // until podman says it
	defer b.making.set(Making{})
	if _, err := podmanTo(ctx, &b.making, nil, "build", "--tag="+i.Tag(), dir); err != nil {
		return fmt.Errorf("the container image can't be built: %w", err)
	}
	old, _ := podman(ctx, nil, "images", "--filter=reference="+i.Repo, "--format={{.Repository}}:{{.Tag}}")
	for t := range strings.FieldsSeq(old) {
		if t != i.Tag() && strings.HasPrefix(t, i.Repo+":") {
			podman(ctx, nil, "rmi", t) // fails while a container uses it, which is right
		}
	}
	return nil
}

// Stop ends the project's container and all that runs in it. Its files stay.
func (b *Boxes) Stop(ctx context.Context, name string) error {
	defer b.lock(name)()
	return b.stop(ctx, name)
}

func (b *Boxes) stop(ctx context.Context, name string) error {
	b.ways.Close(name)
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	_, err := podman(ctx, nil, "stop", "--ignore", "--time=3", container(name))
	if errors.Is(err, exec.ErrNotFound) {
		return nil // then nothing runs
	}
	return err
}

// MayRemove says why a project has to stay, if it has to.
func (b *Boxes) MayRemove(name string) error {
	if !catalog.ValidName(name) {
		return fmt.Errorf("%q can't be a project name", name)
	}
	if in, err := filepath.Rel(filepath.Join(b.Root, name), b.Catalog); b.Catalog != "" && err == nil && filepath.IsLocal(in) {
		return fmt.Errorf("%s can't be deleted here, because the list of all your projects is in its folder", name)
	}
	return nil
}

// Remove ends the project's container, and lets away move the project's folder
// and its home, which has the conversations, to where the owner can get them
// back. If the folder can't be moved, neither is its home. Claude's login isn't
// kept, and neither are the downloads.
func (b *Boxes) Remove(ctx context.Context, name string, away func(path string) error) error {
	if err := b.MayRemove(name); err != nil {
		return err
	}
	defer b.lock(name)()
	if err := b.stop(ctx, name); err != nil {
		return err
	}
	home := filepath.Join(b.Data, "homes", name)
	if err := logout(home); err != nil {
		return err
	}
	if err := away(filepath.Join(b.Root, name)); err != nil {
		return err
	}
	return errors.Join(away(home), b.dropCache(name))
}

// logout removes the login that Claude Code has in a project's home folder. In a
// folder that nobody looks at any more, it would be good for a long time. The one
// for DeepSeek has none, unless somebody logged in there all the same.
func logout(home string) error {
	root, err := os.OpenRoot(home) // an agent can put links there
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	} else if err != nil {
		return err
	}
	defer root.Close()
	for _, dir := range []string{".claude", deepSeek} {
		if err := root.Remove(dir + "/.credentials.json"); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("Claude's login can't be removed. Open the project and type /logout in its Claude tab first (%w)", err)
		}
	}
	return nil
}

// List returns the open projects, and opens the relays again of those that were
// open before the panel was started.
func (b *Boxes) List(ctx context.Context) ([]State, error) {
	out, err := podman(ctx, nil, "ps", "--filter=label=abgen", "--format=json")
	if errors.Is(err, exec.ErrNotFound) {
		return []State{}, nil // Settings say what is missing
	} else if err != nil {
		return nil, err
	}
	var found []struct {
		Image  string
		Labels map[string]string
		Ports  []struct {
			Host int `json:"host_port"`
			In   int `json:"container_port"`
		}
	}
	if err := json.Unmarshal([]byte(out), &found); err != nil {
		return nil, err
	}
	all := make([]State, len(found))
	var wg sync.WaitGroup
	for i, f := range found {
		port, _ := strconv.Atoi(f.Labels["abgen.port"])
		all[i] = State{Name: f.Labels["abgen"], Port: port, URL: Address(f.Labels["abgen"], port), Old: f.Image != image.Main.Tag()}
		for _, p := range f.Ports {
			if p.In == gatePort {
				all[i].Gate = p.Host
			}
		}
		// The other name is from when a relay led only to the memory. A container can
		// also be one of another panel, with other projects.
		if way, _ := strconv.Atoi(cmp.Or(f.Labels["abgen.way"], f.Labels["abgen.mind"])); way != 0 && b.folder(all[i].Name) == nil {
			b.ways.Open(all[i].Name, way, b.beyond(all[i].Name))
		}
		wg.Go(func() {
			all[i].Tabs, all[i].Up = b.tabs(all[i].Name), answers(ctx, port)
			all[i].Agent = Summary(all[i].Tabs)
		})
	}
	wg.Wait()
	slices.SortFunc(all, func(a, b State) int { return strings.Compare(a.Name, b.Name) })
	return all, nil
}

var probe = &http.Client{
	Timeout:       time.Second,
	Transport:     &http.Transport{DisableKeepAlives: true},
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
}

// answers: something listens on the port. A page may take its time.
func answers(ctx context.Context, port int) bool {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, fmt.Sprintf("http://127.0.0.1:%d/", port), nil)
	if err != nil {
		return false
	}
	res, err := probe.Do(req)
	var slow net.Error
	if errors.As(err, &slow) && slow.Timeout() {
		return ctx.Err() == nil // podman closes the connection at once if nobody is there
	} else if err != nil {
		return false
	}
	res.Body.Close()
	return true
}

// podman runs one command. Its error is what podman said last.
func podman(ctx context.Context, stdin []byte, args ...string) (string, error) {
	return podmanTo(ctx, nil, stdin, args...)
}

// podmanTo also passes on what podman says, while it says it.
func podmanTo(ctx context.Context, to io.Writer, stdin []byte, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "podman", args...)
	cmd.Stdin, cmd.WaitDelay = bytes.NewReader(stdin), time.Second
	var out, errs bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errs
	if to != nil {
		cmd.Stdout = to
	}
	err := cmd.Run()
	if err != nil {
		lines := strings.Split(strings.TrimSpace(errs.String()), "\n")
		err = fmt.Errorf("podman %s: %s (%w)", args[0], lines[len(lines)-1], err)
	}
	return strings.TrimSpace(out.String()), err
}
