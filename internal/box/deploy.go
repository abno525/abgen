package box

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/abno525/abgen/image"
)

// Settings is what wrangler reads in a project.
type Settings struct {
	Name    string   // of the Worker
	Account string   // if the project says which
	Build   string   // a command that wrangler would run itself
	Hosts   []string // its addresses
	Routes  []string // patterns of paths below addresses that exist already
	Dev     bool     // it gets an address below workers.dev
	Leaks   []string // files that would go online and mustn't

	line, env string // as settings.mjs wrote them, and for which environment
}

// Upload is one deployment.
type Upload struct {
	Settings Settings // nothing is uploaded if they aren't the same any more
	Token    string
	Account  string
	Message  string   // what it is, for Cloudflare's list
	Options  []string // of the project, for wrangler
	API      string   // Cloudflare's address
	Strict   bool     // stop if the Worker was changed in the dashboard
}

// ErrDiffers: the Worker was changed at Cloudflare, and that would be lost.
var ErrDiffers = errors.New("the Worker was changed at Cloudflare, and deploying would undo that")

// ErrMoved: the settings changed after the owner saw them.
var ErrMoved = errors.New("the project's settings changed just before the upload")

const report = "abgen-report "

// Settings reads the project's settings for wrangler. env is one of its environments.
func (b *Boxes) Settings(ctx context.Context, name, env string) (Settings, error) {
	var s struct {
		Settings
		Error string
	}
	out, err := b.apart(ctx, name, "settings", nil, io.Discard, []string{"--network=none"}, "node", "/opt/deploy/settings.mjs", env)
	if err != nil {
		return s.Settings, err
	}
	_, found, _ := strings.Cut("\n"+out, "\n"+report)
	if err := json.Unmarshal([]byte(found), &s); err != nil {
		return s.Settings, errors.New("wrangler can't read the project's settings")
	}
	if s.Error != "" {
		return s.Settings, fmt.Errorf("the project's settings for wrangler have a mistake: %s", s.Error)
	}
	line, _, _ := strings.Cut(found, "\n")
	s.line, s.env = report+line, env
	return s.Settings, nil
}

// Upload puts the project online as it is now, and returns the new version. What
// wrangler says goes to out.
func (b *Boxes) Upload(ctx context.Context, name string, u Upload, out io.Writer) (version string, err error) {
	netif, err := online()
	if err != nil {
		return "", err
	}
	at, pass, end, err := wicket(u.API, u.Token)
	if err != nil {
		return "", err
	}
	defer end()
	port, _, _ := strings.Cut(strings.TrimPrefix(at, "http://127.0.0.1:"), "/")
	network := "--network=pasta:--map-guest-addr,none,--outbound-if4," + netif + ",--ipv4-only,-T," + port // the only one of the PC's
	cmd := []string{"sh", "/opt/deploy/upload", u.Settings.line, u.Settings.env, u.Message}
	if u.Strict {
		cmd = append(cmd, "--strict")
	}
	var said tail
	got, err := b.apart(ctx, name, "upload", []byte(pass+"\n"), io.MultiWriter(out, &said), []string{
		network, "--env=CLOUDFLARE_API_BASE_URL=" + at, "--env=CLOUDFLARE_ACCOUNT_ID=" + u.Account,
	}, append(cmd, u.Options...)...)
	switch {
	case err == nil:
	case strings.Contains(said.String(), "abgen: the settings changed"):
		return "", ErrMoved
	case u.Strict && strings.Contains(said.String(), "remove the `--strict` flag"):
		return "", ErrDiffers
	case ctx.Err() == nil:
		return "", mistake(said.String(), err)
	default:
		return "", err
	}
	var r struct {
		Version string `json:"version_id"`
	}
	if json.Unmarshal([]byte(got), &r); r.Version == "" {
		return "", errors.New("wrangler ended without saying that it uploaded anything")
	}
	return r.Version, nil
}

var (
	colours = regexp.MustCompile("\x1b\\[[0-9;]*m")
	wrong   = regexp.MustCompile(`(?m)^.*\bERROR\]?:? *(.+)$`)
)

// mistake finds what wrangler names as the error. Its last lines are about other
// things.
func mistake(said string, err error) error {
	if m := wrong.FindStringSubmatch(colours.ReplaceAllString(said, "")); m != nil {
		return errors.New(strings.TrimRight(strings.TrimSpace(m[1]), "."))
	}
	return err
}

