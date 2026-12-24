package names

import (
	"context"
	"encoding/binary"
	"errors"
	"net"
	"slices"
	"strings"
	"testing"
	"time"
)

// server is a small name server. It knows one name with an address and one that
// only leads to another name, and keeps what it was asked.
func server(t *testing.T) (port string, asked chan string) {
	t.Helper()
	c, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	asked = make(chan string, 100)
	go func() {
		b := make([]byte, 1500)
		for {
			_, from, err := c.ReadFrom(b)
			if err != nil {
				return
			}
			name, at := "", 12
			for b[at] != 0 {
				name += string(b[at+1:at+1+int(b[at])]) + "."
				at += 1 + int(b[at])
			}
			kind, end := binary.BigEndian.Uint16(b[at+1:]), at+5
			asked <- name
			flags, answer := uint16(0x8400), []byte(nil) // an answer from the one who knows
			switch {
			case name == "here.example.org." && kind == 1:
				answer = []byte{0xc0, 12, 0, 1, 0, 1, 0, 0, 0, 60, 0, 4, 192, 0, 2, 7}
			case name == "alias.example.org.":
				answer = append([]byte{0xc0, 12, 0, 5, 0, 1, 0, 0, 0, 60, 0, 13}, "\x03far\x07example\x00"...)
			case name != "here.example.org.":
				flags |= 3 // no such name
			}
			out := append([]byte{b[0], b[1], byte(flags >> 8), byte(flags), 0, 1, 0, min(1, byte(len(answer))), 0, 0, 0, 0}, b[12:end]...)
			c.WriteTo(append(out, answer...), from)
		}
	}()
	_, port, _ = net.SplitHostPort(c.LocalAddr().String())
	return port, asked
}

func TestZones(t *testing.T) {
	t.Parallel()
	for host, want := range map[string]string{
		"zz.example.org":    "example.org",
		"example.org":       "example.org",
		"a.b.example.co.uk": "b.example.co.uk example.co.uk co.uk",
		"localhost":         "",
	} {
		if got := strings.Join(zones(host), " "); got != want {
			t.Errorf("%s: %q, not %q", host, got, want)
		}
	}
}

func TestLookup(t *testing.T) {
	t.Parallel()
	port, asked := server(t)
	var zone []string
	r := resolver{port: port, normal: func(context.Context, string) ([]string, error) { return []string{"normal"}, nil },
		servers: func(_ context.Context, z string) ([]string, error) {
			zone = append(zone, z)
			if z == "example.org" {
				return []string{"127.0.0.1"}, nil
			}
			return nil, errors.New("no")
		}}
	ctx := context.Background()
	if got, err := r.lookup(ctx, "here.example.org"); err != nil || !slices.Equal(got, []string{"192.0.2.7"}) {
		t.Errorf("here: %v %v", got, err)
	}
	if got, err := r.lookup(ctx, "alias.example.org"); err != nil || len(got) != 1 || got[0] == "normal" {
		t.Errorf("a name that leads to another one is taken too: %v %v", got, err)
	}
	var no *net.DNSError
	if got, err := r.lookup(ctx, "new.example.org"); !errors.As(err, &no) || !no.IsNotFound {
		t.Errorf("new: %v %v", got, err)
	}
	if slices.Contains(zone, "new.example.org") {
		t.Error("the PC's resolver was asked for the name itself, and remembers for half an hour that it isn't there")
	}
	if len(asked) == 0 {
		t.Error("the zone's own server wasn't asked")
	}

	// Nobody knows the zone, or its server can't be reached.
	if got, _ := r.lookup(ctx, "x.example.net"); !slices.Equal(got, []string{"normal"}) {
		t.Errorf("without a server: %v", got)
	}
	r.port = "1"
	short, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if got, _ := r.lookup(short, "here.example.org"); !slices.Equal(got, []string{"normal"}) {
		t.Errorf("a server that doesn't answer: %v", got)
	}
}
