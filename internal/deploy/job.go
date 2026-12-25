package deploy

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"net"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/abno525/abgen/internal/box"
	"github.com/abno525/abgen/internal/catalog"
	"github.com/abno525/abgen/internal/scan"
)

const (
	longest = 30 * time.Minute // one step
	sending = 10 * time.Minute // the upload
	again   = 3 * time.Second  // between two looks at a new site
	broken  = 15 * time.Second // that a site may answer with an error at first
	keep    = 64 << 10         // of what the programs say
)

// How a job that ended without success can go on.
const (
	OfferLook      = "look"      // something changed: look at the plan again
	OfferNoTests   = "notests"   // the tests failed: go on without them
	OfferOverwrite = "overwrite" // it was changed at Cloudflare: lose that
)

var errStopped = errors.New("You stopped it. Nothing went online.")

// Order is the owner's yes to a plan.
type Order struct {
	Seen      string `json:"seen"` // the plan's ID
	NoTests   bool   `json:"noTests"`
	Overwrite bool   `json:"overwrite"` // changes that were made at Cloudflare
}

type Step struct {
	Name  string `json:"name"`
	State string `json:"state,omitempty"` // doing, done, failed or skipped
}

// Job is a deployment, under way or the last one.
type Job struct {
	Steps   []Step `json:"steps"`
	Output  string `json:"output,omitempty"`
	Fixed   bool   `json:"fixed,omitempty"` // it can't be stopped any more
	Online  bool   `json:"online,omitempty"`
	Address string `json:"address,omitempty"` // where to look at it
	Host    string `json:"host,omitempty"`
	Ended   bool   `json:"ended,omitempty"`
	Error   string `json:"error,omitempty"`
	Offer   string `json:"offer,omitempty"`
	Note    string `json:"note,omitempty"`
}

type job struct {
	mu   sync.Mutex
	now  Job
	out  []byte
	stop context.CancelCauseFunc
	done chan struct{}
}

func (j *job) change(f func(*Job)) {
	j.mu.Lock()
	defer j.mu.Unlock()
	f(&j.now)
}

// colours and other codes for terminals, which a page only shows as rubbish
var codes = regexp.MustCompile("\x1b\\[[0-?]*[ -/]*[@-~]|\x1b\\][^\x07\x1b]*(\x07|\x1b\\\\)|\x1b[@-Z\\\\-_]")

func (j *job) Write(p []byte) (int, error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	j.out = append(j.out, p...)
	if len(j.out) > 2*keep {
		j.out = slices.Clone(j.out[len(j.out)-keep:])
	}
	return len(p), nil
}

func (j *job) seen() Job {
	j.mu.Lock()
	defer j.mu.Unlock()
	s := j.now
	s.Steps = slices.Clone(s.Steps)
	b := codes.ReplaceAll(j.out, nil)
	if len(b) > keep {
		b = b[len(b)-keep:]
		b = b[bytes.IndexByte(b, '\n')+1:]
	}
	s.Output = strings.ToValidUTF8(strings.ReplaceAll(strings.ReplaceAll(string(b), "\r\n", "\n"), "\r", "\n"), string(utf8.RuneError))
	return s
}

// step marks the one before as done and this one as under way.
func (j *job) step(name string) {
	j.change(func(s *Job) {
		for i := range s.Steps {
			if s.Steps[i].State == "doing" {
				s.Steps[i].State = "done"
			}
			if s.Steps[i].Name == name {
				s.Steps[i].State = "doing"
			}
		}
	})
}

// Job returns a project's deployment that is under way, or its last one.
func (d *Deployer) Job(name string) (Job, bool) {
	d.mu.Lock()
	j := d.jobs[name]
	d.mu.Unlock()
	if j == nil {
		return Job{}, false
	}
	return j.seen(), true
}

// Busy names a project that is being deployed right now, if there is one.
func (d *Deployer) Busy() string {
	d.mu.Lock()
	defer d.mu.Unlock()
	for name, j := range d.jobs {
		if !j.seen().Ended {
			return name
		}
	}
	return ""
}

