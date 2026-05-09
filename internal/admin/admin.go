package admin

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"html/template"
	"net"
	"net/http"
	"net/http/pprof"
	"sort"
	"strings"
	"sync"
	"time"

	"socks5h_reverse_proxy/internal/config"
	"socks5h_reverse_proxy/internal/logging"
	"socks5h_reverse_proxy/internal/proxygroup"
	"socks5h_reverse_proxy/internal/stats"
)

type Server struct {
	cfg           *config.Config
	proxies       *proxygroup.Manager
	stats         *stats.Store
	logger        *logging.Logger
	routesStarted func() bool
	sessions      map[string]time.Time
	failures      map[string]failure
	mu            sync.Mutex
}

type failure struct {
	Count     int
	LockedTil time.Time
}

func New(cfg *config.Config, proxies *proxygroup.Manager, stats *stats.Store, logger *logging.Logger, routesStarted func() bool) *Server {
	return &Server{cfg: cfg, proxies: proxies, stats: stats, logger: logger, routesStarted: routesStarted, sessions: map[string]time.Time{}, failures: map[string]failure{}}
}

func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	if s.cfg.Observability.HealthzEnabled {
		mux.HandleFunc("/healthz", s.healthz)
	}
	if s.cfg.Observability.ReadyzEnabled {
		mux.HandleFunc("/readyz", s.readyz)
	}
	if s.cfg.Observability.MetricsEnabled {
		mux.HandleFunc("/metrics", s.metrics)
	}
	if s.cfg.Observability.PprofEnabled {
		mux.HandleFunc("/debug/pprof/", pprof.Index)
		mux.HandleFunc("/debug/pprof/cmdline", pprof.Cmdline)
		mux.HandleFunc("/debug/pprof/profile", pprof.Profile)
		mux.HandleFunc("/debug/pprof/symbol", pprof.Symbol)
		mux.HandleFunc("/debug/pprof/trace", pprof.Trace)
	}
	if s.cfg.Admin.Enabled {
		mux.HandleFunc("/login", s.login)
		mux.HandleFunc("/logout", s.logout)
		mux.Handle("/admin", s.requireAuth(http.HandlerFunc(s.overview)))
		mux.Handle("/admin/routes", s.requireAuth(http.HandlerFunc(s.routes)))
		mux.Handle("/admin/proxies", s.requireAuth(http.HandlerFunc(s.proxiesPage)))
		mux.Handle("/api/admin/summary", s.requireAuth(http.HandlerFunc(s.summaryAPI)))
		mux.Handle("/api/admin/routes", s.requireAuth(http.HandlerFunc(s.routesAPI)))
		mux.Handle("/api/admin/proxies", s.requireAuth(http.HandlerFunc(s.proxiesAPI)))
	}
	return mux
}

func (s *Server) healthz(w http.ResponseWriter, _ *http.Request) {
	_, _ = w.Write([]byte("ok\n"))
}

func (s *Server) readyz(w http.ResponseWriter, _ *http.Request) {
	if s.routesStarted != nil && !s.routesStarted() {
		http.Error(w, "routes not started", http.StatusServiceUnavailable)
		return
	}
	if ok, reason := s.proxies.Ready(); !ok {
		http.Error(w, reason, http.StatusServiceUnavailable)
		return
	}
	_, _ = w.Write([]byte("ready\n"))
}

