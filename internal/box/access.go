package box

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"strings"
	"syscall"
	"time"
)

// Key lets a project's programs log in to a machine.
type Key struct {
	Alias, Host, User, Port string
	Private                 string
	HostKeys                []string // how the machine proves that it is itself
}

// Inside, "ssh ALIAS" works because of the files in here.
const keysDir = ".ssh/abgen"

const include = "Include abgen/*.conf\n"

// IsOpen: the project's container runs.
func (b *Boxes) IsOpen(ctx context.Context, name string) bool { return b.running(ctx, name) }

// Give puts a key for a machine into the project's home folder.
func (b *Boxes) Give(name, machine string, k Key) error {
	root, err := b.home(name)
	if err != nil {
		return err
	}
	defer root.Close()
	if err := root.MkdirAll(keysDir, 0o700); err != nil {
		return err
	}
	at, check, hosts := path.Join(keysDir, machine), "yes", ""
	for _, h := range k.HostKeys {
		hosts += k.Alias + " " + h + "\n"
	}
	if hosts == "" {
		check = "accept-new" // the first answer counts
	}
	conf := fmt.Sprintf("Host %s\n  HostName %s\n  User %s\n  Port %s\n  IdentityFile ~/%s.key\n  IdentitiesOnly yes\n  HostKeyAlias %[1]s\n  UserKnownHostsFile ~/%[5]s.hosts\n  StrictHostKeyChecking %s\n",
		k.Alias, k.Host, k.User, k.Port, at, check)
	err = errors.Join(replace(root, at+".key", k.Private), replace(root, at+".hosts", hosts), replace(root, at+".conf", conf))
	if err != nil {
		return err
	}
	was, err := small(root, ".ssh/config")
	if err != nil || strings.HasPrefix(was, include) {
		return err
	}
	return replace(root, ".ssh/config", include+was)
}

// replace writes a file that only the project's own user can read, whatever was
// there.
func replace(root *os.Root, file, s string) error {
	if err := root.RemoveAll(file + ".new"); err != nil {
		return err
	}
	f, err := root.OpenFile(file+".new", os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	_, err = f.WriteString(s)
	if err := errors.Join(err, f.Close()); err != nil {
		return err
	}
	return root.Rename(file+".new", file)
}

// small reads a file that an agent may have made. None is an empty one.
func small(root *os.Root, file string) (string, error) {
	f, err := root.OpenFile(file, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if errors.Is(err, fs.ErrNotExist) {
		return "", nil
	} else if err != nil {
		return "", err
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil || !fi.Mode().IsRegular() || fi.Size() > 1<<20 {
		return "", errors.Join(err, fmt.Errorf("%s in the project's home folder isn't an ordinary file", file))
	}
	b, err := io.ReadAll(f)
	return string(b), err
}

// Take removes the key and ends the connections that are open with it.
func (b *Boxes) Take(ctx context.Context, name, machine string) error {
	root, err := b.home(name)
	if err != nil {
		if _, no := os.Lstat(path.Join(b.Data, "homes", name)); errors.Is(no, fs.ErrNotExist) {
			return nil
		}
		return err
	}
	defer root.Close()
	for _, ext := range []string{".conf", ".key", ".hosts"} {
		// Where a folder should be, there can be a file: then there is no key.
		if e := root.RemoveAll(path.Join(keysDir, machine+ext)); !errors.Is(e, syscall.ENOTDIR) {
			err = errors.Join(err, e)
		}
	}
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	if b.running(ctx, name) {
		podman(ctx, nil, "exec", container(name), "pkill", "-x", "ssh") // fails if there is none
	}
	return err
}

// Try logs in from inside the project.
func (b *Boxes) Try(ctx context.Context, name, alias string) error {
	ctx, cancel := context.WithTimeout(ctx, 25*time.Second)
	defer cancel()
	_, err := podman(ctx, nil, "exec", container(name), "ssh", "-n", "-T", "-o", "BatchMode=yes", "-o", "ConnectTimeout=6", "--", alias, "true")
	return err
}