// Stop ends a deployment that hasn't reached Cloudflare yet.
func (d *Deployer) Stop(name string) error {
	d.mu.Lock()
	j := d.jobs[name]
	d.mu.Unlock()
	if j == nil {
		return nil
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.now.Fixed && !j.now.Ended {
		return errors.New("it is on its way to Cloudflare, and can't be stopped halfway")
	}
	j.stop(errStopped)
	return nil
}

// Start begins a deployment. If one is under way, it goes on instead.
func (d *Deployer) Start(ctx context.Context, name string, o Order) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if j := d.jobs[name]; j != nil && !j.seen().Ended {
		return
	}
	ctx, stop := context.WithCancelCause(ctx)
	j := &job{stop: stop, done: make(chan struct{}), now: Job{Steps: []Step{{Name: "Look once more", State: "doing"}}}}
	if d.jobs == nil {
		d.jobs = map[string]*job{}
	}
	d.jobs[name] = j
	go func() {
		defer close(j.done)
		defer stop(nil)
		err := d.run(ctx, name, o, j)
		if context.Cause(ctx) == errStopped && !j.seen().Online {
			err = errStopped
		}
		j.change(func(s *Job) {
			s.Ended = true
			for i := range s.Steps {
				switch {
				case s.Steps[i].State == "doing" && err != nil:
					s.Steps[i].State = "failed"
				case s.Steps[i].State == "doing":
					s.Steps[i].State = "done"
				}
			}
			if err != nil {
				s.Error = err.Error()
				var o offer
				if errors.As(err, &o) {
					s.Offer = o.what
				}
			}
		})
	}()
}

// offer is an error that the owner can answer with another try.
type offer struct{ what, text string }

func (o offer) Error() string { return o.text }

func (d *Deployer) run(ctx context.Context, name string, o Order, j *job) error {
	p, err := d.Plan(ctx, name)
	if err != nil {
		return err
	}
	if p.ID != o.Seen {
		return offer{OfferLook, "Something has changed since you looked. Look again before it goes online."}
	}
	j.change(func(s *Job) {
		for _, n := range p.Steps {
			state := ""
			if n == tests && o.NoTests {
				state = "skipped"
			}
			s.Steps = append(s.Steps, Step{n, state})
		}
	})
	run := func(step, script string) error {
		j.step(step)
		fmt.Fprintf(j, "$ %s\n", script)
		ctx, cancel := context.WithTimeoutCause(ctx, longest, fmt.Errorf("it took more than %d minutes", int(longest.Minutes())))
		defer cancel()
		return d.Boxes.Run(ctx, name, script, j)
	}
	if p.recipe.Packages != "" {
		if err := run(packages, p.recipe.Packages); err != nil {
			return fmt.Errorf("The packages can't be installed: %w. Nothing went online.", err)
		}
	}
	for _, t := range p.recipe.Tests {
		if o.NoTests {
			break
		}
		if err := run(tests, t); errors.As(err, new(box.Failed)) {
			return offer{OfferNoTests, "The tests failed. Nothing went online."}
		} else if err != nil {
			return fmt.Errorf("The tests can't be run: %w. Nothing went online.", err)
		}
	}
	if p.recipe.Build != "" {
		if err := run(build, p.recipe.Build); err != nil {
			return fmt.Errorf("The build failed: %w. Nothing went online.", err)
		}
	}

	token, account, err := d.Cloud.Key(ctx)
	if err != nil {
		return err
	}
	// Scripts and agents can change the settings, and a build can bring its own.
	s, err := d.settings(ctx, name, p.recipe.Env, account)
	if err != nil {
		return fmt.Errorf("%w. Nothing went online.", err)
	}
	if was := p.settings; s.Name != was.Name || s.Dev != was.Dev || !slices.Equal(s.Hosts, was.Hosts) || !slices.Equal(s.Routes, was.Routes) {
		return offer{OfferLook, fmt.Sprintf("The build changed where it goes: to the Worker %s at %s. Nothing went online.", s.Name, strings.Join(append(s.Hosts, s.Routes...), ", "))}
	}
	// An agent may have worked on during the tests.
	dir := filepath.Join(d.Root, name)
	git, commit := scan.ReadGit(ctx, dir), scan.Head(ctx, dir)
	if commit != p.Commit {
		return offer{OfferLook, fmt.Sprintf("Something new was committed meanwhile: %s. Look again before it goes online.", cmp.Or(commit, "the commit you saw is gone"))}
	}
	if err := j.fix(ctx); err != nil {
		return err
	}
	message, more := []rune(cmp.Or(commit, "From abgen, without a commit")), ""
	if commit != "" && git.Dirty > 0 {
		more = " + changes"
	}
	up, cancel := context.WithTimeoutCause(context.WithoutCancel(ctx), sending, errors.New("there was no end to it"))
	defer cancel()
	fmt.Fprintln(j, "$ wrangler deploy")
	_, err = d.Boxes.Upload(up, name, box.Upload{Settings: s, Token: token, Account: account, Message: string(message[:min(80, len(message))]) + more,
		Options: p.recipe.Options, API: d.Cloud.API(), Strict: !o.Overwrite}, j)
	switch {
	case errors.Is(err, box.ErrDiffers):
		return offer{OfferOverwrite, "Somebody changed this Worker at Cloudflare, and deploying would undo that. Lines with a minus are what is there now. Nothing went online."}
	case errors.Is(err, box.ErrMoved):
		return offer{OfferLook, "The project's settings changed just before the upload. Nothing went online."}
	case err != nil && !strings.Contains(j.seen().Output, "Total Upload:"): // wrangler says that before it sends the program
		return fmt.Errorf("The upload failed: %w. Nothing went online.", err)
	case err != nil:
		return fmt.Errorf("The upload failed: %w. A part of it may be online: look at the output.", err)
	}
	j.change(func(s2 *Job) {
		s2.Online = true
		if len(s.Hosts) > 0 {
			s2.Host = s.Hosts[0]
		} else if s.Dev {
			s2.Host = p.Addresses[len(p.Addresses)-1]
		}
		if s2.Host != "" {
			s2.Address = "https://" + s2.Host + "/"
		}
	})
	note, lost := "", ""
	var dns *net.DNSError
	if p.domain != "" {
		if _, err := d.Lookup(ctx, p.domain); errors.As(err, &dns) && dns.IsNotFound {
			lost = p.domain
		}
	}
	if scan.Head(ctx, dir) != commit {
		note = "Something new was committed during the upload. A part of that may be online, too."
	}
	if _, err := d.Store.Edit(name, func(c *catalog.Project) error { live(c, s, j.seen().Host, lost); return nil }); err != nil {
		note = strings.TrimSpace(note + " The list doesn't know it yet: " + err.Error())
	}
	if j.seen().Host != "" {
		j.step(answer)
		note = strings.TrimSpace(d.wait(ctx, j.seen().Host, p.fresh) + " " + note)
	}
	j.change(func(s *Job) { s.Note = note })
	return nil
}

