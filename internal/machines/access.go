package machines

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/abno525/abgen/internal/box"
	"github.com/abno525/abgen/internal/catalog"
)

// grant is a project's own key for one machine.
type grant struct {
	Machine string `json:"machine"`
	Alias   string `json:"alias"` // the machine's name inside
	Public  string `json:"public"`
	Where   string `json:"where"`          // the login and address that the name stood for
	Left    bool   `json:"left,omitempty"` // the project has no key any more, but the machine still takes it
}

// Access is what the owner sees of it.
type Access struct {
	Machine string `json:"machine"`
	Left    bool   `json:"left,omitempty"`
}

// Access returns, by project, the machines that its agent may use.
func (m *Machines) Access() (map[string][]Access, error) {
	m.mu.Lock()
	all, err := m.load()
	m.mu.Unlock()
	if err != nil {
		return nil, err
	}
	out := map[string][]Access{}
	for name, p := range all.Projects {
		for _, g := range p.Access {
			out[name] = append(out[name], Access{g.Machine, g.Left})
		}
	}
	return out, nil
}

// set keeps a grant, in place of the one for the same machine.
func (m *Machines) set(name string, g grant) error {
	return m.change(func(all *memory) error {
		p := all.project(name)
		if i := slices.IndexFunc(p.Access, func(x grant) bool { return x.Machine == g.Machine }); i >= 0 {
			p.Access[i] = g
		} else {
			p.Access = append(p.Access, g)
		}
		return nil
	})
}

func (m *Machines) unset(name, machine string) error {
	return m.change(func(all *memory) error {
		p := all.project(name)
		p.Access = slices.DeleteFunc(p.Access, func(x grant) bool { return x.Machine == machine })
		return nil
	})
}

