package guest

import (
	"bufio"
	"errors"
	"io"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/VishiATChoudhary/ship/pkg/agentapi"
)

// upgrade checks the Upgrade header, hijacks the connection and writes the 101 response.
// The returned reader holds any bytes the client sent after its request.
func upgrade(w http.ResponseWriter, r *http.Request, proto string) (net.Conn, *bufio.Reader, bool) {
	if !strings.EqualFold(r.Header.Get("Upgrade"), proto) {
		writeErr(w, http.StatusUpgradeRequired, "upgrade_required", "send Connection: Upgrade and Upgrade: "+proto)
		return nil, nil, false
	}
	conn, brw, err := http.NewResponseController(w).Hijack()
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "internal", "hijack: "+err.Error())
		return nil, nil, false
	}
	_ = conn.SetDeadline(time.Time{})
	if _, err := io.WriteString(conn, "HTTP/1.1 101 Switching Protocols\r\nUpgrade: "+proto+"\r\nConnection: Upgrade\r\n\r\n"); err != nil {
		conn.Close()
		return nil, nil, false
	}
	return conn, brw.Reader, true
}

// dialGuest connects to host:port inside the guest. For the default loopback target a
// refused connection is retried on the primary IPv4 and on ::1, so servers bound to one
// specific address still work.
func dialGuest(host string, port int) (net.Conn, error) {
	p := strconv.Itoa(port)
	c, err := net.DialTimeout("tcp", net.JoinHostPort(host, p), 5*time.Second)
	if err == nil || host != "127.0.0.1" || !errors.Is(err, syscall.ECONNREFUSED) {
		return c, err
	}
	var alts []string
	if ip := primaryIPv4(); ip != "" {
		alts = append(alts, ip)
	}
	alts = append(alts, "::1")
	for _, h := range alts {
		if c, e := net.DialTimeout("tcp", net.JoinHostPort(h, p), 5*time.Second); e == nil {
			return c, nil
		}
	}
	return nil, err
}

// primaryIPv4 returns the first non-loopback IPv4 address.
func primaryIPv4() string {
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		return ""
	}
	for _, a := range addrs {
		if n, ok := a.(*net.IPNet); ok && !n.IP.IsLoopback() && n.IP.To4() != nil {
			return n.IP.String()
		}
	}
	return ""
}

func (s *Server) handleForward(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	port, err := strconv.Atoi(q.Get("port"))
	if err != nil || port <= 0 || port > 65535 {
		writeErr(w, http.StatusBadRequest, "invalid_request", "invalid port")
		return
	}
	host := q.Get("host")
	if host == "" {
		host = "127.0.0.1"
	}
	target, err := dialGuest(host, port)
	if err != nil {
		code := "connection_failed"
		if errors.Is(err, syscall.ECONNREFUSED) {
			code = "connection_refused"
		}
		writeErr(w, http.StatusBadGateway, code, "nothing reachable on "+net.JoinHostPort(host, strconv.Itoa(port))+": "+err.Error())
		return
	}
	conn, br, ok := upgrade(w, r, agentapi.UpgradeTCP)
	if !ok {
		target.Close()
		return
	}
	bridge(conn, br, target)
}

type closeWriter interface{ CloseWrite() error }

// bridge copies both ways, half-closing so each side sees EOF, then closes both.
func bridge(client net.Conn, clientR io.Reader, target net.Conn) {
	var wg sync.WaitGroup
	wg.Add(2)
	cp := func(dst net.Conn, src io.Reader) {
		defer wg.Done()
		_, _ = io.Copy(dst, src)
		if cw, ok := dst.(closeWriter); ok {
			_ = cw.CloseWrite()
		} else {
			_ = dst.Close()
		}
	}
	go cp(target, clientR)
	go cp(client, target)
	wg.Wait()
	client.Close()
	target.Close()
}