// apart runs a command in a short-lived container that has nothing but the
// project, in a copy that is thrown away, and wrangler.
func (b *Boxes) apart(ctx context.Context, name, what string, stdin []byte, errs io.Writer, more []string, command ...string) (string, error) {
	if err := b.folder(name); err != nil {
		return "", err
	}
	b.shared.Lock()
	err := b.build(ctx, image.Deploy)
	b.shared.Unlock()
	if err != nil {
		return "", err
	}
	project := filepath.Join(b.Root, name)
	args := append([]string{"run", "--rm", "--replace", "--init", "--interactive", "--security-opt=label=disable", "--name=abgen." + what + strings.TrimPrefix(container(name), "abgen"), "--hostname=abgen",
		"--userns=keep-id", "--cap-drop=all", "--security-opt=no-new-privileges", "--pids-limit=512", "--no-hosts",
		"--tmpfs=/tmp:rw,mode=1777", "--env=HOME=/tmp", "--env=NO_COLOR=1", "--env=FORCE_COLOR=0",
		"--env=WRANGLER_SEND_METRICS=false", "--env=WRANGLER_SEND_ERROR_REPORTS=false", "--env=WRANGLER_HIDE_BANNER=true",
		"--volume=" + project + ":" + project + ":O", "--workdir=" + project}, more...)
	cmd := exec.CommandContext(ctx, "podman", append(append(args, image.Deploy.Tag()), command...)...)
	cmd.Cancel = func() error { // podman's end alone would leave the container at work
		exec.Command("podman", "kill", "abgen."+what+strings.TrimPrefix(container(name), "abgen")).Run()
		return cmd.Process.Kill()
	}
	var out bytes.Buffer
	var said tail
	cmd.Stdin, cmd.Stdout, cmd.Stderr, cmd.WaitDelay = bytes.NewReader(stdin), &out, io.MultiWriter(errs, &said), time.Second
	if err := cmd.Run(); err != nil {
		return "", ended(ctx, err, said.String())
	}
	return out.String(), nil
}

// ended says why a program stopped, with the last line of what it said.
func ended(ctx context.Context, err error, said string) error {
	if ctx.Err() != nil {
		return context.Cause(ctx)
	}
	lines := strings.Split(strings.TrimSpace(said), "\n")
	return errors.New(cmp.Or(strings.TrimSpace(lines[len(lines)-1]), err.Error()))
}

// inside runs a script and all that it starts in a group of its own. When the
// PC closes its end, the group is stopped: that is the only way to reach it,
// since podman leaves a program running when nobody listens any more.
const inside = `exec 3<&0
setsid sh -c "$1" 2>&1 </dev/null 3<&- &
pid=$!
{ cat <&3; kill -s TERM -- -$pid; sleep 2; kill -s KILL -- -$pid; } >/dev/null 2>&1 &
wait $pid`

// Failed is the exit code of a script that ran and failed.
type Failed int

func (f Failed) Error() string { return fmt.Sprintf("it ended with code %d", int(f)) }

// Run runs a script in the project's container, where it is as free as the
// agents are. A project that isn't open gets one just for this. What the script
// says goes to out.
func (b *Boxes) Run(ctx context.Context, name, script string, out io.Writer) error {
	args, in := []string{"exec", "--workdir=" + filepath.Join(b.Root, name)}, container(name)
	if !b.running(ctx, name) {
		if err := b.folder(name); err != nil {
			return err
		}
		unlock := b.lock(name)
		netif, memory, err := b.prepare(ctx, name)
		unlock()
		if ctx.Err() != nil {
			return context.Cause(ctx)
		} else if err != nil {
			return err
		}
		args, in = b.args(name, netif, memory), image.Main.Tag()
	}
	cmd := exec.CommandContext(ctx, "podman", append(args, "--interactive", "--env=CI=1", "--env=NO_COLOR=1", "--env=FORCE_COLOR=0", in,
		"sh", "-c", inside, "sh", `PATH="$PWD/node_modules/.bin:$PATH"; export PATH; `+script)...)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return err
	}
	cmd.Stdout, cmd.Stderr, cmd.Cancel, cmd.WaitDelay = out, out, stdin.Close, 5*time.Second
	err = cmd.Run()
	var exit *exec.ExitError
	switch {
	case ctx.Err() != nil:
		return context.Cause(ctx)
	case errors.As(err, &exit):
		return Failed(exit.ExitCode())
	}
	return err
}

// tail keeps the end of what is written to it.
type tail struct{ b []byte }

func (t *tail) Write(p []byte) (int, error) {
	const most = 16 << 10
	t.b = append(t.b, p...)
	if len(t.b) > most {
		t.b = append([]byte(nil), t.b[len(t.b)-most:]...)
	}
	return len(p), nil
}

func (t *tail) String() string { return string(t.b) }