var plain = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9._:-]*$`)

// settings asks ssh what it would do to reach a machine.
func (m *Machines) settings(ctx context.Context, machine string) (map[string]string, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second) // the owner's settings can start programs
	defer cancel()
	cmd, err := m.ssh(ctx, machine, []string{"-G"}, "")
	if err != nil {
		return nil, err
	}
	out, err := cmd.Output()
	if err != nil {
		var code *exec.ExitError
		if errors.As(err, &code) && len(code.Stderr) != 0 {
			err = said{lastLine(string(code.Stderr)), err}
		}
		return nil, fmt.Errorf("ssh doesn't know how to reach %s: %w", machine, err)
	}
	is := map[string]string{}
	for l := range strings.Lines(string(out)) {
		k, v, _ := strings.Cut(strings.TrimSpace(l), " ")
		is[k] = v
	}
	return is, nil
}

// where returns how the PC reaches a machine, for a key that isn't made yet.
func (m *Machines) where(ctx context.Context, machine string) (box.Key, error) {
	is, err := m.settings(ctx, machine)
	if err != nil {
		return box.Key{}, err
	}
	for _, k := range []string{"proxyjump", "proxycommand"} {
		if v := is[k]; v != "" && v != "none" {
			return box.Key{}, fmt.Errorf("%s is reached through something else (%s in ssh's settings), which a project can't do", machine, k)
		}
	}
	alias := machine[strings.IndexByte(machine, '@')+1:]
	alias, _, _ = strings.Cut(alias, ":")
	k := box.Key{Alias: alias, Host: is["hostname"], User: is["user"], Port: is["port"]}
	for _, v := range []string{k.Alias, k.Host, k.User, k.Port} {
		if !plain.MatchString(v) {
			return box.Key{}, fmt.Errorf("%s has %q in ssh's settings, which can't be passed on", machine, v)
		}
	}
	return k, nil
}

// pair makes a key without a passphrase: nobody could type it for an agent.
func (m *Machines) pair(comment string) (private, public string, err error) {
	dir, err := os.MkdirTemp(m.Run, "key-")
	if err != nil {
		return "", "", err
	}
	defer os.RemoveAll(dir)
	file := filepath.Join(dir, "key")
	if out, err := exec.Command("ssh-keygen", "-q", "-t", "ed25519", "-N", "", "-C", comment, "-f", file).CombinedOutput(); err != nil {
		return "", "", fmt.Errorf("no key can be made: %s", lastLine(string(out)))
	}
	a, err := os.ReadFile(file)
	b, err2 := os.ReadFile(file + ".pub")
	return string(a), strings.TrimSpace(string(b)), errors.Join(err, err2)
}

const file = `umask 077
f="$HOME/.ssh/authorized_keys"
f=$(readlink -f "$f" 2>/dev/null || echo "$f")
`

// add puts the key in, on a line of its own, and says how the machine proves
// that it is itself.
const add = file + `mkdir -p "$HOME/.ssh" && touch "$f" || exit 1
[ -z "$(tail -c 1 "$f")" ] || echo >>"$f" || exit 1
printf '%s\n' "$line" >>"$f" || exit 1
cat "$etc"/ssh_host_*_key.pub 2>/dev/null
true`

// remove takes it out. A full disk must not cost the owner their other keys, so
// the new file takes the old one's place only when it is complete. It ends with 3
// if the key isn't there.
const remove = file + `[ -e "$f" ] || exit 3
grep -qF -e "$key" "$f" || exit 3
new="$f.abgen.$$"
trap 'rm -f "$new"' EXIT
cp -p "$f" "$new" || exit 1
grep -vF -e "$key" "$f" >"$new"
[ $? -le 1 ] || exit 1
mv "$new" "$f" || exit 1
! grep -qF -e "$key" "$f"`

var hostKey = regexp.MustCompile(`(?m)^((?:ssh|ecdsa|sk)-[a-z0-9@.-]+ [A-Za-z0-9+/=]+)(?: |$)`)

// Allow gives a project's agent a key of its own for a machine. It counts only
// if it then works from inside the project; otherwise all of it is undone.
func (m *Machines) Allow(ctx context.Context, name, machine string) error {
	if !catalog.ValidName(name) {
		return fmt.Errorf("%q can't be a project name", name)
	}
	m.access.Lock()
	defer m.access.Unlock()
	if !m.Inside.IsOpen(ctx, name) {
		return fmt.Errorf("%s isn't open, so nobody could try whether it works", name)
	}
	k, err := m.where(ctx, machine)
	if err != nil {
		return err
	}
	m.mu.Lock()
	all, err := m.load()
	m.mu.Unlock()
	if err != nil {
		return err
	}
	if p := all.Projects[name]; p != nil {
		for _, g := range p.Access {
			if g.Machine == machine && g.Left {
				return fmt.Errorf("an older key for %s is still on it. Take that back first", machine)
			} else if g.Machine == machine || g.Alias == k.Alias {
				return fmt.Errorf("%s may use %s already", name, g.Machine)
			}
		}
	}
	if err := os.MkdirAll(m.Run, 0o700); err != nil {
		return err
	}
	private, public, err := m.pair("abgen:" + name)
	if err != nil {
		return err
	}
	// Written down before it is done, so that nothing stays there unseen.
	g := grant{Machine: machine, Alias: k.Alias, Public: public, Where: at(k), Left: true}
	if err := m.set(name, g); err != nil {
		return err
	}
	etc := m.etc
	if etc == "" {
		etc = "/etc/ssh"
	}
	out, began, err := m.call(ctx, machine, "etc="+quote(etc)+" line="+quote("restrict,pty "+public)+"\n"+add, nil)
	if err != nil && !began {
		return errors.Join(fmt.Errorf("abgen can't log in to %s by itself (%w). Open a tab on it, log in there, and try again", machine, err), m.unset(name, machine))
	}
	if err == nil {
		for _, h := range hostKey.FindAllStringSubmatch(out, -1) {
			k.HostKeys = append(k.HostKeys, h[1])
		}
		k.Private = private
		err = m.try(ctx, name, machine, k)
	}
	if err != nil {
		if note, err2 := m.takeBack(context.WithoutCancel(ctx), name, g); note != "" || err2 != nil {
			return errors.Join(fmt.Errorf("it doesn't work: %w. %s", err, note), err2)
		}
		return fmt.Errorf("it doesn't work, so it was undone: %w", err)
	}
	g.Left = false
	return m.set(name, g)
}

func at(k box.Key) string { return k.User + "@" + k.Host + ":" + k.Port }

// try gives the key and uses it from inside. A name that only the PC knows
// doesn't lead anywhere there, so then its address is used.
func (m *Machines) try(ctx context.Context, name, machine string, k box.Key) (err error) {
	for _, host := range append([]string{k.Host}, m.addresses(ctx, k.Host)...) {
		k.Host = host
		if err := m.Inside.Give(name, machine, k); err != nil {
			return err
		}
		first := err
		if err = m.Inside.Try(ctx, name, k.Alias); err == nil {
			return nil
		} else if first != nil {
			err = first
		}
	}
	return err
}

// Revoke takes the key from the project, and then from the machine. If the
// machine can't be reached, the note says so and the access is still listed.
func (m *Machines) Revoke(ctx context.Context, name, machine string) (note string, err error) {
	m.access.Lock()
	defer m.access.Unlock()
	m.mu.Lock()
	all, err := m.load()
	m.mu.Unlock()
	if err != nil {
		return "", err
	}
	if p := all.Projects[name]; p != nil {
		for _, g := range p.Access {
			if g.Machine == machine {
				return m.takeBack(ctx, name, g)
			}
		}
	}
	return "", nil
}

// takeBack does both sides, whatever happens on the other one: an agent can turn
// its home folder into anything, and a machine can be off.
func (m *Machines) takeBack(ctx context.Context, name string, g grant) (note string, err error) {
	inside := m.Inside.Take(ctx, name, g.Machine)
	g.Left = g.Left || inside == nil
	if err := m.set(name, g); err != nil {
		return "", err
	}
	key := strings.Fields(g.Public)
	if len(key) < 2 || len(key[1]) < 40 {
		return "", errors.New("abgen doesn't know which key it was")
	}
	_, began, err := m.call(ctx, g.Machine, "key="+quote(key[1])+"\n"+remove, nil)
	var code *exec.ExitError
	if began && errors.As(err, &code) && code.ExitCode() == 3 {
		now, err2 := m.where(ctx, g.Machine)
		if err2 == nil && at(now) != g.Where {
			return fmt.Sprintf("%s was %s when %s got its key, and is %s now. The key isn't there. To end it, remove the line that ends with abgen:%s from ~/.ssh/authorized_keys on the old one.", g.Machine, g.Where, name, at(now), name), nil
		}
		err = nil // the owner took it out by hand
	}
	if err == nil {
		return "", m.unset(name, g.Machine) // a key that opens nothing may stay in the project
	}
	if inside != nil {
		return fmt.Sprintf("Nothing was taken back. %s still has its key (%v), and %s can't be changed now (%v). Try again later.", name, inside, g.Machine, err), nil
	}
	return fmt.Sprintf("%s has no key any more, but %s still takes it: it can't be changed there now (%v). Try again later.", name, g.Machine, err), nil
}

// Drop stops listing a key that the project has no more, for a machine that will
// never be reached again.
func (m *Machines) Drop(name, machine string) error {
	return m.change(func(all *memory) error {
		p := all.project(name)
		if slices.ContainsFunc(p.Access, func(g grant) bool { return g.Machine == machine && !g.Left }) {
			return fmt.Errorf("%s still has its key. Take that back first", name)
		}
		p.Access = slices.DeleteFunc(p.Access, func(g grant) bool { return g.Machine == machine })
		return nil
	})
}