func (s *Server) metrics(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "text/plain; version=0.0.4")
	fmt.Fprintln(w, "# HELP socks5h_route_requests_total Total requests by route.")
	fmt.Fprintln(w, "# TYPE socks5h_route_requests_total counter")
	fmt.Fprintln(w, "# HELP socks5h_route_success_total Completed requests by route.")
	fmt.Fprintln(w, "# TYPE socks5h_route_success_total counter")
	fmt.Fprintln(w, "# HELP socks5h_route_failure_total Failed requests by route.")
	fmt.Fprintln(w, "# TYPE socks5h_route_failure_total counter")
	fmt.Fprintln(w, "# HELP socks5h_route_status_class_total Requests by route and HTTP status class.")
	fmt.Fprintln(w, "# TYPE socks5h_route_status_class_total counter")
	fmt.Fprintln(w, "# HELP socks5h_route_errors_total Errors by route and error type.")
	fmt.Fprintln(w, "# TYPE socks5h_route_errors_total counter")
	for route, buckets := range s.stats.All() {
		var total stats.RouteHourlyStats
		for _, b := range buckets {
			total.RequestCount += b.RequestCount
			total.SuccessCount += b.SuccessCount
			total.FailureCount += b.FailureCount
			total.Upstream4xxCount += b.Upstream4xxCount
			total.Upstream5xxCount += b.Upstream5xxCount
			total.ProxyErrorCount += b.ProxyErrorCount
			total.TimeoutCount += b.TimeoutCount
			total.Status1xxCount += b.Status1xxCount
			total.Status2xxCount += b.Status2xxCount
			total.Status3xxCount += b.Status3xxCount
			total.Status4xxCount += b.Status4xxCount
			total.Status5xxCount += b.Status5xxCount
			if len(b.ErrorTypeCounts) > 0 {
				if total.ErrorTypeCounts == nil {
					total.ErrorTypeCounts = map[string]uint64{}
				}
				for errorType, count := range b.ErrorTypeCounts {
					total.ErrorTypeCounts[errorType] += count
				}
			}
		}
		fmt.Fprintf(w, "socks5h_route_requests_total{route=%q} %d\n", prometheusLabel(route), total.RequestCount)
		fmt.Fprintf(w, "socks5h_route_success_total{route=%q} %d\n", prometheusLabel(route), total.SuccessCount)
		fmt.Fprintf(w, "socks5h_route_failure_total{route=%q} %d\n", prometheusLabel(route), total.FailureCount)
		fmt.Fprintf(w, "socks5h_route_upstream_4xx_total{route=%q} %d\n", prometheusLabel(route), total.Upstream4xxCount)
		fmt.Fprintf(w, "socks5h_route_upstream_5xx_total{route=%q} %d\n", prometheusLabel(route), total.Upstream5xxCount)
		fmt.Fprintf(w, "socks5h_route_status_class_total{route=%q,status_class=%q} %d\n", prometheusLabel(route), "1xx", total.Status1xxCount)
		fmt.Fprintf(w, "socks5h_route_status_class_total{route=%q,status_class=%q} %d\n", prometheusLabel(route), "2xx", total.Status2xxCount)
		fmt.Fprintf(w, "socks5h_route_status_class_total{route=%q,status_class=%q} %d\n", prometheusLabel(route), "3xx", total.Status3xxCount)
		fmt.Fprintf(w, "socks5h_route_status_class_total{route=%q,status_class=%q} %d\n", prometheusLabel(route), "4xx", total.Status4xxCount)
		fmt.Fprintf(w, "socks5h_route_status_class_total{route=%q,status_class=%q} %d\n", prometheusLabel(route), "5xx", total.Status5xxCount)
		for errorType, count := range total.ErrorTypeCounts {
			fmt.Fprintf(w, "socks5h_route_errors_total{route=%q,error_type=%q} %d\n", prometheusLabel(route), prometheusLabel(errorType), count)
		}
	}
	fmt.Fprintln(w, "# HELP socks5h_proxy_available Proxy availability by group and proxy.")
	fmt.Fprintln(w, "# TYPE socks5h_proxy_available gauge")
	fmt.Fprintln(w, "# HELP socks5h_proxy_selected_total Proxy selection count.")
	fmt.Fprintln(w, "# TYPE socks5h_proxy_selected_total counter")
	fmt.Fprintln(w, "# HELP socks5h_proxy_request_success_total Proxy successful request count.")
	fmt.Fprintln(w, "# TYPE socks5h_proxy_request_success_total counter")
	fmt.Fprintln(w, "# HELP socks5h_proxy_request_failure_total Proxy failed request count.")
	fmt.Fprintln(w, "# TYPE socks5h_proxy_request_failure_total counter")
	fmt.Fprintln(w, "# HELP socks5h_health_check_latency_ms Last health check latency in milliseconds.")
	fmt.Fprintln(w, "# TYPE socks5h_health_check_latency_ms gauge")
	fmt.Fprintln(w, "# HELP socks5h_health_check_success_total Health check success count.")
	fmt.Fprintln(w, "# TYPE socks5h_health_check_success_total counter")
	fmt.Fprintln(w, "# HELP socks5h_health_check_failure_total Health check failure count.")
	fmt.Fprintln(w, "# TYPE socks5h_health_check_failure_total counter")
	for _, p := range s.proxies.Snapshots() {
		available := 0
		if p.Available {
			available = 1
		}
		fmt.Fprintf(w, "socks5h_proxy_available{group=%q,proxy=%q} %d\n", prometheusLabel(p.GroupName), prometheusLabel(p.Name), available)
		fmt.Fprintf(w, "socks5h_proxy_selected_total{group=%q,proxy=%q} %d\n", prometheusLabel(p.GroupName), prometheusLabel(p.Name), p.SelectedCount)
		fmt.Fprintf(w, "socks5h_proxy_request_success_total{group=%q,proxy=%q} %d\n", prometheusLabel(p.GroupName), prometheusLabel(p.Name), p.RequestSuccessCount)
		fmt.Fprintf(w, "socks5h_proxy_request_failure_total{group=%q,proxy=%q} %d\n", prometheusLabel(p.GroupName), prometheusLabel(p.Name), p.RequestFailureCount)
		fmt.Fprintf(w, "socks5h_health_check_latency_ms{group=%q,proxy=%q} %d\n", prometheusLabel(p.GroupName), prometheusLabel(p.Name), p.LastLatencyMS)
		fmt.Fprintf(w, "socks5h_health_check_success_total{group=%q,proxy=%q} %d\n", prometheusLabel(p.GroupName), prometheusLabel(p.Name), p.HealthSuccessCount)
		fmt.Fprintf(w, "socks5h_health_check_failure_total{group=%q,proxy=%q} %d\n", prometheusLabel(p.GroupName), prometheusLabel(p.Name), p.HealthFailureCount)
	}
}

