package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strings"

	"golang.org/x/net/http/httpguts"
)

const (
	StrategyWeightedRandom  = "weighted_random"
	StrategyWeightedLatency = "weighted_latency"
)

type Config struct {
	Server        ServerConfig        `json:"server"`
	Admin         AdminConfig         `json:"admin"`
	HealthChecks  []HealthCheckConfig `json:"health_checks"`
	ProxyGroups   []ProxyGroupConfig  `json:"proxy_groups"`
	Routes        []RouteConfig       `json:"routes"`
	Stats         StatsConfig         `json:"stats"`
	Observability ObservabilityConfig `json:"observability"`
	Logging       LoggingConfig       `json:"logging"`
}

type ServerConfig struct {
	HealthCheckIntervalSeconds int    `json:"health_check_interval_seconds"`
	DefaultHealthCheck         string `json:"default_health_check"`
	ShutdownTimeoutSeconds     int    `json:"shutdown_timeout_seconds"`
	ReadHeaderTimeoutSeconds   int    `json:"read_header_timeout_seconds"`
	IdleTimeoutSeconds         int    `json:"idle_timeout_seconds"`
	MaxHeaderBytes             int    `json:"max_header_bytes"`
	MaxRequestBodyBytes        int64  `json:"max_request_body_bytes"`
	MaxConcurrentRequests      int    `json:"max_concurrent_requests"`
}

type AdminConfig struct {
	Enabled             bool   `json:"enabled"`
	Listen              string `json:"listen"`
	Username            string `json:"username"`
	Password            string `json:"password"`
	SessionCookieSecure bool   `json:"session_cookie_secure"`
	LoginMaxFailures    int    `json:"login_max_failures"`
	LoginLockoutSeconds int    `json:"login_lockout_seconds"`
}

type HealthCheckConfig struct {
	Name             string `json:"name"`
	URL              string `json:"url"`
	Method           string `json:"method"`
	ExpectedStatus   []int  `json:"expected_status"`
	TimeoutMS        int    `json:"timeout_ms"`
	FailThreshold    int    `json:"fail_threshold"`
	SuccessThreshold int    `json:"success_threshold"`
}

type ProxyGroupConfig struct {
	Name     string        `json:"name"`
	Strategy string        `json:"strategy"`
	Proxies  []ProxyConfig `json:"proxies"`
}

type ProxyConfig struct {
	Name        string `json:"name"`
	Address     string `json:"address"`
	Username    string `json:"username"`
	Password    string `json:"password"`
	Weight      int    `json:"weight"`
	HealthCheck string `json:"health_check"`
}

type RouteConfig struct {
	Name                   string            `json:"name"`
	Listen                 string            `json:"listen"`
	Target                 string            `json:"target"`
	ProxyGroup             string            `json:"proxy_group"`
	HostHeader             string            `json:"host_header"`
	SNI                    string            `json:"sni"`
	AllowedMethods         []string          `json:"allowed_methods"`
	AllowedPathPrefixes    []string          `json:"allowed_path_prefixes"`
	Headers                map[string]string `json:"headers"`
	HeaderMode             string            `json:"header_mode"`
	DebugHeader            string            `json:"debug_header"`
	DebugHeaderValue       string            `json:"debug_header_value"`
	TimeoutMS              int               `json:"timeout_ms"`
	StreamingIdleTimeoutMS int               `json:"streaming_idle_timeout_ms"`
	MaxConcurrentRequests  int               `json:"max_concurrent_requests"`
	Streaming              bool              `json:"streaming"`
}

type StatsConfig struct {
	Enabled        bool `json:"enabled"`
	RetentionHours int  `json:"retention_hours"`
	BucketMinutes  int  `json:"bucket_minutes"`
}

type ObservabilityConfig struct {
	HealthzEnabled bool `json:"healthz_enabled"`
	ReadyzEnabled  bool `json:"readyz_enabled"`
	MetricsEnabled bool `json:"metrics_enabled"`
	PprofEnabled   bool `json:"pprof_enabled"`
}

