package reverseproxy

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"socks5h_reverse_proxy/internal/config"
	"socks5h_reverse_proxy/internal/logging"
	"socks5h_reverse_proxy/internal/proxygroup"
	"socks5h_reverse_proxy/internal/stats"
)

var debugIPURL = "https://ipinfo.io/ip"

type Handler struct {
	Route       config.RouteConfig
	target      *url.URL
	group       *proxygroup.Group
	stats       *stats.Store
	logger      *logging.Logger
	maxBody     int64
	globalSem   chan struct{}
	routeSem    chan struct{}
	startedFlag *atomic.Bool
	transports  *transportPool
}

func NewHandler(route config.RouteConfig, group *proxygroup.Group, store *stats.Store, logger *logging.Logger, maxBody int64, globalSem chan struct{}, started *atomic.Bool) (*Handler, error) {
	u, err := url.Parse(route.Target)
	if err != nil {
		return nil, err
	}
	var routeSem chan struct{}
	if route.MaxConcurrentRequests > 0 {
		routeSem = make(chan struct{}, route.MaxConcurrentRequests)
	}
	return &Handler{
		Route:       route,
		target:      u,
		group:       group,
		stats:       store,
		logger:      logger,
		maxBody:     maxBody,
		globalSem:   globalSem,
		routeSem:    routeSem,
		startedFlag: started,
		transports:  newTransportPool(time.Duration(route.TimeoutMS) * time.Millisecond),
	}, nil
}

func (h *Handler) CloseIdleConnections() {
	if h.transports != nil {
		h.transports.closeIdleConnections()
	}
}

