package netpol

import (
	"bufio"
	"context"
	"net"
	"net/netip"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/miekg/dns"
)

// SourceResolver is the part of Manager the DNS proxy uses.
type SourceResolver interface {
	LookupSource(netip.Addr) (SourcePolicy, bool)
	Learn(ctx context.Context, sandboxID string, addrs []netip.Addr, ttl time.Duration) error
}

// DNSProxy answers guest DNS queries. All guest traffic to port 53 is redirected to it by
// nftables, so a guest cannot bypass it by picking another resolver.
//
//   - open: forwards every query.
//   - deny: refuses every query (hosts like ship.internal come from /etc/hosts).
//   - allow: forwards only names on the allow list and adds the A/AAAA answers to the
//     sandbox's nftables sets before replying; other names get REFUSED.
//
// Queries from addresses that are not sandboxes are refused.
type DNSProxy struct {
	addr     string
	upstream []string
	src      SourceResolver
	client   *dns.Client
	tcp      *dns.Client

	mu      sync.Mutex
	servers []*dns.Server
}

func NewDNSProxy(addr string, upstream []string, src SourceResolver) *DNSProxy {
	ups := make([]string, 0, len(upstream))
	for _, u := range upstream {
		if _, _, err := net.SplitHostPort(u); err != nil {
			u = net.JoinHostPort(u, "53")
		}
		ups = append(ups, u)
	}
	return &DNSProxy{
		addr: addr, upstream: ups, src: src,
		client: &dns.Client{Net: "udp", Timeout: 3 * time.Second},
		tcp:    &dns.Client{Net: "tcp", Timeout: 5 * time.Second},
	}
}

// Start listens on UDP and TCP. It returns when both sockets are bound.
func (p *DNSProxy) Start() error {
	for _, n := range []string{"udp", "tcp"} {
		ready := make(chan error, 1)
		srv := &dns.Server{Addr: p.addr, Net: n, Handler: p, NotifyStartedFunc: func() { ready <- nil }}
		go func() {
			if err := srv.ListenAndServe(); err != nil {
				select {
				case ready <- err:
				default:
				}
			}
		}()
		if err := <-ready; err != nil {
			p.Stop()
			return err
		}
		p.mu.Lock()
		p.servers = append(p.servers, srv)
		p.mu.Unlock()
	}
	return nil
}

func (p *DNSProxy) Stop() error {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, s := range p.servers {
		_ = s.Shutdown()
	}
	p.servers = nil
	return nil
}

func (p *DNSProxy) ServeDNS(w dns.ResponseWriter, req *dns.Msg) {
	resp := p.Resolve(context.Background(), remoteAddr(w.RemoteAddr()), req, w.RemoteAddr().Network() == "tcp")
	_ = w.WriteMsg(resp)
}

func remoteAddr(a net.Addr) netip.Addr {
	if ap, err := netip.ParseAddrPort(a.String()); err == nil {
		return ap.Addr().Unmap()
	}
	return netip.Addr{}
}

// Resolve handles one query from src (exported for tests).
func (p *DNSProxy) Resolve(ctx context.Context, src netip.Addr, req *dns.Msg, overTCP bool) *dns.Msg {
	sp, ok := p.src.LookupSource(src)
	if !ok || len(req.Question) != 1 {
		return refuse(req)
	}
	q := req.Question[0]
	switch sp.Mode {
	case ModeDeny:
		return refuse(req)
	case ModeAllow:
		if !sp.Domains.Match(q.Name) {
			return refuse(req)
		}
	}
	resp, err := p.forward(ctx, req, overTCP)
	if err != nil || resp == nil {
		m := new(dns.Msg)
		m.SetRcode(req, dns.RcodeServerFailure)
		return m
	}
	if sp.Mode == ModeAllow {
		addrs, ttl := answerAddrs(resp)
		if len(addrs) > 0 {
			if err := p.src.Learn(ctx, sp.SandboxID, addrs, ttl); err != nil {
				m := new(dns.Msg)
				m.SetRcode(req, dns.RcodeServerFailure)
				return m
			}
		}
	}
	resp.Id = req.Id
	return resp
}

func (p *DNSProxy) forward(ctx context.Context, req *dns.Msg, overTCP bool) (*dns.Msg, error) {
	var lastErr error
	for _, up := range p.upstream {
		c := p.client
		if overTCP {
			c = p.tcp
		}
		resp, _, err := c.ExchangeContext(ctx, req, up)
		if err == nil && resp != nil && resp.Truncated && !overTCP {
			resp, _, err = p.tcp.ExchangeContext(ctx, req, up)
		}
		if err == nil {
			return resp, nil
		}
		lastErr = err
	}
	return nil, lastErr
}

func refuse(req *dns.Msg) *dns.Msg {
	m := new(dns.Msg)
	m.SetRcode(req, dns.RcodeRefused)
	return m
}

// answerAddrs returns the A and AAAA records of an answer (CNAME targets included, as
// resolvers return the whole chain) and the smallest TTL.
func answerAddrs(m *dns.Msg) ([]netip.Addr, time.Duration) {
	var out []netip.Addr
	minTTL := uint32(0)
	for _, rr := range m.Answer {
		var ip net.IP
		switch r := rr.(type) {
		case *dns.A:
			ip = r.A
		case *dns.AAAA:
			ip = r.AAAA
		default:
			continue
		}
		a, ok := netip.AddrFromSlice(ip)
		if !ok {
			continue
		}
		out = append(out, a.Unmap())
		if ttl := rr.Header().Ttl; minTTL == 0 || ttl < minTTL {
			minTTL = ttl
		}
	}
	return out, time.Duration(minTTL) * time.Second
}

// SystemResolvers returns the host's upstream resolvers: systemd-resolved's real upstream
// list when present (not the 127.0.0.53 stub), else /etc/resolv.conf, else 1.1.1.1.
func SystemResolvers() []string {
	for _, f := range []string{"/run/systemd/resolve/resolv.conf", "/etc/resolv.conf"} {
		if ns := readNameservers(f); len(ns) > 0 {
			return ns
		}
	}
	return []string{"1.1.1.1", "9.9.9.9"}
}

func readNameservers(path string) []string {
	f, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer f.Close()
	var out []string
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		fields := strings.Fields(sc.Text())
		if len(fields) >= 2 && fields[0] == "nameserver" {
			out = append(out, fields[1])
		}
	}
	return out
}