type LoggingConfig struct {
	Level             string   `json:"level"`
	RedactHeaders     []string `json:"redact_headers"`
	RedactQueryParams []string `json:"redact_query_params"`
	LogRequestBody    bool     `json:"log_request_body"`
	LogResponseBody   bool     `json:"log_response_body"`
}

var envPattern = regexp.MustCompile(`\$\{([A-Za-z_][A-Za-z0-9_]*)\}`)

func Load(path string) (*Config, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	expanded, err := ExpandEnv(string(raw))
	if err != nil {
		return nil, err
	}
	var cfg Config
	if err := json.Unmarshal([]byte(expanded), &cfg); err != nil {
		return nil, err
	}
	ApplyDefaults(&cfg)
	if err := Validate(&cfg); err != nil {
		return nil, err
	}
	return &cfg, nil
}

func ExpandEnv(input string) (string, error) {
	var missing []string
	out := envPattern.ReplaceAllStringFunc(input, func(match string) string {
		name := envPattern.FindStringSubmatch(match)[1]
		value, ok := os.LookupEnv(name)
		if !ok {
			missing = append(missing, name)
			return match
		}
		return value
	})
	if len(missing) > 0 {
		return "", fmt.Errorf("missing required environment variable: %s", missing[0])
	}
	return out, nil
}

func ApplyDefaults(cfg *Config) {
	if cfg.Server.HealthCheckIntervalSeconds == 0 {
		cfg.Server.HealthCheckIntervalSeconds = 300
	}
	if cfg.Server.ShutdownTimeoutSeconds == 0 {
		cfg.Server.ShutdownTimeoutSeconds = 10
	}
	if cfg.Server.ReadHeaderTimeoutSeconds == 0 {
		cfg.Server.ReadHeaderTimeoutSeconds = 10
	}
	if cfg.Server.IdleTimeoutSeconds == 0 {
		cfg.Server.IdleTimeoutSeconds = 120
	}
	if cfg.Server.MaxHeaderBytes == 0 {
		cfg.Server.MaxHeaderBytes = 1 << 20
	}
	if cfg.Server.MaxRequestBodyBytes == 0 {
		cfg.Server.MaxRequestBodyBytes = 100 << 20
	}
	if cfg.Admin.Listen == "" {
		cfg.Admin.Listen = "127.0.0.1:8080"
	}
	if cfg.Admin.LoginMaxFailures == 0 {
		cfg.Admin.LoginMaxFailures = 5
	}
	if cfg.Admin.LoginLockoutSeconds == 0 {
		cfg.Admin.LoginLockoutSeconds = 300
	}
	if cfg.Stats.RetentionHours == 0 {
		cfg.Stats.RetentionHours = 48
	}
	if cfg.Stats.BucketMinutes == 0 {
		cfg.Stats.BucketMinutes = 60
	}
	if !cfg.Observability.HealthzEnabled && !cfg.Observability.ReadyzEnabled && !cfg.Observability.MetricsEnabled {
		cfg.Observability.HealthzEnabled = true
		cfg.Observability.ReadyzEnabled = true
		cfg.Observability.MetricsEnabled = true
	}
	if cfg.Logging.Level == "" {
		cfg.Logging.Level = "info"
	}
	if len(cfg.Logging.RedactHeaders) == 0 {
		cfg.Logging.RedactHeaders = []string{"Authorization", "Proxy-Authorization", "x-api-key", "x-goog-api-key", "Cookie", "Set-Cookie", "OpenAI-Organization", "OpenAI-Project"}
	}
	if len(cfg.Logging.RedactQueryParams) == 0 {
		cfg.Logging.RedactQueryParams = []string{"key", "api_key", "access_token"}
	}
	for gi := range cfg.ProxyGroups {
		if cfg.ProxyGroups[gi].Strategy == "" {
			cfg.ProxyGroups[gi].Strategy = StrategyWeightedRandom
		}
		for pi := range cfg.ProxyGroups[gi].Proxies {
			if cfg.ProxyGroups[gi].Proxies[pi].Weight == 0 {
				cfg.ProxyGroups[gi].Proxies[pi].Weight = 1
			}
		}
	}
	for ri := range cfg.Routes {
		if cfg.Routes[ri].HeaderMode == "" {
			cfg.Routes[ri].HeaderMode = "override"
		}
		if cfg.Routes[ri].DebugHeader == "" {
			cfg.Routes[ri].DebugHeader = "X-SRP-Debug-IP"
		}
		if cfg.Routes[ri].DebugHeaderValue == "" {
			cfg.Routes[ri].DebugHeaderValue = "1"
		}
		if cfg.Routes[ri].TimeoutMS == 0 {
			cfg.Routes[ri].TimeoutMS = 120000
		}
		if cfg.Routes[ri].StreamingIdleTimeoutMS == 0 {
			cfg.Routes[ri].StreamingIdleTimeoutMS = 300000
		}
		cfg.Routes[ri].Streaming = true
	}
	for hi := range cfg.HealthChecks {
		if cfg.HealthChecks[hi].Method == "" {
			cfg.HealthChecks[hi].Method = http.MethodGet
		}
		if len(cfg.HealthChecks[hi].ExpectedStatus) == 0 {
			cfg.HealthChecks[hi].ExpectedStatus = []int{200, 204}
		}
		if cfg.HealthChecks[hi].TimeoutMS == 0 {
			cfg.HealthChecks[hi].TimeoutMS = 5000
		}
		if cfg.HealthChecks[hi].FailThreshold == 0 {
			cfg.HealthChecks[hi].FailThreshold = 2
		}
		if cfg.HealthChecks[hi].SuccessThreshold == 0 {
			cfg.HealthChecks[hi].SuccessThreshold = 2
		}
	}
}

