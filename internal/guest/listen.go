package guest

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/mdlayher/vsock"

	"github.com/VishiATChoudhary/ship/pkg/agentapi"
)

// ListenOptions selects transports. Listen is a comma list of "vsock", "tcp", or "auto"
// (vsock when /dev/vsock exists, plus tcp).
type ListenOptions struct {
	Listen    string
	TCPAddr   string // default ":7070"
	VsockPort uint32 // default 1024
}

func (o ListenOptions) listeners() ([]net.Listener, error) {
	if o.TCPAddr == "" {
		o.TCPAddr = fmt.Sprintf(":%d", agentapi.TCPPort)
	}
	if o.VsockPort == 0 {
		o.VsockPort = agentapi.VsockPort
	}
	want := map[string]bool{}
	for _, p := range strings.Split(o.Listen, ",") {
		want[strings.TrimSpace(p)] = true
	}
	auto := want["auto"] || o.Listen == ""
	var out []net.Listener
	_, devErr := os.Stat("/dev/vsock")
	if want["vsock"] || (auto && devErr == nil) {
		l, err := vsock.Listen(o.VsockPort, nil)
		if err != nil {
			if want["vsock"] {
				return nil, fmt.Errorf("vsock listen: %w", err)
			}
		} else {
			out = append(out, l)
		}
	}
	if want["tcp"] || auto {
		l, err := net.Listen("tcp", o.TCPAddr)
		if err != nil {
			for _, x := range out {
				x.Close()
			}
			return nil, fmt.Errorf("tcp listen: %w", err)
		}
		out = append(out, l)
	}
	if len(out) == 0 {
		return nil, errors.New("no listeners configured")
	}
	return out, nil
}

// Serve runs the agent until ctx is cancelled.
func (s *Server) Serve(ctx context.Context, o ListenOptions) error {
	ls, err := o.listeners()
	if err != nil {
		return err
	}
	srv := &http.Server{Handler: s.Handler(), ReadHeaderTimeout: 15 * time.Second, IdleTimeout: 5 * time.Minute}
	errc := make(chan error, len(ls))
	for _, l := range ls {
		s.log.Info("ship-agent listening", "addr", l.Addr().String(), "version", Version)
		go func(l net.Listener) { errc <- srv.Serve(l) }(l)
	}
	select {
	case <-ctx.Done():
		sctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		return srv.Shutdown(sctx)
	case err := <-errc:
		srv.Close()
		return err
	}
}