func (s *Server) login(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodGet {
		render(w, loginTpl, nil)
		return
	}
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	ip := clientIP(r)
	s.mu.Lock()
	f := s.failures[ip]
	if time.Now().Before(f.LockedTil) {
		s.mu.Unlock()
		http.Error(w, "login locked", http.StatusTooManyRequests)
		return
	}
	s.mu.Unlock()
	if subtle.ConstantTimeCompare([]byte(r.FormValue("username")), []byte(s.cfg.Admin.Username)) != 1 ||
		subtle.ConstantTimeCompare([]byte(r.FormValue("password")), []byte(s.cfg.Admin.Password)) != 1 {
		s.mu.Lock()
		f.Count++
		if f.Count >= s.cfg.Admin.LoginMaxFailures {
			f.LockedTil = time.Now().Add(time.Duration(s.cfg.Admin.LoginLockoutSeconds) * time.Second)
		}
		s.failures[ip] = f
		s.mu.Unlock()
		http.Error(w, "invalid credentials", http.StatusUnauthorized)
		return
	}
	sid := randomID()
	s.mu.Lock()
	s.sessions[sid] = time.Now().Add(12 * time.Hour)
	delete(s.failures, ip)
	s.mu.Unlock()
	http.SetCookie(w, &http.Cookie{Name: "srp_session", Value: sid, Path: "/", HttpOnly: true, SameSite: http.SameSiteLaxMode, Secure: s.cfg.Admin.SessionCookieSecure})
	http.Redirect(w, r, "/admin", http.StatusFound)
}

func (s *Server) logout(w http.ResponseWriter, r *http.Request) {
	if c, err := r.Cookie("srp_session"); err == nil {
		s.mu.Lock()
		delete(s.sessions, c.Value)
		s.mu.Unlock()
	}
	http.SetCookie(w, &http.Cookie{Name: "srp_session", Value: "", Path: "/", MaxAge: -1})
	http.Redirect(w, r, "/login", http.StatusFound)
}

func (s *Server) requireAuth(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := r.Cookie("srp_session")
		if err != nil || !s.validSession(c.Value) {
			http.Redirect(w, r, "/login", http.StatusFound)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func (s *Server) validSession(sid string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	exp, ok := s.sessions[sid]
	if !ok || time.Now().After(exp) {
		delete(s.sessions, sid)
		return false
	}
	return true
}

func (s *Server) overview(w http.ResponseWriter, _ *http.Request) {
	data := s.summary()
	render(w, overviewTpl, data)
}

func (s *Server) routes(w http.ResponseWriter, _ *http.Request) {
	render(w, routesTpl, s.routeData())
}

func (s *Server) proxiesPage(w http.ResponseWriter, _ *http.Request) {
	render(w, proxiesTpl, s.proxyData())
}

func (s *Server) summaryAPI(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, s.summary())
}

func (s *Server) routesAPI(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, s.routeData())
}

func (s *Server) proxiesAPI(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, s.proxyData())
}

func (s *Server) summary() map[string]any {
	total := s.stats.Totals()
	avail := 0
	unavail := 0
	for _, p := range s.proxies.Snapshots() {
		if p.Available {
			avail++
		} else {
			unavail++
		}
	}
	return map[string]any{"total": total, "available_proxies": avail, "unavailable_proxies": unavail}
}

func (s *Server) routeData() []map[string]any {
	var out []map[string]any
	for _, route := range s.cfg.Routes {
		out = append(out, map[string]any{
			"name":         route.Name,
			"listen":       route.Listen,
			"target":       route.Target,
			"proxy_group":  route.ProxyGroup,
			"host_header":  route.HostHeader,
			"sni":          route.SNI,
			"headers":      s.logger.HeaderConfigured(route.Headers),
			"hourly_stats": s.stats.Route(route.Name),
		})
	}
	return out
}