func Validate(cfg *Config) error {
	if len(cfg.HealthChecks) == 0 {
		return errors.New("invalid config: health_checks must contain at least one item")
	}
	healths := map[string]HealthCheckConfig{}
	for i, hc := range cfg.HealthChecks {
		p := fmt.Sprintf("health_checks[%d]", i)
		if hc.Name == "" {
			return fmt.Errorf("invalid config: %s.name is required", p)
		}
		if _, ok := healths[hc.Name]; ok {
			return fmt.Errorf("invalid config: %s.name duplicates %q", p, hc.Name)
		}
		u, err := url.Parse(hc.URL)
		if err != nil || u.Scheme == "" || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
			return fmt.Errorf("invalid config: %s.url must be a valid http/https URL", p)
		}
		if hc.Method != http.MethodGet && hc.Method != http.MethodHead {
			return fmt.Errorf("invalid config: %s.method must be GET or HEAD", p)
		}
		if len(hc.ExpectedStatus) == 0 {
			return fmt.Errorf("invalid config: %s.expected_status must not be empty", p)
		}
		for j, st := range hc.ExpectedStatus {
			if st < 100 || st > 599 {
				return fmt.Errorf("invalid config: %s.expected_status[%d] is invalid", p, j)
			}
		}
		if hc.TimeoutMS <= 0 || hc.FailThreshold <= 0 || hc.SuccessThreshold <= 0 {
			return fmt.Errorf("invalid config: %s timeout_ms/fail_threshold/success_threshold must be greater than 0", p)
		}
		healths[hc.Name] = hc
	}
	if cfg.Server.DefaultHealthCheck == "" {
		return errors.New("invalid config: server.default_health_check is required")
	}
	if _, ok := healths[cfg.Server.DefaultHealthCheck]; !ok {
		return fmt.Errorf("invalid config: server.default_health_check references unknown health_check %q", cfg.Server.DefaultHealthCheck)
	}
	if cfg.Server.HealthCheckIntervalSeconds < 30 {
		return errors.New("invalid config: server.health_check_interval_seconds cannot be less than 30")
	}
	if cfg.Server.ReadHeaderTimeoutSeconds <= 0 || cfg.Server.IdleTimeoutSeconds <= 0 || cfg.Server.MaxHeaderBytes <= 0 || cfg.Server.MaxRequestBodyBytes <= 0 || cfg.Server.MaxConcurrentRequests < 0 {
		return errors.New("invalid config: server timeout and resource limits are invalid")
	}
	if len(cfg.ProxyGroups) == 0 {
		return errors.New("invalid config: proxy_groups must contain at least one item")
	}
	groups := map[string]struct{}{}
	for gi, group := range cfg.ProxyGroups {
		p := fmt.Sprintf("proxy_groups[%d]", gi)
		if group.Name == "" {
			return fmt.Errorf("invalid config: %s.name is required", p)
		}
		if _, ok := groups[group.Name]; ok {
			return fmt.Errorf("invalid config: %s.name duplicates %q", p, group.Name)
		}
		if group.Strategy != StrategyWeightedRandom && group.Strategy != StrategyWeightedLatency {
			return fmt.Errorf("invalid config: %s.strategy must be weighted_random or weighted_latency", p)
		}
		if len(group.Proxies) == 0 {
			return fmt.Errorf("invalid config: %s.proxies must contain at least one item", p)
		}
		names := map[string]struct{}{}
		for pi, proxy := range group.Proxies {
			pp := fmt.Sprintf("%s.proxies[%d]", p, pi)
			if proxy.Name == "" {
				return fmt.Errorf("invalid config: %s.name is required", pp)
			}
			if _, ok := names[proxy.Name]; ok {
				return fmt.Errorf("invalid config: %s.name duplicates %q", pp, proxy.Name)
			}
			if _, _, err := net.SplitHostPort(proxy.Address); err != nil {
				return fmt.Errorf("invalid config: %s.address must be host:port", pp)
			}
			if proxy.Weight <= 0 {
				return fmt.Errorf("invalid config: %s.weight must be greater than 0", pp)
			}
			if proxy.HealthCheck != "" {
				if _, ok := healths[proxy.HealthCheck]; !ok {
					return fmt.Errorf("invalid config: %s.health_check references unknown health_check %q", pp, proxy.HealthCheck)
				}
			}
			names[proxy.Name] = struct{}{}
		}
		groups[group.Name] = struct{}{}
	}
	if len(cfg.Routes) == 0 {
		return errors.New("invalid config: routes must contain at least one item")
	}
	routeNames := map[string]struct{}{}
	listens := map[string]struct{}{}
	for i, route := range cfg.Routes {
		p := fmt.Sprintf("routes[%d]", i)
		if route.Name == "" {
			return fmt.Errorf("invalid config: %s.name is required", p)
		}
		if _, ok := routeNames[route.Name]; ok {
			return fmt.Errorf("invalid config: %s.name duplicates %q", p, route.Name)
		}
		if route.Listen == "" {
			return fmt.Errorf("invalid config: %s.listen is required", p)
		}
		if _, _, err := net.SplitHostPort(route.Listen); err != nil {
			return fmt.Errorf("invalid config: %s.listen must be host:port", p)
		}
		if _, ok := listens[route.Listen]; ok {
			return fmt.Errorf("invalid config: %s.listen duplicates %q", p, route.Listen)
		}
		u, err := url.Parse(route.Target)
		if err != nil || u.Scheme == "" || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
			return fmt.Errorf("invalid config: %s.target must be a valid http/https URL", p)
		}
		if _, ok := groups[route.ProxyGroup]; !ok {
			return fmt.Errorf("invalid config: %s.proxy_group references unknown proxy_group %q", p, route.ProxyGroup)
		}
		if route.HostHeader != "" && !validHost(route.HostHeader) {
			return fmt.Errorf("invalid config: %s.host_header is invalid", p)
		}
		if route.SNI != "" && !validHostname(route.SNI) {
			return fmt.Errorf("invalid config: %s.sni is invalid", p)
		}
		for j, method := range route.AllowedMethods {
			if !validMethod(method) {
				return fmt.Errorf("invalid config: %s.allowed_methods[%d] is invalid", p, j)
			}
		}
		for j, prefix := range route.AllowedPathPrefixes {
			if !strings.HasPrefix(prefix, "/") {
				return fmt.Errorf("invalid config: %s.allowed_path_prefixes[%d] must start with /", p, j)
			}
		}
		for key := range route.Headers {
			if !httpguts.ValidHeaderFieldName(key) {
				return fmt.Errorf("invalid config: %s.headers contains invalid header %q", p, key)
			}
		}
		if route.HeaderMode != "override" {
			return fmt.Errorf("invalid config: %s.header_mode only supports override", p)
		}
		if route.DebugHeader != "" && !httpguts.ValidHeaderFieldName(route.DebugHeader) {
			return fmt.Errorf("invalid config: %s.debug_header is invalid", p)
		}
		if route.DebugHeader != "" && route.DebugHeaderValue == "" {
			return fmt.Errorf("invalid config: %s.debug_header_value cannot be empty when debug_header is set", p)
		}
		if route.TimeoutMS <= 0 || route.StreamingIdleTimeoutMS <= 0 || route.MaxConcurrentRequests < 0 {
			return fmt.Errorf("invalid config: %s timeout and concurrency settings are invalid", p)
		}
		routeNames[route.Name] = struct{}{}
		listens[route.Listen] = struct{}{}
	}
	if cfg.Admin.Enabled {
		if cfg.Admin.Username == "" || cfg.Admin.Password == "" {
			return errors.New("invalid config: admin.username and admin.password are required when admin.enabled=true")
		}
		if _, _, err := net.SplitHostPort(cfg.Admin.Listen); err != nil {
			return errors.New("invalid config: admin.listen must be host:port")
		}
	}
	if cfg.Admin.LoginMaxFailures <= 0 || cfg.Admin.LoginLockoutSeconds <= 0 {
		return errors.New("invalid config: admin login limits are invalid")
	}
	if cfg.Stats.RetentionHours != 48 || cfg.Stats.BucketMinutes != 60 {
		return errors.New("invalid config: stats.retention_hours must be 48 and stats.bucket_minutes must be 60 in the first version")
	}
	if cfg.Observability.PprofEnabled && !isLocalListen(cfg.Admin.Listen) {
		return errors.New("invalid config: pprof_enabled=true requires admin.listen to bind localhost")
	}
	for i, name := range cfg.Logging.RedactQueryParams {
		if name == "" {
			return fmt.Errorf("invalid config: logging.redact_query_params[%d] cannot be empty", i)
		}
	}
	return nil
}

