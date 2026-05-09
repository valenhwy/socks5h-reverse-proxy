package reverseproxy

import (
	"bufio"
	"bytes"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"socks5h_reverse_proxy/internal/config"
	"socks5h_reverse_proxy/internal/logging"
	"socks5h_reverse_proxy/internal/proxygroup"
	"socks5h_reverse_proxy/internal/stats"
)

type fakeSocks struct {
	ln      net.Listener
	targets chan string
}

func newFakeSocks(t *testing.T) *fakeSocks {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	fs := &fakeSocks{ln: ln, targets: make(chan string, 20)}
	go fs.serve()
	t.Cleanup(func() { _ = ln.Close() })
	return fs
}

func (f *fakeSocks) addr() string {
	return f.ln.Addr().String()
}

func (f *fakeSocks) serve() {
	for {
		conn, err := f.ln.Accept()
		if err != nil {
			return
		}
		go f.handle(conn)
	}
}

func (f *fakeSocks) handle(client net.Conn) {
	defer client.Close()
	br := bufio.NewReader(client)
	head := make([]byte, 2)
	if _, err := io.ReadFull(br, head); err != nil {
		return
	}
	methods := make([]byte, int(head[1]))
	if _, err := io.ReadFull(br, methods); err != nil {
		return
	}
	_, _ = client.Write([]byte{0x05, 0x00})
	req := make([]byte, 4)
	if _, err := io.ReadFull(br, req); err != nil {
		return
	}
	var host string
	switch req[3] {
	case 0x01:
		ip := make([]byte, 4)
		_, _ = io.ReadFull(br, ip)
		host = net.IP(ip).String()
	case 0x03:
		l, _ := br.ReadByte()
		name := make([]byte, int(l))
		_, _ = io.ReadFull(br, name)
		host = string(name)
	case 0x04:
		ip := make([]byte, 16)
		_, _ = io.ReadFull(br, ip)
		host = net.IP(ip).String()
	default:
		return
	}
	portBytes := make([]byte, 2)
	_, _ = io.ReadFull(br, portBytes)
	port := binary.BigEndian.Uint16(portBytes)
	f.targets <- host + ":" + strconv.Itoa(int(port))
	dialHost := host
	if host == "example.test" {
		dialHost = "127.0.0.1"
	}
	if host == "ipinfo.test" {
		dialHost = "127.0.0.1"
	}
	upstream, err := net.Dial("tcp", net.JoinHostPort(dialHost, strconv.Itoa(int(port))))
	if err != nil {
		_, _ = client.Write([]byte{0x05, 0x01, 0x00, 0x01, 0, 0, 0, 0, 0, 0})
		return
	}
	defer upstream.Close()
	_, _ = client.Write([]byte{0x05, 0x00, 0x00, 0x01, 0, 0, 0, 0, 0, 0})
	go io.Copy(upstream, br)
	_, _ = io.Copy(client, upstream)
}