func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	start := time.Now()
	requestID := requestID(r)
	status := 0
	var selected *proxygroup.Proxy
	var errType string
	var upstreamRequestID string
	streaming := false
	success := false
	defer func() {
		if h.stats != nil {
			h.stats.Record(stats.Record{
				Route:      h.Route.Name,
				Success:    success,
				Latency:    time.Since(start),
				StatusCode: status,
				ProxyError: errType == "proxy_error" || errType == "no_proxy",
				Timeout:    errType == "timeout",
				Streaming:  streaming,
				ErrorType:  errType,
			})
		}
		if selected != nil {
			selected.RecordRequest(success)
		}
		fields := map[string]any{
			"request_id": requestID,
			"route":      h.Route.Name,
			"method":     r.Method,
			"path":       r.URL.Path,
			"query":      h.logger.RedactQuery(r.URL.RawQuery),
			"status":     status,
			"latency_ms": time.Since(start).Milliseconds(),
		}
		if selected != nil {
			fields["selected_proxy"] = selected.Config.Name
		}
		if upstreamRequestID != "" {
			fields["upstream_request_id"] = upstreamRequestID
		}
		if errType != "" {
			fields["error_type"] = errType
			h.logger.Error(fields)
		} else {
			h.logger.Info(fields)
		}
	}()
	if !h.acquire(h.globalSem) {
		status = http.StatusServiceUnavailable
		errType = "global_concurrency_limit"
		writeJSONError(w, status, "global concurrency limit reached")
		return
	}
	defer h.release(h.globalSem)
	if !h.acquire(h.routeSem) {
		status = http.StatusServiceUnavailable
		errType = "route_concurrency_limit"
		writeJSONError(w, status, "route concurrency limit reached")
		return
	}
	defer h.release(h.routeSem)
	if h.isDebugRequest(r) {
		proxy, err := h.group.Select()
		if err != nil {
			status = http.StatusServiceUnavailable
			errType = "no_proxy"
			writeJSONError(w, status, "no available proxy in group "+h.group.Name)
			return
		}
		selected = proxy
		status, err = h.serveDebugIP(w, r, proxy)
		if err != nil {
			errType = errorType(err)
			writeJSONError(w, status, http.StatusText(status))
			return
		}
		success = true
		return
	}
	if !h.methodAllowed(r.Method) {
		status = http.StatusMethodNotAllowed
		errType = "method_not_allowed"
		writeJSONError(w, status, "method not allowed")
		return
	}
	if !h.pathAllowed(r.URL.Path) {
		status = http.StatusNotFound
		errType = "path_not_allowed"
		writeJSONError(w, status, "not found")
		return
	}
	if isWebSocketUpgrade(r) {
		proxy, err := h.group.Select()
		if err != nil {
			status = http.StatusServiceUnavailable
			errType = "no_proxy"
			writeJSONError(w, status, "no available proxy in group "+h.group.Name)
			return
		}
		selected = proxy
		status, upstreamRequestID, err = h.serveWebSocket(w, r, proxy)
		if err != nil {
			errType = errorType(err)
			if status != http.StatusSwitchingProtocols {
				writeJSONError(w, status, http.StatusText(status))
			}
			return
		}
		success = true
		return
	}
	if r.ContentLength > h.maxBody {
		status = http.StatusRequestEntityTooLarge
		errType = "request_body_too_large"
		writeJSONError(w, status, "request body too large")
		return
	}
	bodyBytes, err := readLimitedBody(r.Body, h.maxBody)
	if err != nil {
		status = http.StatusRequestEntityTooLarge
		errType = "request_body_too_large"
		writeJSONError(w, status, "request body too large")
		return
	}
	proxy, err := h.group.Select()
	if err != nil {
		status = http.StatusServiceUnavailable
		errType = "no_proxy"
		writeJSONError(w, status, "no available proxy in group "+h.group.Name)
		return
	}
	selected = proxy
	upstreamURL := h.upstreamURL(r.URL)
	ctx, cancelUpstream := context.WithCancel(r.Context())
	defer cancelUpstream()
	if !h.Route.Streaming {
		var cancelDeadline context.CancelFunc
		ctx, cancelDeadline = context.WithTimeout(ctx, time.Duration(h.Route.TimeoutMS)*time.Millisecond)
		defer cancelDeadline()
	}
	reqBody := io.Reader(nil)
	if len(bodyBytes) > 0 {
		reqBody = bytes.NewReader(bodyBytes)
	}
	req, err := http.NewRequestWithContext(ctx, r.Method, upstreamURL.String(), reqBody)
	if err != nil {
		status = http.StatusBadGateway
		errType = "request_build_error"
		writeJSONError(w, status, "bad gateway")
		return
	}
	copyHeader(req.Header, r.Header)
	removeHopByHop(req.Header)
	for k, v := range h.Route.Headers {
		req.Header.Set(k, v)
	}
	removeHopByHop(req.Header)
	host := h.hostHeader()
	req.Host = host
	req.Header.Set("Host", host)
	req.ContentLength = int64(len(bodyBytes))
	sni := h.sni()
	transport, err := h.transports.transport(proxy, sni)
	if err != nil {
		status = http.StatusBadGateway
		errType = "proxy_error"
		writeJSONError(w, status, "bad gateway")
		return
	}
	client := &http.Client{Transport: transport}
	resp, err := client.Do(req)
	if err != nil {
		status = mapTransportError(err)
		errType = errorType(err)
		writeJSONError(w, status, http.StatusText(status))
		return
	}
	defer resp.Body.Close()
	status = resp.StatusCode
	upstreamRequestID = firstHeader(resp.Header, "X-Request-Id", "X-Request-ID", "X-Goog-Request-Id", "X-Google-Request-Id")
	streaming = h.isStreaming(resp)
	removeHopByHop(resp.Header)
	copyHeader(w.Header(), resp.Header)
	w.WriteHeader(resp.StatusCode)
	err = copyResponse(w, resp.Body, time.Duration(h.Route.StreamingIdleTimeoutMS)*time.Millisecond, streaming)
	if err != nil {
		_ = resp.Body.Close()
		cancelUpstream()
		h.transports.closeIdleConnections()
		errType = errorType(err)
		return
	}
	success = true
}

func (h *Handler) isDebugRequest(r *http.Request) bool {
	if h.Route.DebugHeader == "" {
		return false
	}
	return r.Header.Get(h.Route.DebugHeader) == h.Route.DebugHeaderValue
}

