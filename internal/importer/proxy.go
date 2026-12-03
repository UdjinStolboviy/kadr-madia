package importer

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"sync"
	"time"
)

// EgressProxy is a loopback HTTP CONNECT proxy that applies the address policy
// of Fetcher to a tool Kadr does not control (yt-dlp). Every tunnel target is
// resolved here, every address is checked with IsBlocked, the connection is made
// to the verified IP, and only ports 80 and 443 are allowed. Plain (non-CONNECT)
// proxying is refused: all supported sites use HTTPS.
type EgressProxy struct {
	// Resolver overrides DNS (tests).
	Resolver interface {
		LookupNetIP(ctx context.Context, network, host string) ([]netip.Addr, error)
	}
	// AllowAddr can permit otherwise blocked addresses (tests only).
	AllowAddr func(netip.Addr) bool
	// AllowAnyPort lifts the 80/443 restriction (tests only).
	AllowAnyPort bool

	srv   *http.Server
	ln    net.Listener
	token string
	mu    sync.Mutex
	conns map[net.Conn]struct{}
	// Dials records every attempted target, allowed or not (diagnostics, tests).
	dials []string
}

// Clone returns a fresh proxy carrying only the configuration of p, so one
// template can start a proxy per job. A nil p clones to the defaults.
func (p *EgressProxy) Clone() *EgressProxy {
	if p == nil {
		return &EgressProxy{}
	}
	return &EgressProxy{Resolver: p.Resolver, AllowAddr: p.AllowAddr, AllowAnyPort: p.AllowAnyPort}
}

// StartEgressProxy listens on 127.0.0.1 with a random port and a one-time token.
func StartEgressProxy(p *EgressProxy) (*EgressProxy, error) {
	var raw [16]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return nil, err
	}
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	p.ln, p.token, p.conns = ln, hex.EncodeToString(raw[:]), map[net.Conn]struct{}{}
	p.srv = &http.Server{Handler: http.HandlerFunc(p.serve), ReadHeaderTimeout: 15 * time.Second}
	go func() { _ = p.srv.Serve(ln) }()
	return p, nil
}

// URL is the value for yt-dlp's --proxy, credentials included.
func (p *EgressProxy) URL() string {
	return fmt.Sprintf("http://job:%s@%s", p.token, p.ln.Addr().String())
}

// Addr is the listening address.
func (p *EgressProxy) Addr() string { return p.ln.Addr().String() }

// Token is the proxy credential (the password of URL()).
func (p *EgressProxy) Token() string { return p.token }

// Dials returns the targets requested so far.
func (p *EgressProxy) Dials() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]string(nil), p.dials...)
}

// Close stops the proxy and cuts every open tunnel.
func (p *EgressProxy) Close() {
	_ = p.srv.Close()
	p.mu.Lock()
	for c := range p.conns {
		_ = c.Close()
	}
	p.mu.Unlock()
}

func (p *EgressProxy) authorized(r *http.Request) bool {
	h := r.Header.Get("Proxy-Authorization")
	const prefix = "Basic "
	if len(h) <= len(prefix) || h[:len(prefix)] != prefix {
		return false
	}
	b, err := base64.StdEncoding.DecodeString(h[len(prefix):])
	if err != nil {
		return false
	}
	return subtle.ConstantTimeCompare(b, []byte("job:"+p.token)) == 1
}

func (p *EgressProxy) serve(w http.ResponseWriter, r *http.Request) {
	if !p.authorized(r) {
		w.Header().Set("Proxy-Authenticate", `Basic realm="kadr"`)
		http.Error(w, "proxy authentication required", http.StatusProxyAuthRequired)
		return
	}
	if r.Method != http.MethodConnect {
		http.Error(w, "only CONNECT is supported", http.StatusMethodNotAllowed)
		return
	}
	target := r.Host
	p.mu.Lock()
	p.dials = append(p.dials, target)
	p.mu.Unlock()
	upstream, err := p.dial(r.Context(), target)
	if err != nil {
		status := http.StatusBadGateway
		if errors.Is(err, ErrBlockedAddress) || errors.Is(err, ErrBadURL) {
			status = http.StatusForbidden
		}
		http.Error(w, "kadr egress: "+err.Error(), status)
		return
	}
	hj, ok := w.(http.Hijacker)
	if !ok {
		upstream.Close()
		http.Error(w, "cannot hijack", http.StatusInternalServerError)
		return
	}
	client, _, err := hj.Hijack()
	if err != nil {
		upstream.Close()
		return
	}
	p.mu.Lock()
	p.conns[client], p.conns[upstream] = struct{}{}, struct{}{}
	p.mu.Unlock()
	_, _ = client.Write([]byte("HTTP/1.1 200 Connection Established\r\n\r\n"))
	done := make(chan struct{}, 2)
	pipe := func(dst, src net.Conn) {
		_, _ = io.Copy(dst, src)
		if tc, ok := dst.(*net.TCPConn); ok {
			_ = tc.CloseWrite()
		}
		done <- struct{}{}
	}
	go pipe(upstream, client)
	go pipe(client, upstream)
	<-done
	<-done
	client.Close()
	upstream.Close()
	p.mu.Lock()
	delete(p.conns, client)
	delete(p.conns, upstream)
	p.mu.Unlock()
}

func (p *EgressProxy) dial(ctx context.Context, target string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(target)
	if err != nil {
		return nil, fmt.Errorf("%w: %q", ErrBadURL, target)
	}
	if !p.AllowAnyPort && port != "443" && port != "80" {
		return nil, fmt.Errorf("%w: port %s is not allowed", ErrBadURL, port)
	}
	var ips []netip.Addr
	if ip, perr := netip.ParseAddr(host); perr == nil {
		ips = []netip.Addr{ip}
	} else if p.Resolver != nil {
		if ips, err = p.Resolver.LookupNetIP(ctx, "ip", host); err != nil {
			return nil, err
		}
	} else if ips, err = net.DefaultResolver.LookupNetIP(ctx, "ip", host); err != nil {
		return nil, err
	}
	if len(ips) == 0 {
		return nil, fmt.Errorf("importer: %s did not resolve", host)
	}
	for _, ip := range ips {
		if IsBlocked(ip) && (p.AllowAddr == nil || !p.AllowAddr(ip)) {
			return nil, fmt.Errorf("%w: %s resolves to %s", ErrBlockedAddress, host, ip)
		}
	}
	d := net.Dialer{Timeout: 15 * time.Second}
	var last error
	for _, ip := range ips {
		c, err := d.DialContext(ctx, "tcp", net.JoinHostPort(ip.String(), port))
		if err == nil {
			return c, nil
		}
		last = err
	}
	return nil, last
}