func testHandler(t *testing.T, route config.RouteConfig, socksAddr string) (*Handler, *proxygroup.Manager, *stats.Store) {
	t.Helper()
	cfg := &config.Config{
		Server:       config.ServerConfig{DefaultHealthCheck: "hc", HealthCheckIntervalSeconds: 300, MaxRequestBodyBytes: 1024, ReadHeaderTimeoutSeconds: 1, IdleTimeoutSeconds: 1, MaxHeaderBytes: 1 << 20},
		Admin:        config.AdminConfig{Enabled: false, LoginMaxFailures: 5, LoginLockoutSeconds: 300},
		Stats:        config.StatsConfig{RetentionHours: 48, BucketMinutes: 60},
		HealthChecks: []config.HealthCheckConfig{{Name: "hc", URL: "http://example.test/health", Method: "GET", ExpectedStatus: []int{200}, TimeoutMS: 1000, FailThreshold: 2, SuccessThreshold: 2}},
		ProxyGroups:  []config.ProxyGroupConfig{{Name: "g", Strategy: config.StrategyWeightedRandom, Proxies: []config.ProxyConfig{{Name: "p", Address: socksAddr, Weight: 1}}}},
		Routes:       []config.RouteConfig{route},
	}
	config.ApplyDefaults(cfg)
	m, err := proxygroup.NewManager(cfg)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range m.AllProxies() {
		p.SetAvailable(true)
	}
	store := stats.New(48)
	h, err := NewHandler(cfg.Routes[0], m.Group("g"), store, logging.New(nil, []string{"key"}), cfg.Server.MaxRequestBodyBytes, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	return h, m, store
}

func routeFor(upstreamURL string) config.RouteConfig {
	return config.RouteConfig{
		Name:                   "r",
		Listen:                 "127.0.0.1:0",
		Target:                 upstreamURL + "/base",
		ProxyGroup:             "g",
		HostHeader:             "upstream.local",
		SNI:                    "upstream.local",
		AllowedMethods:         []string{"GET", "POST"},
		AllowedPathPrefixes:    []string{"/v1/"},
		Headers:                map[string]string{"X-Injected": "yes"},
		HeaderMode:             "override",
		TimeoutMS:              2000,
		StreamingIdleTimeoutMS: 2000,
		MaxConcurrentRequests:  0,
		Streaming:              true,
	}
}

func TestUpstreamURLAndHopHeaders(t *testing.T) {
	got := UpstreamURLForTest(config.RouteConfig{Target: "https://api.example.com/base"}, "/v1/test?debug=1")
	if got != "https://api.example.com/base/v1/test?debug=1" {
		t.Fatalf("unexpected upstream url: %s", got)
	}
	h := http.Header{"Connection": {"X-Remove, keep-alive"}, "X-Remove": {"1"}, "Keep-Alive": {"1"}, "X-Keep": {"1"}}
	RemoveHopByHopForTest(h)
	if h.Get("X-Remove") != "" || h.Get("Keep-Alive") != "" || h.Get("X-Keep") != "1" {
		t.Fatalf("hop header removal failed: %#v", h)
	}
}

func TestReverseProxyForwardsThroughSocks5H(t *testing.T) {
	fs := newFakeSocks(t)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if r.URL.Path != "/base/v1/test" || r.URL.RawQuery != "a=1" {
			t.Fatalf("bad upstream url: %s?%s", r.URL.Path, r.URL.RawQuery)
		}
		if r.Host != "upstream.local" || r.Header.Get("X-Injected") != "yes" || r.Header.Get("X-Client") != "ok" {
			t.Fatalf("headers not forwarded/overridden: host=%s headers=%v", r.Host, r.Header)
		}
		if string(body) != "hello" {
			t.Fatalf("bad body: %q", body)
		}
		w.Header().Set("X-Upstream", "seen")
		_, _ = w.Write([]byte("done"))
	}))
	defer upstream.Close()
	_, port, _ := net.SplitHostPort(strings.TrimPrefix(upstream.URL, "http://"))
	h, _, store := testHandler(t, routeFor("http://example.test:"+port), fs.addr())
	req := httptest.NewRequest(http.MethodPost, "http://proxy/v1/test?a=1", strings.NewReader("hello"))
	req.Header.Set("X-Client", "ok")
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, req)
	if rr.Code != http.StatusOK || rr.Body.String() != "done" || rr.Header().Get("X-Upstream") != "seen" {
		t.Fatalf("bad response: code=%d body=%q headers=%v", rr.Code, rr.Body.String(), rr.Header())
	}
	select {
	case target := <-fs.targets:
		if target != "example.test:"+port {
			t.Fatalf("expected SOCKS target hostname, got %s", target)
		}
	case <-time.After(time.Second):
		t.Fatal("missing socks target")
	}
	if total := store.Totals(); total.RequestCount != 1 || total.SuccessCount != 1 {
		t.Fatalf("stats not recorded: %+v", total)
	}
}

