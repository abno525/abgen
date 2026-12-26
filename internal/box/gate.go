package box

import (
	"context"
	"errors"
	"fmt"
	"net"
	"time"
)

// gatePort is where the program "gate" listens in every container. On the PC it
// gets a port that podman chooses.
const gatePort = 17490

// keep is the container's own program: it goes on until the project is stopped.
var keep = []string{"sh", "-c", fmt.Sprintf("while :; do gate %d; sleep 1; done", gatePort)}

// ErrNobody: nothing listens on that port in the container.
var ErrNobody = errors.New("nothing listens there")

// Through connects to any port of an open project, by its gate.
func Through(ctx context.Context, gate, port int) (net.Conn, error) {
	var d net.Dialer
	c, err := d.DialContext(ctx, "tcp", fmt.Sprintf("127.0.0.1:%d", gate))
	if err != nil {
		return nil, err
	}
	c.SetDeadline(time.Now().Add(10 * time.Second))
	answer := make([]byte, 1)
	if _, err = fmt.Fprintf(c, "%d\n", port); err == nil {
		_, err = c.Read(answer)
	}
	if err == nil && answer[0] != '+' {
		err = ErrNobody
	}
	if err != nil {
		c.Close()
		return nil, err
	}
	c.SetDeadline(time.Time{})
	return c, nil
}
