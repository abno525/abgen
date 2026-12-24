// Package pictures keeps a picture of each site's front page, taken with the
// Chrome on this PC. Chrome gets an empty profile: no logins, no history.
package pictures

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"syscall"
	"time"
)

const (
	fresh  = 24 * time.Hour   // after this a new one is taken
	retry  = 10 * time.Minute // after a failure
	limit  = 40 * time.Second
	atOnce = 2
)

type Store struct {
	dir, browser string
	slots        chan struct{}

	mu   sync.Mutex
	jobs map[string]*job // the last one for each domain
}

type job struct {
	done  chan struct{} // closed when err and ended are set
	err   error
	ended time.Time
}

func Open(dir string) *Store {
	s := &Store{dir: dir, slots: make(chan struct{}, atOnce), jobs: map[string]*job{}}
	for _, b := range []string{"google-chrome-stable", "google-chrome", "chromium", "chromium-browser"} {
		if p, err := exec.LookPath(b); err == nil {
			s.browser = p
			break
		}
	}
	return s
}

// Get gives the file with a picture of the domain's front page, taking one
// first if there is none. An old one is given at once, while a new one is taken.
func (s *Store) Get(ctx context.Context, domain string) (string, error) {
	if domain == "" || domain == ".." || domain != filepath.Base(domain) {
		return "", fmt.Errorf("%q isn't a domain", domain)
	}
	file := filepath.Join(s.dir, domain+".png")
	fi, err := os.Stat(file)
	if err == nil && time.Since(fi.ModTime()) < fresh {
		return file, nil
	}
	j := s.start(domain, file)
	if err == nil {
		return file, nil
	}
	select {
	case <-j.done:
		return file, j.err
	case <-ctx.Done():
		return "", ctx.Err()
	}
}

func (s *Store) start(domain, file string) *job {
	s.mu.Lock()
	defer s.mu.Unlock()
	if j := s.jobs[domain]; j != nil {
		select {
		case <-j.done:
			if j.err != nil && time.Since(j.ended) < retry {
				return j
			}
		default:
			return j
		}
	}
	j := &job{done: make(chan struct{})}
	s.jobs[domain] = j
	go func() {
		s.slots <- struct{}{}
		j.err = s.take(domain, file)
		j.ended = time.Now()
		<-s.slots
		close(j.done)
	}()
	return j
}

func (s *Store) take(domain, file string) error {
	if s.browser == "" {
		return errors.New("there is no Chrome or Chromium to take pictures with")
	}
	if err := os.MkdirAll(s.dir, 0o700); err != nil {
		return err
	}
	tmp, err := os.MkdirTemp(s.dir, ".take-") // here, so that the rename works
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)
	ctx, cancel := context.WithTimeout(context.Background(), limit)
	defer cancel()
	shot := filepath.Join(tmp, "shot.png")
	cmd := exec.CommandContext(ctx, s.browser, "--headless=new", "--no-first-run", "--disable-extensions",
		"--hide-scrollbars", "--mute-audio", "--window-size=1280,800", "--virtual-time-budget=6000",
		"--user-data-dir="+filepath.Join(tmp, "profile"), "--screenshot="+shot, "https://"+domain+"/")
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + tmp}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	kill := func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) } // its helpers too
	cmd.Cancel, cmd.WaitDelay = kill, time.Second
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("Chrome took no picture: %w", err)
	}
	kill()
	if fi, err := os.Stat(shot); err != nil || fi.Size() == 0 {
		return errors.New("Chrome took no picture")
	}
	return os.Rename(shot, file)
}