func TestDebugHeaderReturnsPublicIPAndProxyInfo(t *testing.T) {
	oldDebugURL := debugIPURL
	t.Cleanup(func() { debugIPURL = oldDebugURL })
	fs := newFakeSocks(t)
	ipinfo := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/ip" {
			t.Fatalf("unexpected debug path: %s", r.URL.Path)
		}
		if r.Header.Get("Authorization") != "" || r.Header.Get("X-Injected") != "" {
			t.Fatalf("debug request leaked route headers: %v", r.Header)
		}
		_, _ = w.Write([]byte("203.0.113.10\n"))
	}))
	defer ipinfo.Close()
	_, port, _ := net.SplitHostPort(strings.TrimPrefix(ipinfo.URL, "http://"))
	debugIPURL = "http://ipinfo.test:" + port + "/ip"

	h, _, store := testHandler(t, routeFor("http://example.test:80"), fs.addr())
	req := httptest.NewRequest(http.MethodDelete, "http://proxy/not-allowed", strings.NewReader("ignored"))
	req.Header.Set("X-SRP-Debug-IP", "1")
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d body=%s", rr.Code, rr.Body.String())
	}
	var got struct {
		PublicIP string `json:"public_ip"`
		Proxy    struct {
			Name    string `json:"name"`
			Address string `json:"address"`
		} `json:"proxy"`
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got.PublicIP != "203.0.113.10" || got.Proxy.Name != "p" || got.Proxy.Address != fs.addr() {
		t.Fatalf("unexpected debug payload: %+v", got)
	}
	select {
	case target := <-fs.targets:
		if target != "ipinfo.test:"+port {
			t.Fatalf("expected debug request through SOCKS to ipinfo, got %s", target)
		}
	case <-time.After(time.Second):
		t.Fatal("missing socks target")
	}
	if total := store.Totals(); total.RequestCount != 1 || total.SuccessCount != 1 {
		t.Fatalf("debug request not recorded as success: %+v", total)
	}
}

func TestDebugHeaderRequiresConfiguredValue(t *testing.T) {
	fs := newFakeSocks(t)
	h, _, _ := testHandler(t, routeFor("http://example.test:80"), fs.addr())
	req := httptest.NewRequest(http.MethodDelete, "http://proxy/not-allowed", nil)
	req.Header.Set("X-SRP-Debug-IP", "wrong")
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, req)
	if rr.Code != http.StatusMethodNotAllowed {
		t.Fatalf("expected normal route validation when debug value mismatches, got %d", rr.Code)
	}
}

func TestWebSocketUpgradeProxiesBidirectionalTraffic(t *testing.T) {
	fs := newFakeSocks(t)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/base/v1/realtime" || r.URL.RawQuery != "model=test" {
			t.Fatalf("bad websocket upstream url: %s?%s", r.URL.Path, r.URL.RawQuery)
		}
		if r.Host != "upstream.local" || r.Header.Get("X-Injected") != "yes" {
			t.Fatalf("websocket headers not forwarded/overridden: host=%s headers=%v", r.Host, r.Header)
		}
		if !isWebSocketUpgrade(r) {
			t.Fatalf("missing websocket upgrade headers: %v", r.Header)
		}
		hijacker := w.(http.Hijacker)
		conn, rw, err := hijacker.Hijack()
		if err != nil {
			t.Errorf("hijack failed: %v", err)
			return
		}
		defer conn.Close()
		_, _ = rw.WriteString("HTTP/1.1 101 Switching Protocols\r\n")
		_, _ = rw.WriteString("Connection: Upgrade\r\n")
		_, _ = rw.WriteString("Upgrade: websocket\r\n")
		_, _ = rw.WriteString("X-Request-Id: ws-upstream-1\r\n")
		_, _ = rw.WriteString("\r\n")
		if err := rw.Flush(); err != nil {
			t.Errorf("flush failed: %v", err)
			return
		}
		line, err := rw.ReadString('\n')
		if err != nil {
			t.Errorf("upstream read failed: %v", err)
			return
		}
		_, _ = rw.WriteString("echo:" + line)
		_ = rw.Flush()
	}))
	defer upstream.Close()
	_, port, _ := net.SplitHostPort(strings.TrimPrefix(upstream.URL, "http://"))
	h, _, store := testHandler(t, routeFor("http://example.test:"+port), fs.addr())
	server := httptest.NewServer(h)
	defer server.Close()

	conn, err := net.Dial("tcp", strings.TrimPrefix(server.URL, "http://"))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	_, _ = fmt.Fprintf(conn, "GET /v1/realtime?model=test HTTP/1.1\r\n")
	_, _ = fmt.Fprintf(conn, "Host: proxy.local\r\n")
	_, _ = fmt.Fprintf(conn, "Connection: Upgrade\r\n")
	_, _ = fmt.Fprintf(conn, "Upgrade: websocket\r\n")
	_, _ = fmt.Fprintf(conn, "Sec-WebSocket-Key: test-key\r\n")
	_, _ = fmt.Fprintf(conn, "Sec-WebSocket-Version: 13\r\n")
	_, _ = fmt.Fprintf(conn, "\r\n")
	reader := bufio.NewReader(conn)
	resp, err := http.ReadResponse(reader, nil)
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusSwitchingProtocols {
		t.Fatalf("expected 101, got %d", resp.StatusCode)
	}
	if resp.Header.Get("X-Request-Id") != "ws-upstream-1" {
		t.Fatalf("missing upstream header on websocket response: %v", resp.Header)
	}
	_, _ = fmt.Fprintf(conn, "ping\n")
	line, err := reader.ReadString('\n')
	if err != nil {
		t.Fatal(err)
	}
	if line != "echo:ping\n" {
		t.Fatalf("unexpected websocket tunnel echo: %q", line)
	}
	_ = conn.Close()
	select {
	case target := <-fs.targets:
		if target != "example.test:"+port {
			t.Fatalf("expected websocket SOCKS target hostname, got %s", target)
		}
	case <-time.After(time.Second):
		t.Fatal("missing socks target")
	}
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		if total := store.Totals(); total.RequestCount == 1 && total.SuccessCount == 1 && total.Status1xxCount == 1 {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("websocket stats not recorded: %+v", store.Totals())
}

