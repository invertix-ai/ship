package cloudhypervisor

import (
	"context"
	"fmt"
	"net"
	"strings"
	"time"
)

// dialVsock connects to a guest vsock port through Cloud Hypervisor's unix socket:
// write "CONNECT <port>\n", expect "OK <host port>\n", then the stream is raw.
func dialVsock(ctx context.Context, sock string, port uint32) (net.Conn, error) {
	var d net.Dialer
	c, err := d.DialContext(ctx, "unix", sock)
	if err != nil {
		return nil, err
	}
	deadline := time.Now().Add(10 * time.Second)
	if dl, ok := ctx.Deadline(); ok && dl.Before(deadline) {
		deadline = dl
	}
	_ = c.SetDeadline(deadline)
	if _, err := fmt.Fprintf(c, "CONNECT %d\n", port); err != nil {
		c.Close()
		return nil, err
	}
	line, err := readLine(c, 64)
	if err != nil {
		c.Close()
		return nil, fmt.Errorf("vsock handshake: %w (agent not listening yet?)", err)
	}
	if !strings.HasPrefix(line, "OK ") {
		c.Close()
		return nil, fmt.Errorf("vsock handshake: unexpected reply %q", line)
	}
	_ = c.SetDeadline(time.Time{})
	return c, nil
}

// readLine reads up to '\n' one byte at a time so no stream data is consumed past it.
func readLine(c net.Conn, max int) (string, error) {
	var b strings.Builder
	buf := make([]byte, 1)
	for b.Len() < max {
		n, err := c.Read(buf)
		if n == 1 {
			if buf[0] == '\n' {
				return b.String(), nil
			}
			b.WriteByte(buf[0])
		}
		if err != nil {
			return b.String(), err
		}
	}
	return b.String(), fmt.Errorf("line too long")
}
