package admin

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"socks5h_reverse_proxy/internal/config"
	"socks5h_reverse_proxy/internal/logging"
	"socks5h_reverse_proxy/internal/proxygroup"
	"socks5h_reverse_proxy/internal/stats"
)

func testAdminServer(t *testing.T) (*Server, http.Handler) {
	t.Helper()
	cfg := &config.Config{
		Server: config.ServerConfig{DefaultHealthCheck: "hc", HealthCheckIntervalSeconds: 300, ReadHeaderTimeoutSeconds: 10, IdleTimeoutSeconds: 120, MaxHeaderBytes: 1 << 20, MaxRequestBodyBytes: 1024},
		Admin: config.AdminConfig{
			Enabled:             true,
			Listen:              "127.0.0.1:8080",
			Username:            "admin",
			Password:            "pass",
			SessionCookieSecure: true,
			LoginMaxFailures:    2,
			LoginLockoutSeconds: 60,
		},
		HealthChecks: []config.HealthCheckConfig{{Name: "hc", URL: "https://example.com/health", Method: "GET", ExpectedStatus: []int{200}, TimeoutMS: 1000, FailThreshold: 2, SuccessThreshold: 2}},
		ProxyGroups:  []config.ProxyGroupConfig{{Name: "g", Strategy: config.StrategyWeightedRandom, Proxies: []config.ProxyConfig{{Name: "p", Address: "127.0.0.1:1080", Weight: 1}}}},
		Routes: []config.RouteConfig{{
			Name: "r", Listen: "127.0.0.1:9001", Target: "https://api.example.com", ProxyGroup: "g",
			Headers: map[string]string{"Authorization": "Bearer secret"}, TimeoutMS: 1000, StreamingIdleTimeoutMS: 1000,
		}},
		Stats:         config.StatsConfig{RetentionHours: 48, BucketMinutes: 60},
		Observability: config.ObservabilityConfig{HealthzEnabled: true, ReadyzEnabled: true, MetricsEnabled: true},
		Logging:       config.LoggingConfig{RedactHeaders: []string{"Authorization"}, RedactQueryParams: []string{"key"}},
	}
	config.ApplyDefaults(cfg)
	manager, err := proxygroup.NewManager(cfg)
	if err != nil {
		t.Fatal(err)
	}
	manager.AllProxies()[0].ApplyHealth(true, 25*time.Millisecond, "", time.Now())
	store := stats.New(48)
	store.Record(stats.Record{Route: "r", Success: true, StatusCode: 200, Latency: 20 * time.Millisecond, CompletedAt: time.Now()})
	store.Record(stats.Record{Route: "r", Success: false, StatusCode: 502, Latency: 30 * time.Millisecond, ErrorType: "proxy_error", ProxyError: true, CompletedAt: time.Now()})
	server := New(cfg, manager, store, logging.New(cfg.Logging.RedactHeaders, cfg.Logging.RedactQueryParams), func() bool { return true })
	return server, server.Handler()
}

func TestAdminLoginCookieAndAuthenticatedAPI(t *testing.T) {
	_, handler := testAdminServer(t)
	form := url.Values{"username": {"admin"}, "password": {"pass"}}
	req := httptest.NewRequest(http.MethodPost, "/login", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rr := httptest.NewRecorder()
	handler.ServeHTTP(rr, req)
	if rr.Code != http.StatusFound {
		t.Fatalf("expected login redirect, got %d", rr.Code)
	}
	var session *http.Cookie
	for _, cookie := range rr.Result().Cookies() {
		if cookie.Name == "srp_session" {
			session = cookie
		}
	}
	if session == nil {
		t.Fatal("missing session cookie")
	}
	if !session.HttpOnly || !session.Secure || session.SameSite != http.SameSiteLaxMode {
		t.Fatalf("session cookie missing security attributes: %+v", session)
	}
	req = httptest.NewRequest(http.MethodGet, "/api/admin/routes", nil)
	req.AddCookie(session)
	rr = httptest.NewRecorder()
	handler.ServeHTTP(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("expected authenticated API 200, got %d", rr.Code)
	}
	body := rr.Body.String()
	if strings.Contains(body, "secret") || !strings.Contains(body, "configured") {
		t.Fatalf("admin API leaked or omitted header state: %s", body)
	}
}

func TestAdminAuthRedirectAndLockout(t *testing.T) {
	_, handler := testAdminServer(t)
	rr := httptest.NewRecorder()
	handler.ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/admin", nil))
	if rr.Code != http.StatusFound || rr.Header().Get("Location") != "/login" {
		t.Fatalf("expected redirect to login, got %d location=%q", rr.Code, rr.Header().Get("Location"))
	}
	for i := 0; i < 2; i++ {
		form := url.Values{"username": {"admin"}, "password": {"bad"}}
		req := httptest.NewRequest(http.MethodPost, "/login", strings.NewReader(form.Encode()))
		req.RemoteAddr = "192.0.2.10:1234"
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		rr = httptest.NewRecorder()
		handler.ServeHTTP(rr, req)
		if rr.Code != http.StatusUnauthorized {
			t.Fatalf("expected unauthorized, got %d", rr.Code)
		}
	}
	form := url.Values{"username": {"admin"}, "password": {"pass"}}
	req := httptest.NewRequest(http.MethodPost, "/login", strings.NewReader(form.Encode()))
	req.RemoteAddr = "192.0.2.10:1234"
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rr = httptest.NewRecorder()
	handler.ServeHTTP(rr, req)
	if rr.Code != http.StatusTooManyRequests {
		t.Fatalf("expected lockout 429, got %d", rr.Code)
	}
}

func TestAdminMetricsExposeTypesLabelsAndHealthCounts(t *testing.T) {
	_, handler := testAdminServer(t)
	rr := httptest.NewRecorder()
	handler.ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	if rr.Code != http.StatusOK {
		t.Fatalf("expected metrics 200, got %d", rr.Code)
	}
	body := rr.Body.String()
	for _, want := range []string{
		"# HELP socks5h_route_requests_total",
		"# TYPE socks5h_route_status_class_total counter",
		`socks5h_route_status_class_total{route="r",status_class="2xx"} 1`,
		`socks5h_route_status_class_total{route="r",status_class="5xx"} 1`,
		`socks5h_route_errors_total{route="r",error_type="proxy_error"} 1`,
		`socks5h_health_check_success_total{group="g",proxy="p"} 1`,
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("metrics missing %q:\n%s", want, body)
		}
	}
}

func TestAdminRoutesAPIJSONDoesNotLeakSecret(t *testing.T) {
	_, handler := testAdminServer(t)
	form := url.Values{"username": {"admin"}, "password": {"pass"}}
	req := httptest.NewRequest(http.MethodPost, "/login", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rr := httptest.NewRecorder()
	handler.ServeHTTP(rr, req)
	session := rr.Result().Cookies()[0]
	req = httptest.NewRequest(http.MethodGet, "/api/admin/routes", nil)
	req.AddCookie(session)
	rr = httptest.NewRecorder()
	handler.ServeHTTP(rr, req)
	var payload []map[string]any
	if err := json.Unmarshal(rr.Body.Bytes(), &payload); err != nil {
		t.Fatalf("invalid json: %v", err)
	}
	headers := payload[0]["headers"].(map[string]any)
	if headers["Authorization"] != "configured" {
		t.Fatalf("unexpected header state: %#v", headers)
	}
	if strings.Contains(rr.Body.String(), "Bearer secret") {
		t.Fatalf("secret leaked in routes API: %s", rr.Body.String())
	}
}