func TestReverseProxyReusesTransportConnections(t *testing.T) {
	fs := newFakeSocks(t)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("ok"))
	}))
	defer upstream.Close()
	_, port, _ := net.SplitHostPort(strings.TrimPrefix(upstream.URL, "http://"))
	h, _, _ := testHandler(t, routeFor("http://example.test:"+port), fs.addr())
	for i := 0; i < 2; i++ {
		rr := httptest.NewRecorder()
		h.ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "http://proxy/v1/test", nil))
		if rr.Code != http.StatusOK {
			t.Fatalf("request %d failed: %d", i, rr.Code)
		}
	}
	if got := drainTargets(fs.targets); got != 1 {
		t.Fatalf("expected one SOCKS CONNECT after connection reuse, got %d", got)
	}
	h.CloseIdleConnections()
}

func TestReverseProxyStreamsResponse(t *testing.T) {
	fs := newFakeSocks(t)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		flusher := w.(http.Flusher)
		_, _ = w.Write([]byte("data: one\n\n"))
		flusher.Flush()
		time.Sleep(100 * time.Millisecond)
		_, _ = w.Write([]byte("data: two\n\n"))
		flusher.Flush()
	}))
	defer upstream.Close()
	_, port, _ := net.SplitHostPort(strings.TrimPrefix(upstream.URL, "http://"))
	h, _, _ := testHandler(t, routeFor("http://example.test:"+port), fs.addr())
	server := httptest.NewServer(h)
	defer server.Close()
	resp, err := http.Get(server.URL + "/v1/stream")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	reader := bufio.NewReader(resp.Body)
	line, err := reader.ReadString('\n')
	if err != nil {
		t.Fatal(err)
	}
	if line != "data: one\n" {
		t.Fatalf("unexpected first streamed line: %q", line)
	}
	rest, _ := io.ReadAll(reader)
	if !strings.Contains(string(rest), "data: two") {
		t.Fatalf("missing second chunk: %q", rest)
	}
}

func TestStreamingSurvivesTotalTimeoutWhenDataKeepsFlowing(t *testing.T) {
	fs := newFakeSocks(t)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		flusher := w.(http.Flusher)
		for _, chunk := range []string{"data: one\n\n", "data: two\n\n", "data: three\n\n"} {
			_, _ = w.Write([]byte(chunk))
			flusher.Flush()
			time.Sleep(80 * time.Millisecond)
		}
	}))
	defer upstream.Close()
	_, port, _ := net.SplitHostPort(strings.TrimPrefix(upstream.URL, "http://"))
	route := routeFor("http://example.test:" + port)
	route.TimeoutMS = 50
	route.StreamingIdleTimeoutMS = 500
	h, _, _ := testHandler(t, route, fs.addr())
	server := httptest.NewServer(h)
	defer server.Close()
	resp, err := http.Get(server.URL + "/v1/stream")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(body), "data: three") {
		t.Fatalf("stream was cut off by total timeout: %q", body)
	}
}

