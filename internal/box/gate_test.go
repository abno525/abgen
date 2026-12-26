package box

import (
	"bufio"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"strings"
	"testing"
	"time"
)

func TestGate(t *testing.T) {
	t.Parallel()
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("needs python3")
	}
	free, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	gate := free.Addr().(*net.TCPAddr).Port
	free.Close()
	cmd := exec.Command("python3", "../../image/gate", fmt.Sprint(gate))
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cmd.Process.Kill(); cmd.Wait() })
	site := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		w.Header().Set("Content-Length", fmt.Sprint(len(b)))
		w.Write(b)
	}))
	defer site.Close()
	at := site.Listener.Addr().(*net.TCPAddr).Port
	var c net.Conn
	for range 100 { // it is just starting
		if c, err = Through(t.Context(), gate, at); err == nil {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if err != nil {
		t.Fatal(err)
	}
	long := strings.Repeat("x", 1<<20)
	c.SetDeadline(time.Now().Add(10 * time.Second))
	answers := bufio.NewReader(c)
	for range 2 { // the connection stays
		go fmt.Fprintf(c, "POST / HTTP/1.1\r\nHost: a\r\nContent-Length: %d\r\n\r\n%s", len(long), long)
		res, err := http.ReadResponse(answers, nil)
		if err != nil {
			t.Fatal(err)
		}
		if got, err := io.ReadAll(res.Body); string(got) != long || err != nil {
			t.Fatalf("%d bytes of %d, %v", len(got), len(long), err)
		}
	}
	c.Close()

	// One side is done, and the other still answers.
	half, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer half.Close()
	go func() {
		c, _ := half.Accept()
		b, _ := io.ReadAll(c)
		c.Write([]byte("got " + string(b)))
		c.Close()
	}()
	if c, err = Through(t.Context(), gate, half.Addr().(*net.TCPAddr).Port); err != nil {
		t.Fatal(err)
	}
	c.Write([]byte("all"))
	c.(*net.TCPConn).CloseWrite()
	c.SetReadDeadline(time.Now().Add(5 * time.Second))
	if b, err := io.ReadAll(c); string(b) != "got all" || err != nil {
		t.Errorf("%q %v", b, err)
	}

	if _, err := Through(t.Context(), gate, 1); err != ErrNobody {
		t.Errorf("nobody listens there: %v", err)
	}
	for _, odd := range []string{"GET / HTTP/1.1\r\n\r\n", "99999999\n", "-1\n", strings.Repeat("9", 1<<18), "\n"} {
		c, err := net.Dial("tcp", fmt.Sprintf("127.0.0.1:%d", gate))
		if err != nil {
			t.Fatal(err)
		}
		c.Write([]byte(odd))
		c.SetReadDeadline(time.Now().Add(5 * time.Second))
		if b, _ := io.ReadAll(c); len(b) > 0 && string(b) != "-" {
			t.Errorf("%.9q got %q", odd, b)
		}
		c.Close()
	}
	if c, err = Through(t.Context(), gate, at); err != nil {
		t.Errorf("it doesn't work any more: %v", err)
	} else {
		c.Close()
	}
}
