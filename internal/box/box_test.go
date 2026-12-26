package box

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/abno525/abgen/image"
)

func TestArgs(t *testing.T) {
	t.Parallel()
	b := &Boxes{Root: "/home/ann/p", Data: "/home/ann/.local/share/abgen", Keys: "/home/ann/.config/abgen", Home: "/home/ann"}
	got := b.runArgs("sums+", 7501, 0, false, "eth0", false)
	for _, want := range []string{
		"--rm", "--init", "--userns=keep-id", "--cap-drop=all", "--security-opt=no-new-privileges", "--pids-limit=2048", "--oom-score-adj=600",
		"--no-hosts", "--network=pasta:--map-guest-addr,none,--outbound-if4,eth0,--ipv4-only,--host-lo-to-ns-lo", "--publish=127.0.0.1:7501:7501", "--publish=127.0.0.1::17490",
		"--name=abgen-sums.2b", "--security-opt=label=disable", "--label=abgen=sums+", "--label=abgen.port=7501", "--env=PORT=7501", "--workdir=/home/ann/p/sums+",
	} {
		if !slices.Contains(got, want) {
			t.Errorf("%s is missing in %q", want, got)
		}
	}
	var mounts []string
	for _, a := range got {
		if m, ok := strings.CutPrefix(a, "--volume="); ok {
			mounts = append(mounts, m)
		} else if strings.HasPrefix(a, "-v") || strings.HasPrefix(a, "--mount") || strings.HasPrefix(a, "--privileged") || strings.HasPrefix(a, "--memory") {
			t.Errorf("unexpected %s", a)
		}
	}
	if want := []string{
		"/home/ann/.local/share/abgen/homes/sums+:/home/ann",
		"/home/ann/.local/share/abgen/tools:/opt/abgen:ro",
		"/home/ann/.local/share/abgen/caches/sums+:/cache",
		"/home/ann/p/sums+:/home/ann/p/sums+",
	}; !slices.Equal(mounts, want) {
		t.Errorf("got  %q\nwant %q", mounts, want)
	}
	b.Catalog = "/home/ann/p/abgen/catalog"
	const ro = "--volume=/home/ann/p/abgen/catalog:/home/ann/p/abgen/catalog:ro"
	if got := b.runArgs("abgen", 1, 0, false, "eth0", false); !slices.Contains(got, ro) {
		t.Errorf("an agent in abgen itself could change every project's entry: %q", got)
	}
	if slices.Contains(b.runArgs("abgen2", 1, 0, false, "eth0", false), ro) {
		t.Error("another project sees the catalog")
	}
	if !slices.Contains(b.runArgs("a", 1, 0, false, "eth0", true), "--memory=4g") {
		t.Error("no memory limit where there could be one")
	}
	got = b.runArgs("a", 1, 4321, true, "eth0", false)
	for _, want := range []string{"--network=pasta:--map-guest-addr,none,--outbound-if4,eth0,-T,4321,--ipv4-only,--host-lo-to-ns-lo", "--label=abgen.way=4321", "--env=HINDSIGHT_CONFIG=/home/ann/.hindsight/coding-agent.json"} {
		if !slices.Contains(got, want) {
			t.Errorf("%s is missing in %q", want, got)
		}
	}
}

// The first opening takes minutes. The page says how far it is.
func TestMaking(t *testing.T) {
	bin, b := t.TempDir(), &Boxes{Data: t.TempDir()}
	put(t, bin, map[string]string{"podman": `#!/bin/sh
case $1 in
image) exit 1 ;;
build) printf '[1/4] STEP 1/2: FROM x\nSTEP 7/21: RUN apt-get STEP 9/9:\nGet:1 http'; while [ ! -e ` + bin + `/go ]; do sleep 0.02; done
  echo '...'; echo 'Error: no space left' >&2; exit 1 ;;
esac
`})
	os.Chmod(filepath.Join(bin, "podman"), 0o755)
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	if b.Making() != (Making{}) {
		t.Error("nothing is being made")
	}
	ended := make(chan error)
	go func() { ended <- b.build(t.Context(), image.Deploy) }()
	for n := 0; b.Making() != (Making{7, 21}); n++ {
		if n > 300 {
			t.Fatalf("%+v", b.Making())
		}
		time.Sleep(10 * time.Millisecond)
	}
	put(t, bin, map[string]string{"go": ""})
	if err := <-ended; err == nil || !strings.Contains(err.Error(), "no space left") || b.Making() != (Making{}) {
		t.Errorf("%v %+v", err, b.Making())
	}
}

func TestOutside(t *testing.T) {
	t.Parallel()
	head := "Iface\tDestination\tGateway \tFlags\tRefCnt\tUse\tMetric\tMask\t\tMTU\tWindow\tIRTT\n"
	lan := "eth0\t0006A8C0\t00000000\t0001\t0\t0\t100\t00FFFFFF\t0\t0\t0\n"
	half := "tun0\t00000000\t0100000A\t0003\t0\t0\t0\t00000080\t0\t0\t0\n" // 0.0.0.0/1
	by := func(name, metric string) string {
		return name + "\t00000000\t0106A8C0\t0003\t0\t0\t" + metric + "\t00000000\t0\t0\t0\n"
	}
	if got, err := outside(head + by("wlan0", "600") + lan + half + by("eth0", "100")); got != "eth0" || err != nil {
		t.Errorf("got %q, %v", got, err)
	}
	if got, err := outside(head + lan); err == nil {
		t.Errorf("without a network: %q", got)
	}
}

