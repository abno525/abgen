package service

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func setup(t *testing.T, script string) (home string, asked func() string) {
	bin, home := t.TempDir(), t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "systemctl"), []byte("#!/bin/sh\necho \"$*\" >>"+bin+"/log\n"+script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	settle = 0
	return home, func() string { b, _ := os.ReadFile(bin + "/log"); os.Remove(bin + "/log"); return string(b) }
}

func TestInstall(t *testing.T) {
	home, asked := setup(t, "")
	program, service := files(home)
	if err := Uninstall(home); err == nil || asked() != "" {
		t.Errorf("nothing is there: %v", err)
	}
	for _, what := range []string{"install", "update"} {
		if err := Install(home); err != nil {
			t.Fatalf("%s: %v", what, err)
		}
		if got := asked(); got != "--user daemon-reload\n--user is-active graphical-session.target\n--user enable abgen.service\n--user restart abgen.service\n--user is-active abgen.service\n" {
			t.Errorf("%s: %s", what, got)
		}
		self, _ := os.Executable()
		a, _ := os.ReadFile(self)
		b, err := os.ReadFile(program)
		if fi, _ := os.Stat(program); err != nil || string(a) != string(b) || fi.Mode() != 0o755 {
			t.Errorf("%s: another program: %v", what, err)
		}
		if b, _ := os.ReadFile(service); !strings.Contains(string(b), "ExecStart=%h/.local/bin/abgen serve\nKillMode=process\n") {
			t.Errorf("%s: %s", what, b)
		}
	}
	if err := Uninstall(home); err != nil {
		t.Fatal(err)
	}
	if got := asked(); got != "--user disable --now abgen.service\n--user daemon-reload\n" {
		t.Error(got)
	}
	for _, f := range []string{program, service} {
		if _, err := os.Lstat(f); err == nil {
			t.Errorf("%s is still there", f)
		}
	}
}

// The file may have been replaced since this program was started from it.
func TestInstallsWhatRuns(t *testing.T) {
	if at := os.Getenv("ABGEN_TEST_SELF"); at != "" { // the program in question
		if err := errors.Join(os.Remove(at), os.WriteFile(at, []byte("another one"), 0o755), enable(os.Getenv("ABGEN_TEST_HOME"))); err != nil {
			t.Fatal(err)
		}
		return
	}
	home, _ := setup(t, "")
	b, err := os.ReadFile("/proc/self/exe")
	at := filepath.Join(t.TempDir(), "abgen")
	if err := errors.Join(err, os.WriteFile(at, b, 0o755)); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(at, "-test.run=^TestInstallsWhatRuns$")
	cmd.Env = append(os.Environ(), "ABGEN_TEST_SELF="+at, "ABGEN_TEST_HOME="+home)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v %s", err, out)
	}
	program, _ := files(home)
	if got, _ := os.ReadFile(program); string(got) != string(b) {
		t.Errorf("it installed another file, of %d bytes", len(got))
	}
}

func TestInstallFails(t *testing.T) {
	home, _ := setup(t, `[ "$2" != is-active ]`)
	if err := Install(home); err == nil || !strings.Contains(err.Error(), "another panel") {
		t.Errorf("it doesn't stay up: %v", err)
	}
	home, _ = setup(t, "echo no bus; exit 1")
	if err := Install(home); err == nil || !strings.Contains(err.Error(), "no bus") {
		t.Errorf("no systemd: %v", err)
	}
}

// Some desktops don't tell systemd when they are there.
func TestOtherDesktops(t *testing.T) {
	home, _ := setup(t, `[ "$3" != graphical-session.target ]`)
	l, at := Login{home}, autostart(home)
	if err := l.Turn(true); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(at); !strings.Contains(string(b), "\nExec=sh -c \"") || !strings.Contains(string(b), "systemctl --user start abgen.service\"\n") {
		t.Errorf("%s", b)
	}
	if err := l.Turn(false); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(at); err == nil {
		t.Error("it still starts at login")
	}
	if err := errors.Join(Install(home), Uninstall(home)); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(at); err == nil {
		t.Error("it is left behind")
	}
	home, _ = setup(t, "")
	Login{home}.Turn(true)
	if _, err := os.Stat(autostart(home)); err == nil {
		t.Error("systemd starts it already")
	}
}

func TestDiffers(t *testing.T) {
	home, _ := setup(t, "")
	if Differs(home) {
		t.Error("none is installed")
	}
	if err := Install(home); err != nil || Differs(home) {
		t.Errorf("it is the same: %v", err)
	}
	program, _ := files(home)
	os.WriteFile(program, []byte("older"), 0o755)
	if !Differs(home) {
		t.Error("it is another one")
	}
}

func TestLogin(t *testing.T) {
	home, asked := setup(t, `[ "$2" != is-enabled ] || [ -e "$0.on" ]`)
	program, service := files(home)
	l := Login{home}
	if l.On() {
		t.Error("nothing is there yet")
	}
	asked()
	if err := l.Turn(true); err != nil {
		t.Fatal(err)
	}
	// The panel that runs now goes on: nothing is started or restarted.
	if got := asked(); got != "--user daemon-reload\n--user is-active graphical-session.target\n--user enable abgen.service\n" {
		t.Error(got)
	}
	self, _ := os.Executable()
	a, _ := os.ReadFile(self)
	if b, _ := os.ReadFile(program); string(a) != string(b) {
		t.Error("another program")
	}
	if b, _ := os.ReadFile(service); !strings.Contains(string(b), "/abgen serve\n") {
		t.Errorf("%s", b)
	}
	bin, _ := exec.LookPath("systemctl")
	os.WriteFile(bin+".on", nil, 0o644)
	if !l.On() {
		t.Error("it is on")
	}
	asked()
	if err := l.Turn(false); err != nil {
		t.Fatal(err)
	}
	if got := asked(); got != "--user disable abgen.service\n" {
		t.Error(got)
	}
	if _, err := os.Stat(program); err != nil {
		t.Error("the program has to stay: it may run right now")
	}
}
