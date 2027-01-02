package main

import (
	"bufio"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

func TestAllowlistProxy_SecurityAndTunneling(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, "upstream-ok")
	}))
	defer upstream.Close()
	upURL, err := url.Parse(upstream.URL)
	if err != nil {
		t.Fatal(err)
	}
	upHost, upPort, _ := net.SplitHostPort(upURL.Host)

	// Default production proxy must block loopback/private IPs even if allowlisted by name/IP.
	prodProxy, err := StartAllowlistProxy([]string{upHost, "localhost", ".example.invalid"})
	if err != nil {
		t.Fatalf("StartAllowlistProxy: %v", err)
	}
	defer func() { _ = prodProxy.Close() }()

	if !prodProxy.isHostAllowed("api.example.invalid:443", true) {
		t.Error("expected suffix match .example.invalid:443 to be allowed")
	}
	if prodProxy.isHostAllowed("api.example.invalid:22", true) {
		t.Error("non-HTTP/HTTPS port :22 must be blocked on CONNECT")
	}
	if prodProxy.isHostAllowed("api.example.invalid:22", false) {
		t.Error("explicit non-HTTP/HTTPS port :22 must also be blocked on plain HTTP")
	}
	if prodProxy.isHostAllowed("foo:80.example.invalid", false) {
		t.Error("malformed host with colon must be blocked")
	}
	if prodProxy.isHostAllowed("example.invalid:443", true) {
		t.Error("bare domain must not match leading-dot suffix rule")
	}
	if _, err := StartAllowlistProxy([]string{"."}); err == nil {
		t.Error("bare dot suffix rule must be rejected")
	}
	for _, blocked := range []string{"127.0.0.1", "10.0.0.1", "169.254.169.254", "100.64.0.1", "255.255.255.255", "::1"} {
		if !isBlockedIP(net.ParseIP(blocked)) {
			t.Errorf("isBlockedIP(%s) = false, want true", blocked)
		}
	}
	if isBlockedIP(net.ParseIP("8.8.8.8")) {
		t.Error("isBlockedIP(8.8.8.8) = true, want false")
	}

	prodProxyURL, _ := url.Parse(fmt.Sprintf("http://127.0.0.1:%d", prodProxy.Port()))
	prodClient := &http.Client{Transport: &http.Transport{Proxy: http.ProxyURL(prodProxyURL)}}
	respBlockedPort, err := prodClient.Get(upstream.URL)
	if err != nil {
		t.Fatalf("prod proxy request errored: %v", err)
	}
	_ = respBlockedPort.Body.Close()
	if respBlockedPort.StatusCode != http.StatusForbidden {
		t.Fatalf("non-80/443 explicit HTTP port should be blocked (403), got %d", respBlockedPort.StatusCode)
	}

	// Even when the port is allowlisted, loopback IP must still be blocked at dial time (502).
	ipBlockProxy, err := startAllowlistProxyWithOpts([]string{upHost}, map[string]bool{upPort: true}, false)
	if err != nil {
		t.Fatalf("startAllowlistProxyWithOpts(ipBlock): %v", err)
	}
	defer func() { _ = ipBlockProxy.Close() }()
	ipBlockURL, _ := url.Parse(fmt.Sprintf("http://127.0.0.1:%d", ipBlockProxy.Port()))
	ipBlockClient := &http.Client{Transport: &http.Transport{Proxy: http.ProxyURL(ipBlockURL)}}
	respBlockedIP, err := ipBlockClient.Get(upstream.URL)
	if err != nil {
		t.Fatalf("ipBlock proxy request errored: %v", err)
	}
	_ = respBlockedIP.Body.Close()
	if respBlockedIP.StatusCode != http.StatusBadGateway {
		t.Fatalf("loopback IP should be blocked at dial time (502), got %d", respBlockedIP.StatusCode)
	}

	// Test proxy allowing loopback + upstream port verifies HTTP, CONNECT, and pipelined reads.
	proxy, err := startAllowlistProxyWithOpts([]string{upHost}, map[string]bool{upPort: true}, true)
	if err != nil {
		t.Fatalf("startAllowlistProxyWithOpts: %v", err)
	}
	defer func() { _ = proxy.Close() }()

	proxyURL, _ := url.Parse(fmt.Sprintf("http://127.0.0.1:%d", proxy.Port()))
	client := &http.Client{Transport: &http.Transport{Proxy: http.ProxyURL(proxyURL)}}

	resp, err := client.Get(upstream.URL)
	if err != nil {
		t.Fatalf("allowed HTTP request failed: %v", err)
	}
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK || string(body) != "upstream-ok" {
		t.Fatalf("got status=%d body=%q, want 200 upstream-ok", resp.StatusCode, string(body))
	}

	blockedResp, err := client.Get("http://services.lan:8080/secret")
	if err != nil {
		t.Fatalf("blocked HTTP request errored: %v", err)
	}
	_ = blockedResp.Body.Close()
	if blockedResp.StatusCode != http.StatusForbidden {
		t.Fatalf("blocked HTTP status = %d, want 403", blockedResp.StatusCode)
	}

	// Blocked CONNECT returns 403.
	conn, err := net.Dial("tcp", fmt.Sprintf("127.0.0.1:%d", proxy.Port()))
	if err != nil {
		t.Fatalf("dial proxy: %v", err)
	}
	defer conn.Close()
	_, _ = io.WriteString(conn, "CONNECT services.lan:443 HTTP/1.1\r\nHost: services.lan:443\r\n\r\n")
	br := bufio.NewReader(conn)
	statusLine, err := br.ReadString('\n')
	if err != nil || !strings.Contains(statusLine, "403") {
		t.Fatalf("blocked CONNECT status = %q err=%v, want 403", statusLine, err)
	}

	// Allowed CONNECT with pipelined HTTP request in the same write preserves buffered bytes.
	conn2, err := net.Dial("tcp", fmt.Sprintf("127.0.0.1:%d", proxy.Port()))
	if err != nil {
		t.Fatalf("dial proxy 2: %v", err)
	}
	defer conn2.Close()
	pipelined := fmt.Sprintf(
		"CONNECT %s HTTP/1.1\r\nHost: %s\r\n\r\nGET / HTTP/1.1\r\nHost: %s\r\nConnection: close\r\n\r\n",
		upURL.Host, upURL.Host, upURL.Host,
	)
	_, _ = io.WriteString(conn2, pipelined)
	br2 := bufio.NewReader(conn2)
	line2, err := br2.ReadString('\n')
	if err != nil || !strings.Contains(line2, "200") {
		t.Fatalf("allowed CONNECT status = %q err=%v, want 200", line2, err)
	}
	for {
		hdr, _ := br2.ReadString('\n')
		if hdr == "\r\n" || hdr == "" {
			break
		}
	}
	tunnelResp, _ := io.ReadAll(br2)
	if !strings.Contains(string(tunnelResp), "upstream-ok") {
		t.Fatalf("pipelined CONNECT tunnel body missing upstream-ok: %q", string(tunnelResp))
	}
}