func validMethod(method string) bool {
	if method == "" {
		return false
	}
	for _, r := range method {
		if r < 'A' || r > 'Z' {
			return false
		}
	}
	return true
}

func validHost(host string) bool {
	if strings.Contains(host, "://") || strings.ContainsAny(host, " \t\r\n") {
		return false
	}
	if strings.Contains(host, ":") {
		h, p, err := net.SplitHostPort(host)
		return err == nil && h != "" && p != ""
	}
	return validHostname(host)
}

func validHostname(host string) bool {
	if host == "" || strings.ContainsAny(host, " \t\r\n/") {
		return false
	}
	if ip := net.ParseIP(host); ip != nil {
		return true
	}
	trimmed := strings.TrimSuffix(host, ".")
	if len(trimmed) == 0 || len(trimmed) > 253 {
		return false
	}
	for _, label := range strings.Split(trimmed, ".") {
		if label == "" || len(label) > 63 || strings.HasPrefix(label, "-") || strings.HasSuffix(label, "-") {
			return false
		}
		for _, r := range label {
			if (r < 'a' || r > 'z') && (r < 'A' || r > 'Z') && (r < '0' || r > '9') && r != '-' {
				return false
			}
		}
	}
	return true
}

func isLocalListen(listen string) bool {
	host, _, err := net.SplitHostPort(listen)
	if err != nil {
		return false
	}
	return host == "127.0.0.1" || host == "localhost" || host == "::1"
}

func HealthCheckMap(cfg *Config) map[string]HealthCheckConfig {
	out := make(map[string]HealthCheckConfig, len(cfg.HealthChecks))
	for _, hc := range cfg.HealthChecks {
		out[hc.Name] = hc
	}
	return out
}