// fix is the point of no return, unless the owner stopped it just before.
func (j *job) fix(ctx context.Context) error {
	j.step(upload)
	j.mu.Lock()
	defer j.mu.Unlock()
	if ctx.Err() != nil {
		return context.Cause(ctx)
	}
	j.now.Fixed = true
	return nil
}

// live writes down that a project is online, and where. An address that the
// settings don't know stays, because it may be set up at Cloudflare, unless it is
// lost: it leads nowhere.
func live(p *catalog.Project, s box.Settings, host, lost string) {
	p.Status, p.Worker, p.Kind = "live", "", cmp.Or(p.Kind, "site")
	if s.Name != strings.ToLower(p.Name) {
		p.Worker = s.Name
	}
	if len(s.Hosts) > 0 && !slices.Contains(s.Hosts, p.Domain) {
		p.Domain = s.Hosts[0]
	} else if p.Domain == "" || p.Domain == lost && host != "" {
		p.Domain = strings.ToLower(host) // at workers.dev
	}
}

// wait looks until the site answers. It returns what the owner should know. The
// PC isn't asked for a new name before it exists: it would remember that it
// doesn't.
func (d *Deployer) wait(ctx context.Context, host string, fresh bool) string {
	patience, pause := 20*time.Second, d.pause
	if fresh {
		patience = 3 * time.Minute
	}
	if pause == 0 {
		pause = again
	}
	ctx, cancel := context.WithTimeout(ctx, patience)
	defer cancel()
	code, since := 0, time.Time{}
	for {
		if at, err := d.Lookup(ctx, host); err == nil && len(at) > 0 {
			s := d.Site(ctx, "https://"+host+"/")
			if s.Up {
				return ""
			}
			if s.Code != code {
				code, since = s.Code, time.Now()
			}
			if code != 0 && time.Since(since) > min(broken, 5*pause) {
				return fmt.Sprintf("It is online, but answers with the error %d.", code)
			}
		}
		select {
		case <-time.After(pause):
		case <-ctx.Done():
			return "It is uploaded, but " + host + " doesn't answer yet. A new address can take some minutes."
		}
	}
}