func (h *Handler) serveDebugIP(w http.ResponseWriter, r *http.Request, proxy *proxygroup.Proxy) (int, error) {
	u, err := url.Parse(debugIPURL)
	if err != nil {
		return http.StatusBadGateway, err
	}
	ctx, cancel := context.WithTimeout(r.Context(), time.Duration(h.Route.TimeoutMS)*time.Millisecond)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return http.StatusBadGateway, err
	}
	req.Host = u.Host
	req.Header.Set("Host", u.Host)
	sni := ""
	if u.Scheme == "https" {
		sni = u.Hostname()
	}
	transport, err := h.transports.transport(proxy, sni)
	if err != nil {
		return http.StatusBadGateway, err
	}
	client := &http.Client{Transport: transport}
	resp, err := client.Do(req)
	if err != nil {
		return mapTransportError(err), err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return resp.StatusCode, fmt.Errorf("debug ip upstream status %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1024))
	if err != nil {
		return http.StatusBadGateway, err
	}
	publicIP := strings.TrimSpace(string(body))
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	err = json.NewEncoder(w).Encode(map[string]any{
		"public_ip": publicIP,
		"proxy": map[string]string{
			"name":    proxy.Config.Name,
			"address": proxy.Config.Address,
		},
	})
	if err != nil {
		return http.StatusBadGateway, err
	}
	return http.StatusOK, nil
}

func (h *Handler) serveWebSocket(w http.ResponseWriter, r *http.Request, proxy *proxygroup.Proxy) (int, string, error) {
	upstreamURL := h.upstreamURL(r.URL)
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, r.Method, upstreamURL.String(), nil)
	if err != nil {
		return http.StatusBadGateway, "", err
	}
	copyHeader(req.Header, r.Header)
	removeHopByHopExceptUpgrade(req.Header)
	for k, v := range h.Route.Headers {
		req.Header.Set(k, v)
	}
	removeHopByHopExceptUpgrade(req.Header)
	host := h.hostHeader()
	req.Host = host
	req.Header.Set("Host", host)
	req.ContentLength = 0

	transport, err := h.transports.transport(proxy, h.sni())
	if err != nil {
		return http.StatusBadGateway, "", err
	}
	client := &http.Client{Transport: transport}
	resp, err := client.Do(req)
	if err != nil {
		return mapTransportError(err), "", err
	}
	defer resp.Body.Close()
	upstreamRequestID := firstHeader(resp.Header, "X-Request-Id", "X-Request-ID", "X-Goog-Request-Id", "X-Google-Request-Id")
	if resp.StatusCode != http.StatusSwitchingProtocols {
		removeHopByHop(resp.Header)
		copyHeader(w.Header(), resp.Header)
		w.WriteHeader(resp.StatusCode)
		_, _ = io.Copy(w, io.LimitReader(resp.Body, 4096))
		return resp.StatusCode, upstreamRequestID, fmt.Errorf("websocket upstream status %d", resp.StatusCode)
	}
	upstreamConn, ok := resp.Body.(io.ReadWriteCloser)
	if !ok {
		return http.StatusBadGateway, upstreamRequestID, errors.New("websocket upstream connection is not writable")
	}
	hijacker, ok := w.(http.Hijacker)
	if !ok {
		return http.StatusInternalServerError, upstreamRequestID, errors.New("response writer does not support hijacking")
	}
	clientConn, clientRW, err := hijacker.Hijack()
	if err != nil {
		return http.StatusInternalServerError, upstreamRequestID, err
	}
	defer clientConn.Close()
	defer upstreamConn.Close()

	removeHopByHopExceptUpgrade(resp.Header)
	if err := writeUpgradeResponse(clientRW.Writer, r, resp); err != nil {
		return http.StatusSwitchingProtocols, upstreamRequestID, err
	}
	if buffered := clientRW.Reader.Buffered(); buffered > 0 {
		if _, err := io.CopyN(upstreamConn, clientRW, int64(buffered)); err != nil {
			return http.StatusSwitchingProtocols, upstreamRequestID, err
		}
	}
	tunnelWebSocket(clientConn, upstreamConn)
	return http.StatusSwitchingProtocols, upstreamRequestID, nil
}

