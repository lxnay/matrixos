package main

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"
)

var (
	hopByHopHeaders = []string{
		"Connection",
		"Keep-Alive",
		"Proxy-Authenticate",
		"Proxy-Authorization",
		"Proxy-Connection",
		"TE",
		"Trailers",
		"Transfer-Encoding",
		"Upgrade",
	}
	_, cgnatNet, _ = net.ParseCIDR("100.64.0.0/10")
)

// AllowlistProxy is a lightweight loopback HTTP/HTTPS CONNECT proxy that only
// permits egress from the microVM to explicitly allowlisted hostnames (e.g.
// LLM API endpoints), blocking LAN, loopback, CGNAT, and metadata IPs at dial time.
type AllowlistProxy struct {
	allowed         []string
	allowedPorts    map[string]bool
	allowPrivateIPs bool // test-only override for local httptest servers
	ln              net.Listener
	srv             *http.Server
	transport       *http.Transport
	dialer          *net.Dialer

	connsMu sync.Mutex
	closed  bool
	conns   map[net.Conn]struct{}
}

// StartAllowlistProxy starts a proxy bound to 127.0.0.1:0 enforcing allowedHosts.
// Entries may be exact hosts ("api.openai.com") or suffix wildcards (".googleapis.com").
func StartAllowlistProxy(allowedHosts []string) (*AllowlistProxy, error) {
	return startAllowlistProxyWithOpts(allowedHosts, map[string]bool{"443": true, "80": true}, false)
}

func startAllowlistProxyWithOpts(allowedHosts []string, allowedPorts map[string]bool, allowPrivateIPs bool) (*AllowlistProxy, error) {
	cleaned := make([]string, 0, len(allowedHosts))
	for _, h := range allowedHosts {
		h = strings.ToLower(strings.TrimSpace(h))
		if h == "" {
			continue
		}
		if h == "." || strings.ContainsAny(h, "/ \t\r\n:") || strings.HasPrefix(h, "..") {
			return nil, fmt.Errorf("invalid allowlist host %q", h)
		}
		cleaned = append(cleaned, h)
	}
	if len(cleaned) == 0 {
		return nil, fmt.Errorf("allowlist proxy requires at least one allowed host")
	}

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, fmt.Errorf("listen loopback proxy: %w", err)
	}
	p := &AllowlistProxy{
		allowed:         cleaned,
		allowedPorts:    allowedPorts,
		allowPrivateIPs: allowPrivateIPs,
		ln:              ln,
		dialer:          &net.Dialer{Timeout: 15 * time.Second},
		conns:           make(map[net.Conn]struct{}),
	}
	p.transport = &http.Transport{
		Proxy:                 nil,
		DialContext:           p.dialContext,
		ResponseHeaderTimeout: 30 * time.Second,
	}
	p.srv = &http.Server{
		Handler:           p,
		ReadHeaderTimeout: 15 * time.Second,
	}
	go func() { _ = p.srv.Serve(ln) }()
	return p, nil
}

// Port returns the ephemeral TCP port bound on 127.0.0.1.
func (p *AllowlistProxy) Port() int {
	return p.ln.Addr().(*net.TCPAddr).Port
}

// Close shuts down the proxy listener and tears down any active CONNECT tunnels.
func (p *AllowlistProxy) Close() error {
	p.connsMu.Lock()
	p.closed = true
	for c := range p.conns {
		_ = c.Close()
	}
	p.conns = make(map[net.Conn]struct{})
	p.connsMu.Unlock()

	p.transport.CloseIdleConnections()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := p.srv.Shutdown(ctx); err != nil {
		_ = p.srv.Close()
		return err
	}
	return nil
}

func (p *AllowlistProxy) trackConn(c net.Conn) bool {
	p.connsMu.Lock()
	defer p.connsMu.Unlock()
	if p.closed {
		_ = c.Close()
		return false
	}
	p.conns[c] = struct{}{}
	return true
}

func (p *AllowlistProxy) untrackConn(c net.Conn) {
	p.connsMu.Lock()
	delete(p.conns, c)
	p.connsMu.Unlock()
}

func isBlockedIP(ip net.IP) bool {
	if ip == nil || !ip.IsGlobalUnicast() {
		return true
	}
	if ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() || ip.IsMulticast() || ip.IsUnspecified() {
		return true
	}
	if cgnatNet != nil && cgnatNet.Contains(ip) {
		return true
	}
	return false
}

// dialContext resolves host DNS and refuses blocked private/loopback/CGNAT/metadata IPs
// at dial time to prevent DNS rebinding and LAN/metadata SSRF.
func (p *AllowlistProxy) dialContext(ctx context.Context, network, addr string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, fmt.Errorf("invalid dial address %q: %w", addr, err)
	}
	ips, err := net.DefaultResolver.LookupIPAddr(ctx, host)
	if err != nil {
		return nil, err
	}
	var allowedIPs []net.IP
	for _, ipa := range ips {
		if p.allowPrivateIPs || !isBlockedIP(ipa.IP) {
			allowedIPs = append(allowedIPs, ipa.IP)
		}
	}
	if len(allowedIPs) == 0 {
		return nil, fmt.Errorf("all resolved IPs for %q are blocked", host)
	}
	var lastErr error
	for _, ip := range allowedIPs {
		conn, dialErr := p.dialer.DialContext(ctx, network, net.JoinHostPort(ip.String(), port))
		if dialErr == nil {
			return conn, nil
		}
		lastErr = dialErr
	}
	return nil, lastErr
}