func TestStreamingIdleTimeoutStopsStalledUpstream(t *testing.T) {
	fs := newFakeSocks(t)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		flusher := w.(http.Flusher)
		_, _ = w.Write([]byte("data: first\n\n"))
		flusher.Flush()
		time.Sleep(time.Second)
	}))
	defer upstream.Close()
	_, port, _ := net.SplitHostPort(strings.TrimPrefix(upstream.URL, "http://"))
	route := routeFor("http://example.test:" + port)
	route.StreamingIdleTimeoutMS = 100
	h, _, store := testHandler(t, route, fs.addr())
	start := time.Now()
	server := httptest.NewServer(h)
	defer server.Close()
	resp, err := http.Get(server.URL + "/v1/stream")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	_, _ = io.ReadAll(resp.Body)
	if elapsed := time.Since(start); elapsed > 800*time.Millisecond {
		t.Fatalf("idle timeout took too long: %s", elapsed)
	}
	if total := store.Totals(); total.TimeoutCount != 1 {
		t.Fatalf("timeout not recorded: %+v", total)
	}
}

func TestClientDisconnectCancelsStreamingUpstream(t *testing.T) {
	fs := newFakeSocks(t)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		flusher := w.(http.Flusher)
		for i := 0; i < 100; i++ {
			if _, err := w.Write([]byte("data: first\n\n")); err != nil {
				return
			}
			flusher.Flush()
			time.Sleep(10 * time.Millisecond)
		}
	}))
	defer upstream.CloseClientConnections()
	defer upstream.Close()
	_, port, _ := net.SplitHostPort(strings.TrimPrefix(upstream.URL, "http://"))
	h, _, store := testHandler(t, routeFor("http://example.test:"+port), fs.addr())
	server := httptest.NewServer(h)
	defer server.CloseClientConnections()
	defer server.Close()
	resp, err := http.Get(server.URL + "/v1/stream")
	if err != nil {
		t.Fatal(err)
	}
	reader := bufio.NewReader(resp.Body)
	if _, err := reader.ReadString('\n'); err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if total := store.Totals(); total.FailureCount == 1 {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("client disconnect was not recorded as failed transfer: %+v", store.Totals())
}

func TestReverseProxyRejectsUnavailableMethodPathAndLargeBody(t *testing.T) {
	fs := newFakeSocks(t)
	h, m, _ := testHandler(t, routeFor("http://example.test:80"), fs.addr())
	m.AllProxies()[0].SetAvailable(false)
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "http://proxy/v1/test", nil))
	if rr.Code != http.StatusServiceUnavailable {
		t.Fatalf("expected 503, got %d", rr.Code)
	}
	m.AllProxies()[0].SetAvailable(true)
	rr = httptest.NewRecorder()
	h.ServeHTTP(rr, httptest.NewRequest(http.MethodDelete, "http://proxy/v1/test", nil))
	if rr.Code != http.StatusMethodNotAllowed {
		t.Fatalf("expected 405, got %d", rr.Code)
	}
	rr = httptest.NewRecorder()
	h.ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "http://proxy/bad", nil))
	if rr.Code != http.StatusNotFound {
		t.Fatalf("expected 404, got %d", rr.Code)
	}
	rr = httptest.NewRecorder()
	h.ServeHTTP(rr, httptest.NewRequest(http.MethodPost, "http://proxy/v1/test", strings.NewReader(strings.Repeat("x", 2048))))
	if rr.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("expected 413, got %d body=%s", rr.Code, rr.Body.String())
	}
}