func (s *Server) proxyData() map[string]any {
	groups := s.proxies.GroupAvailability()
	keys := make([]string, 0, len(groups))
	for k := range groups {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return map[string]any{"groups": groups, "group_names": keys, "proxies": s.proxies.Snapshots()}
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}

func randomID() string {
	var b [32]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

func clientIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

func prometheusLabel(value string) string {
	value = strings.ReplaceAll(value, "\n", " ")
	value = strings.ReplaceAll(value, "\r", " ")
	return value
}

func render(w http.ResponseWriter, tpl string, data any) {
	t := template.Must(template.New("page").Parse(baseTpl + tpl))
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_ = t.Execute(w, data)
}

const baseTpl = `<!doctype html><html><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1"><title>SOCKS5H Reverse Proxy</title><style>
body{font-family:system-ui,-apple-system,Segoe UI,sans-serif;margin:0;background:#f7f7f5;color:#1d1d1f}nav{background:#202124;color:white;padding:12px 20px;display:flex;gap:16px}nav a{color:white;text-decoration:none}main{max-width:1180px;margin:24px auto;padding:0 16px}table{border-collapse:collapse;width:100%;background:white}th,td{border:1px solid #ddd;padding:8px;text-align:left;font-size:14px}th{background:#eee}input,button{padding:9px;margin:4px 0}.ok{color:#137333}.bad{color:#b3261e}</style></head><body><nav><a href="/admin">Overview</a><a href="/admin/routes">Routes</a><a href="/admin/proxies">Proxies</a><a href="/logout">Logout</a></nav><main>{{template "content" .}}</main></body></html>`

const loginTpl = `{{define "content"}}<h1>Login</h1><form method="post"><div><input name="username" placeholder="username" autocomplete="username"></div><div><input name="password" placeholder="password" type="password" autocomplete="current-password"></div><button type="submit">Login</button></form>{{end}}`

const overviewTpl = `{{define "content"}}<h1>Overview</h1><table><tr><th>Total requests</th><td>{{.total.RequestCount}}</td></tr><tr><th>Success</th><td>{{.total.SuccessCount}}</td></tr><tr><th>Failure</th><td>{{.total.FailureCount}}</td></tr><tr><th>Average latency ms</th><td>{{printf "%.2f" .total.AvgLatencyMS}}</td></tr><tr><th>Available proxies</th><td>{{.available_proxies}}</td></tr><tr><th>Unavailable proxies</th><td>{{.unavailable_proxies}}</td></tr></table>{{end}}`

const routesTpl = `{{define "content"}}<h1>Routes</h1>{{range .}}<h2>{{.name}}</h2><table><tr><th>Listen</th><td>{{.listen}}</td></tr><tr><th>Target</th><td>{{.target}}</td></tr><tr><th>Proxy group</th><td>{{.proxy_group}}</td></tr><tr><th>Host</th><td>{{.host_header}}</td></tr><tr><th>SNI</th><td>{{.sni}}</td></tr><tr><th>Headers</th><td>{{range $k,$v := .headers}}{{$k}}={{$v}} {{end}}</td></tr></table><h3>Last 48 hours</h3><table><tr><th>Hour</th><th>Requests</th><th>Success</th><th>Failure</th><th>Avg latency ms</th></tr>{{range .hourly_stats}}<tr><td>{{.HourStart.Format "2006-01-02 15:04"}}</td><td>{{.RequestCount}}</td><td>{{.SuccessCount}}</td><td>{{.FailureCount}}</td><td>{{printf "%.2f" .AvgLatencyMS}}</td></tr>{{end}}</table>{{end}}{{end}}`

const proxiesTpl = `{{define "content"}}<h1>Proxy Groups</h1><table><tr><th>Proxy</th><th>Group</th><th>Address</th><th>Status</th><th>Weight</th><th>Health check</th><th>Latency ms</th><th>Failures</th><th>Successes</th><th>Last error</th><th>Selected</th><th>Req ok</th><th>Req fail</th></tr>{{range .proxies}}<tr><td>{{.Name}}</td><td>{{.GroupName}}</td><td>{{.Address}}</td><td>{{if .Available}}<span class="ok">available</span>{{else}}<span class="bad">unavailable</span>{{end}}</td><td>{{.Weight}}</td><td>{{.HealthCheckName}}<br>{{.HealthCheckURL}}</td><td>{{.LastLatencyMS}}</td><td>{{.ConsecutiveFailures}}</td><td>{{.ConsecutiveSuccesses}}</td><td>{{.LastError}}</td><td>{{.SelectedCount}}</td><td>{{.RequestSuccessCount}}</td><td>{{.RequestFailureCount}}</td></tr>{{end}}</table>{{end}}`

func AdminListenPublic(listen string) bool {
	host, _, err := net.SplitHostPort(listen)
	if err != nil {
		return true
	}
	return host == "" || host == "0.0.0.0" || strings.HasPrefix(host, "[::]")
}