func (h *Handler) acquire(sem chan struct{}) bool {
	if sem == nil {
		return true
	}
	select {
	case sem <- struct{}{}:
		return true
	default:
		return false
	}
}

func (h *Handler) release(sem chan struct{}) {
	if sem != nil {
		<-sem
	}
}

func (h *Handler) methodAllowed(method string) bool {
	if len(h.Route.AllowedMethods) == 0 {
		return true
	}
	for _, allowed := range h.Route.AllowedMethods {
		if method == allowed {
			return true
		}
	}
	return false
}

func (h *Handler) pathAllowed(path string) bool {
	if len(h.Route.AllowedPathPrefixes) == 0 {
		return true
	}
	for _, prefix := range h.Route.AllowedPathPrefixes {
		if strings.HasPrefix(path, prefix) {
			return true
		}
	}
	return false
}

func (h *Handler) upstreamURL(in *url.URL) *url.URL {
	u := *h.target
	base := strings.TrimRight(h.target.EscapedPath(), "/")
	path := "/" + strings.TrimLeft(in.EscapedPath(), "/")
	if base != "" {
		path = base + path
	}
	u.Path = path
	u.RawPath = ""
	u.RawQuery = in.RawQuery
	u.Fragment = ""
	return &u
}

func (h *Handler) hostHeader() string {
	if h.Route.HostHeader != "" {
		return h.Route.HostHeader
	}
	return h.target.Host
}

func (h *Handler) sni() string {
	if h.Route.SNI != "" {
		return h.Route.SNI
	}
	if h.Route.HostHeader != "" {
		host, _, err := net.SplitHostPort(h.Route.HostHeader)
		if err == nil {
			return host
		}
		return h.Route.HostHeader
	}
	return h.target.Hostname()
}

func (h *Handler) isStreaming(resp *http.Response) bool {
	if !h.Route.Streaming {
		return false
	}
	ct := strings.ToLower(resp.Header.Get("Content-Type"))
	return strings.Contains(ct, "text/event-stream") || resp.ContentLength < 0
}

func copyResponse(w http.ResponseWriter, body io.ReadCloser, idle time.Duration, streaming bool) error {
	flusher, _ := w.(http.Flusher)
	buf := make([]byte, 32*1024)
	if !streaming {
		_, err := io.CopyBuffer(w, body, buf)
		return err
	}
	type chunk struct {
		n   int
		err error
	}
	ch := make(chan chunk, 1)
	reader := bufio.NewReader(body)
	timer := time.NewTimer(idle)
	defer timer.Stop()
	for {
		go func() {
			n, err := reader.Read(buf)
			ch <- chunk{n: n, err: err}
		}()
		select {
		case c := <-ch:
			if !timer.Stop() {
				select {
				case <-timer.C:
				default:
				}
			}
			timer.Reset(idle)
			if c.n > 0 {
				if _, err := w.Write(buf[:c.n]); err != nil {
					return err
				}
				if flusher != nil {
					flusher.Flush()
				}
			}
			if c.err != nil {
				if errors.Is(c.err, io.EOF) {
					return nil
				}
				return c.err
			}
		case <-timer.C:
			_ = body.Close()
			return context.DeadlineExceeded
		}
	}
}

func isWebSocketUpgrade(r *http.Request) bool {
	return strings.EqualFold(r.Header.Get("Upgrade"), "websocket") && headerContainsToken(r.Header.Get("Connection"), "upgrade")
}

func writeUpgradeResponse(w *bufio.Writer, r *http.Request, resp *http.Response) error {
	reason := http.StatusText(resp.StatusCode)
	if reason == "" {
		reason = "Switching Protocols"
	}
	if _, err := fmt.Fprintf(w, "HTTP/%d.%d %03d %s\r\n", r.ProtoMajor, r.ProtoMinor, resp.StatusCode, reason); err != nil {
		return err
	}
	if err := resp.Header.Write(w); err != nil {
		return err
	}
	if _, err := w.WriteString("\r\n"); err != nil {
		return err
	}
	return w.Flush()
}