func TestContainerName(t *testing.T) {
	t.Parallel()
	seen := map[string]string{}
	for name, want := range map[string]string{
		"zeta": "abgen-zeta", "a_B-9": "abgen-a_B-9", "sums+": "abgen-sums.2b", "sums.2b": "abgen-sums.2e2b", "a b": "abgen-a.20b", "ż": "abgen-.c5.bc",
	} {
		got := container(name)
		if got != want {
			t.Errorf("%q: got %s, want %s", name, got, want)
		}
		if seen[got] != "" {
			t.Errorf("%q and %q are both %s", name, seen[got], got)
		}
		seen[got] = name
	}
}

func TestOpenRefuses(t *testing.T) {
	t.Parallel()
	b := pc(t)
	link(t, "/etc", filepath.Join(b.Root, "link"))
	put(t, b.Root, map[string]string{"file": "", "a:b/x": ""})
	taken, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer taken.Close()
	port := taken.Addr().(*net.TCPAddr).Port
	for name, want := range map[string]string{
		"gone": "no folder", "link": "no folder", "file": "no folder", "..": "name", "../root/zeta": "name", "a:b": "name", "zeta": "used by another program",
	} {
		if err := b.Open(context.Background(), name, port); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: got %v, want something about %q", name, err, want)
		}
	}
	if _, err := os.Stat(b.Data); err == nil {
		t.Error("something was prepared all the same")
	}
}

func TestNoKey(t *testing.T) {
	t.Parallel()
	b := pc(t)
	_, err := b.Attach(context.Background(), "zeta", "deepseek")
	var no NoKey
	if !errors.As(err, &no) || no.Tab != "deepseek" || no.File != filepath.Join(b.Keys, "deepseek-key") {
		t.Errorf("DeepSeek: %v", err)
	}
	if _, err := b.Attach(context.Background(), "zeta", "claude"); err == nil || errors.As(err, &no) {
		t.Errorf("Claude Code asks for its login itself: %v", err)
	}
	if _, err := b.Attach(context.Background(), "zeta", "root"); err == nil {
		t.Error("there is no such tab")
	}
}

func TestAnswers(t *testing.T) {
	t.Parallel()
	port := func(l net.Listener) int { return l.Addr().(*net.TCPAddr).Port }
	slow := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
		case <-time.After(5 * time.Second):
		}
	}))
	defer slow.Close()
	empty, err := net.Listen("tcp", "127.0.0.1:0") // like podman's port with nothing behind it
	if err != nil {
		t.Fatal(err)
	}
	defer empty.Close()
	go func() {
		for {
			c, err := empty.Accept()
			if err != nil {
				return
			}
			c.Close()
		}
	}()
	if !answers(context.Background(), port(slow.Listener)) {
		t.Error("a slow page counts as not running")
	}
	if answers(context.Background(), port(empty)) {
		t.Error("nothing is there, and it counts as running")
	}
}

// A container that hangs must not hold up the others, nor its own Stop.
func TestStuckProject(t *testing.T) {
	b := pc(t)
	bin := t.TempDir()
	put(t, bin, map[string]string{"podman": `#!/bin/sh
case "$*" in
  *inspect*) echo true ;;
  "exec --interactive abgen-stuck "*) exec sleep 20 ;;
esac
`})
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	ctx, cancel := context.WithCancel(context.Background())
	stuck := make(chan struct{})
	go func() { b.Attach(ctx, "stuck", "shell"); close(stuck) }()
	defer func() { cancel(); <-stuck }()
	time.Sleep(200 * time.Millisecond)
	done := make(chan error, 2)
	go func() { _, err := b.Attach(ctx, "fine", "shell"); done <- err }()
	go func() { done <- b.Stop(ctx, "stuck") }()
	for range 2 {
		select {
		case err := <-done:
			if err != nil {
				t.Error(err)
			}
		case <-time.After(3 * time.Second):
			t.Fatal("waits for the stuck one")
		}
	}
}

func TestListWithoutPodman(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	if all, err := (&Boxes{}).List(context.Background()); err != nil || all == nil || len(all) != 0 {
		t.Errorf("%v %v", all, err)
	}
}

// Two panels can run at once, each with its own projects. Neither takes the way
// to the PC from the other's.
func TestRelaysOfItsOwn(t *testing.T) {
	bin, b := t.TempDir(), &Boxes{Root: t.TempDir(), Data: t.TempDir(), Home: t.TempDir()}
	var ports [2]int
	for i := range ports {
		l, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		ports[i] = l.Addr().(*net.TCPAddr).Port
		l.Close()
	}
	put(t, b.Root, map[string]string{"zeta/a": ""})
	put(t, bin, map[string]string{"podman": fmt.Sprintf(`#!/bin/sh
echo '[{"Labels":{"abgen":"zeta","abgen.way":"%d"}},{"Labels":{"abgen":"theirs","abgen.way":"%d"}}]'
`, ports[0], ports[1])})
	os.Chmod(filepath.Join(bin, "podman"), 0o755)
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	if all, err := b.List(context.Background()); err != nil || len(all) != 2 {
		t.Fatal(all, err)
	}
	if b.ways.Port("zeta") != ports[0] || b.ways.Port("theirs") != 0 {
		t.Errorf("%d and %d, want %d and 0", b.ways.Port("zeta"), b.ways.Port("theirs"), ports[0])
	}
	b.ways.Close("zeta")
}
