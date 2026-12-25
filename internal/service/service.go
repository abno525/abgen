// Package service makes the panel start when the owner logs in.
package service

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"time"
)

const name = "abgen.service"

// The desktop's session has what the panel needs: the ssh agent, notifications
// and a browser. Projects that are open go on when the panel ends, and so do
// connections to other machines, so only the panel itself is stopped.
const unit = `[Unit]
Description=abgen, the panel for your projects
PartOf=graphical-session.target
After=graphical-session.target

[Service]
ExecStart=%h/.local/bin/abgen serve
KillMode=process
Restart=on-failure
RestartSec=3

[Install]
WantedBy=graphical-session.target
`

// Some desktops, such as Xfce and i3, don't tell systemd when they are there.
// They, or a program for that, start what is in this folder.
const entry = `[Desktop Entry]
Type=Application
Name=abgen
Comment=The panel for your projects
Exec=sh -c "systemctl --user import-environment DISPLAY WAYLAND_DISPLAY XAUTHORITY; systemctl --user start abgen.service"
NoDisplay=true
`

func autostart(home string) string { return filepath.Join(home, ".config/autostart/abgen.desktop") }

func files(home string) (program, service string) {
	return filepath.Join(home, ".local/bin/abgen"), filepath.Join(home, ".config/systemd/user", name)
}

// Install copies this program out of its project's folder, where an agent could
// change what runs at the next login, and starts it. Again, it updates it.
func Install(home string) error {
	if err := enable(home); err != nil {
		return err
	}
	if err := systemctl("restart", name); err != nil {
		return err
	}
	time.Sleep(settle)
	if err := systemctl("is-active", name); err != nil {
		return fmt.Errorf("it doesn't stay up. Does another panel run, in a terminal? End that one and try again. To see why: journalctl --user -u %s", name)
	}
	fmt.Println("abgen runs now, and starts when you log in: http://abgen.localhost:7490/")
	return nil
}

// enable makes the panel start at the next login. One that runs now goes on.
func enable(home string) error {
	program, service := files(home)
	b, err := os.ReadFile("/proc/self/exe") // this one, even if there is another file in its place now
	if err != nil {
		return err
	}
	if err := errors.Join(put(program, b, 0o755), put(service, []byte(unit), 0o644)); err != nil {
		return err
	}
	if err := systemctl("daemon-reload"); err != nil {
		return err
	}
	if systemctl("is-active", "graphical-session.target") != nil {
		if err := put(autostart(home), []byte(entry), 0o644); err != nil {
			return err
		}
	}
	return systemctl("enable", name)
}

// Differs: another version of this program is installed than the one that runs here.
func Differs(home string) bool {
	program, _ := files(home)
	its, err := os.ReadFile(program)
	mine, err2 := os.ReadFile("/proc/self/exe")
	return err == nil && err2 == nil && !bytes.Equal(its, mine)
}

// Login is the switch for starting at login. It leaves the panel that runs alone.
type Login struct{ Home string }

func (l Login) On() bool { return systemctl("is-enabled", name) == nil }

func (l Login) Turn(on bool) error {
	if on {
		return enable(l.Home)
	}
	if err := os.Remove(autostart(l.Home)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return systemctl("disable", name)
}

var settle = 2 * time.Second

// Uninstall takes back what Install did. Projects and settings stay.
func Uninstall(home string) error {
	program, service := files(home)
	if _, err := os.Lstat(service); errors.Is(err, fs.ErrNotExist) {
		return errors.New("abgen isn't installed")
	}
	if err := systemctl("disable", "--now", name); err != nil {
		return err
	}
	for _, f := range []string{autostart(home), service, program} {
		if err := os.Remove(f); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
	}
	return systemctl("daemon-reload")
}

func systemctl(args ...string) error {
	out, err := exec.Command("systemctl", append([]string{"--user"}, args...)...).CombinedOutput()
	if err != nil {
		return fmt.Errorf("systemctl --user %s: %s (%w)", args[0], bytes.TrimSpace(out), err)
	}
	return nil
}

// put replaces a file in one step: the old program may be running.
func put(file string, b []byte, mode fs.FileMode) error {
	if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(file), ".abgen-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name()) // does nothing after the rename
	_, err = f.Write(b)
	if err := errors.Join(err, f.Chmod(mode), f.Close()); err != nil {
		return err
	}
	return os.Rename(f.Name(), file)
}