func tunnelWebSocket(clientConn net.Conn, upstreamConn io.ReadWriteCloser) {
	var once sync.Once
	closeBoth := func() {
		_ = clientConn.Close()
		_ = upstreamConn.Close()
	}
	done := make(chan struct{}, 2)
	copyAndClose := func(dst io.Writer, src io.Reader) {
		_, _ = io.Copy(dst, src)
		once.Do(closeBoth)
		done <- struct{}{}
	}
	go copyAndClose(upstreamConn, clientConn)
	go copyAndClose(clientConn, upstreamConn)
	<-done
}

func readLimitedBody(body io.ReadCloser, maxBytes int64) ([]byte, error) {
	if body == nil || body == http.NoBody {
		return nil, nil
	}
	defer body.Close()
	limited := io.LimitReader(body, maxBytes+1)
	data, err := io.ReadAll(limited)
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > maxBytes {
		return nil, fmt.Errorf("request body too large")
	}
	return data, nil
}

func firstHeader(h http.Header, names ...string) string {
	for _, name := range names {
		if value := h.Get(name); value != "" {
			return value
		}
	}
	return ""
}

func copyHeader(dst, src http.Header) {
	for k, vv := range src {
		for _, v := range vv {
			dst.Add(k, v)
		}
	}
}

var hopHeaders = []string{"Connection", "Proxy-Connection", "Keep-Alive", "TE", "Trailer", "Transfer-Encoding", "Upgrade"}

func removeHopByHop(h http.Header) {
	for _, f := range strings.Split(h.Get("Connection"), ",") {
		if name := strings.TrimSpace(f); name != "" {
			h.Del(name)
		}
	}
	for _, name := range hopHeaders {
		h.Del(name)
	}
}

func removeHopByHopExceptUpgrade(h http.Header) {
	connection := h.Values("Connection")
	h.Del("Connection")
	for _, value := range connection {
		for _, token := range strings.Split(value, ",") {
			name := strings.TrimSpace(token)
			if name == "" || strings.EqualFold(name, "upgrade") {
				continue
			}
			h.Del(name)
		}
	}
	h.Set("Connection", "Upgrade")
	for _, name := range hopHeaders {
		if strings.EqualFold(name, "Connection") || strings.EqualFold(name, "Upgrade") {
			continue
		}
		h.Del(name)
	}
}

func headerContainsToken(value, token string) bool {
	for _, part := range strings.Split(value, ",") {
		if strings.EqualFold(strings.TrimSpace(part), token) {
			return true
		}
	}
	return false
}

func writeJSONError(w http.ResponseWriter, status int, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]string{"error": msg})
}

func mapTransportError(err error) int {
	if strings.Contains(err.Error(), "http: request body too large") {
		return http.StatusRequestEntityTooLarge
	}
	if errors.Is(err, context.DeadlineExceeded) || strings.Contains(err.Error(), "timeout") {
		return http.StatusGatewayTimeout
	}
	return http.StatusBadGateway
}

func errorType(err error) string {
	if err == nil {
		return ""
	}
	text := strings.ToLower(err.Error())
	if strings.Contains(text, "timeout") || errors.Is(err, context.DeadlineExceeded) {
		return "timeout"
	}
	if strings.Contains(text, "request body too large") {
		return "request_body_too_large"
	}
	if strings.Contains(text, "socks") {
		return "proxy_error"
	}
	if strings.Contains(text, "tls") {
		return "tls_error"
	}
	return "upstream_error"
}

func requestID(r *http.Request) string {
	for _, name := range []string{"X-Request-Id", "X-Request-ID", "X-Correlation-Id"} {
		if v := r.Header.Get(name); v != "" {
			return v
		}
	}
	return fmt.Sprintf("%d", time.Now().UnixNano())
}

func RemoveHopByHopForTest(h http.Header) {
	removeHopByHop(h)
}

func UpstreamURLForTest(route config.RouteConfig, rawurl string) string {
	target, _ := url.Parse(route.Target)
	h := &Handler{Route: route, target: target}
	in, _ := url.Parse(rawurl)
	return h.upstreamURL(in).String()
}

type responseWriterFlusher interface {
	http.ResponseWriter
	http.Flusher
}