func (p *AllowlistProxy) isHostAllowed(hostport string, requirePort bool) bool {
	host, port, err := net.SplitHostPort(hostport)
	if err != nil {
		if requirePort {
			return false
		}
		host = hostport
		port = ""
	}
	host = strings.ToLower(strings.TrimSpace(host))
	if host == "" || strings.ContainsAny(host, ": \t\r\n/") {
		return false
	}
	if requirePort && port == "" {
		return false
	}
	if port != "" && len(p.allowedPorts) > 0 && !p.allowedPorts[port] {
		return false
	}
	for _, rule := range p.allowed {
		if strings.HasPrefix(rule, ".") {
			if strings.HasSuffix(host, rule) && len(host) > len(rule) {
				return true
			}
		} else if host == rule {
			return true
		}
	}
	return false
}

func (p *AllowlistProxy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodConnect {
		p.handleConnect(w, r)
		return
	}
	p.handleHTTP(w, r)
}

func (p *AllowlistProxy) handleConnect(w http.ResponseWriter, r *http.Request) {
	if !p.isHostAllowed(r.Host, true) {
		http.Error(w, "blocked by skill-eval allowlist proxy", http.StatusForbidden)
		return
	}
	upstream, err := p.dialContext(r.Context(), "tcp", r.Host)
	if err != nil {
		http.Error(w, "upstream dial blocked or failed", http.StatusBadGateway)
		return
	}
	hijacker, ok := w.(http.Hijacker)
	if !ok {
		_ = upstream.Close()
		http.Error(w, "hijacking unsupported", http.StatusInternalServerError)
		return
	}
	clientConn, rw, err := hijacker.Hijack()
	if err != nil {
		_ = upstream.Close()
		return
	}
	if !p.trackConn(clientConn) || !p.trackConn(upstream) {
		p.untrackConn(clientConn)
		_ = upstream.Close()
		_ = clientConn.Close()
		return
	}
	defer func() {
		p.untrackConn(upstream)
		p.untrackConn(clientConn)
		_ = upstream.Close()
		_ = clientConn.Close()
	}()

	_, _ = io.WriteString(clientConn, "HTTP/1.1 200 Connection Established\r\n\r\n")
	p.tunnel(clientConn, rw, upstream)
}

func (p *AllowlistProxy) tunnel(clientConn net.Conn, rw *bufio.ReadWriter, upstream net.Conn) {
	var wg sync.WaitGroup
	wg.Add(2)
	closeWrite := func(c net.Conn) {
		if tc, ok := c.(*net.TCPConn); ok {
			_ = tc.CloseWrite()
		}
	}
	go func() {
		defer wg.Done()
		_, _ = io.Copy(upstream, rw.Reader)
		closeWrite(upstream)
	}()
	go func() {
		defer wg.Done()
		_, _ = io.Copy(clientConn, upstream)
		closeWrite(clientConn)
	}()
	wg.Wait()
}

func (p *AllowlistProxy) handleHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Scheme != "" && r.URL.Scheme != "http" && r.URL.Scheme != "https" {
		http.Error(w, "unsupported scheme", http.StatusForbidden)
		return
	}
	targetHost := r.URL.Host
	if targetHost == "" {
		targetHost = r.Host
	}
	if !p.isHostAllowed(targetHost, false) {
		http.Error(w, "blocked by skill-eval allowlist proxy", http.StatusForbidden)
		return
	}

	outReq := r.Clone(r.Context())
	outReq.RequestURI = ""
	if outReq.URL.Scheme == "" {
		outReq.URL.Scheme = "http"
	}
	outReq.URL.Host = targetHost
	outReq.Host = targetHost
	stripHopByHop(outReq.Header)

	resp, err := p.transport.RoundTrip(outReq)
	if err != nil {
		http.Error(w, "upstream request blocked or failed", http.StatusBadGateway)
		return
	}
	defer resp.Body.Close()

	stripHopByHop(resp.Header)
	for k, vals := range resp.Header {
		for _, v := range vals {
			w.Header().Add(k, v)
		}
	}
	w.WriteHeader(resp.StatusCode)
	_, _ = io.Copy(w, resp.Body)
}

func stripHopByHop(h http.Header) {
	for _, connHdr := range h.Values("Connection") {
		for name := range strings.SplitSeq(connHdr, ",") {
			if n := strings.TrimSpace(name); n != "" {
				h.Del(n)
			}
		}
	}
	for _, k := range hopByHopHeaders {
		h.Del(k)
	}
}