func TestChunkedBodyTooLargeDoesNotReachUpstream(t *testing.T) {
	fs := newFakeSocks(t)
	reached := make(chan struct{}, 1)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reached <- struct{}{}
		_, _ = io.Copy(io.Discard, r.Body)
		_, _ = w.Write([]byte("unexpected"))
	}))
	defer upstream.Close()
	_, port, _ := net.SplitHostPort(strings.TrimPrefix(upstream.URL, "http://"))
	h, _, _ := testHandler(t, routeFor("http://example.test:"+port), fs.addr())
	req := httptest.NewRequest(http.MethodPost, "http://proxy/v1/test", unknownLengthReader{Reader: bytes.NewBufferString(strings.Repeat("x", 2048))})
	req.ContentLength = -1
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, req)
	if rr.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("expected 413, got %d body=%s", rr.Code, rr.Body.String())
	}
	select {
	case <-reached:
		t.Fatal("upstream received oversized chunked body")
	case <-time.After(100 * time.Millisecond):
	}
	if got := drainTargets(fs.targets); got != 0 {
		t.Fatalf("expected no SOCKS connection for oversized body, got %d", got)
	}
}

func TestReverseProxyPassesUpstream429Headers(t *testing.T) {
	fs := newFakeSocks(t)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Retry-After", "30")
		http.Error(w, "rate limited", http.StatusTooManyRequests)
	}))
	defer upstream.Close()
	_, port, _ := net.SplitHostPort(strings.TrimPrefix(upstream.URL, "http://"))
	h, _, _ := testHandler(t, routeFor("http://example.test:"+port), fs.addr())
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "http://proxy/v1/test", nil))
	if rr.Code != http.StatusTooManyRequests || rr.Header().Get("Retry-After") != "30" {
		t.Fatalf("429 not passed through: code=%d headers=%v", rr.Code, rr.Header())
	}
}

func TestUpstreamRequestIDRecordedInLog(t *testing.T) {
	fs := newFakeSocks(t)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Request-Id", "req-upstream-1")
		_, _ = w.Write([]byte("ok"))
	}))
	defer upstream.Close()
	_, port, _ := net.SplitHostPort(strings.TrimPrefix(upstream.URL, "http://"))
	var logs bytes.Buffer
	cfg := &config.Config{
		Server:       config.ServerConfig{DefaultHealthCheck: "hc", HealthCheckIntervalSeconds: 300, MaxRequestBodyBytes: 1024, ReadHeaderTimeoutSeconds: 1, IdleTimeoutSeconds: 1, MaxHeaderBytes: 1 << 20},
		Admin:        config.AdminConfig{Enabled: false, LoginMaxFailures: 5, LoginLockoutSeconds: 300},
		Stats:        config.StatsConfig{RetentionHours: 48, BucketMinutes: 60},
		HealthChecks: []config.HealthCheckConfig{{Name: "hc", URL: "http://example.test/health", Method: "GET", ExpectedStatus: []int{200}, TimeoutMS: 1000, FailThreshold: 2, SuccessThreshold: 2}},
		ProxyGroups:  []config.ProxyGroupConfig{{Name: "g", Strategy: config.StrategyWeightedRandom, Proxies: []config.ProxyConfig{{Name: "p", Address: fs.addr(), Weight: 1}}}},
		Routes:       []config.RouteConfig{routeFor("http://example.test:" + port)},
	}
	config.ApplyDefaults(cfg)
	m, err := proxygroup.NewManager(cfg)
	if err != nil {
		t.Fatal(err)
	}
	m.AllProxies()[0].SetAvailable(true)
	h, err := NewHandler(cfg.Routes[0], m.Group("g"), stats.New(48), logging.NewWithWriter(nil, []string{"key"}, &logs), cfg.Server.MaxRequestBodyBytes, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "http://proxy/v1/test", nil))
	if rr.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", rr.Code)
	}
	var entry map[string]any
	if err := json.Unmarshal(bytes.TrimSpace(logs.Bytes()), &entry); err != nil {
		t.Fatalf("bad json log %q: %v", logs.String(), err)
	}
	if entry["upstream_request_id"] != "req-upstream-1" {
		t.Fatalf("missing upstream request id in log: %#v", entry)
	}
}

type unknownLengthReader struct {
	io.Reader
}

func drainTargets(ch <-chan string) int {
	count := 0
	for {
		select {
		case <-ch:
			count++
		default:
			return count
		}
	}
}
