package config

import (
	"strings"
	"testing"
)

func minimalConfig() *Config {
	cfg := &Config{
		Server: ServerConfig{DefaultHealthCheck: "hc"},
		Admin:  AdminConfig{Enabled: true, Username: "admin", Password: "pass"},
		HealthChecks: []HealthCheckConfig{{
			Name: "hc", URL: "https://example.com/health",
		}},
		ProxyGroups: []ProxyGroupConfig{{
			Name: "g",
			Proxies: []ProxyConfig{{
				Name: "p", Address: "127.0.0.1:1080",
			}},
		}},
		Routes: []RouteConfig{{
			Name: "r", Listen: "127.0.0.1:9001", Target: "https://api.example.com", ProxyGroup: "g",
		}},
	}
	ApplyDefaults(cfg)
	return cfg
}

func TestExpandEnv(t *testing.T) {
	t.Setenv("TOKEN", "secret")
	got, err := ExpandEnv(`{"a":"Bearer ${TOKEN}"}`)
	if err != nil {
		t.Fatal(err)
	}
	if got != `{"a":"Bearer secret"}` {
		t.Fatalf("unexpected expansion: %s", got)
	}
	if _, err := ExpandEnv("${MISSING_TOKEN}"); err == nil || !strings.Contains(err.Error(), "MISSING_TOKEN") {
		t.Fatalf("expected missing env error, got %v", err)
	}
}

func TestValidateMinimalConfigAndDefaults(t *testing.T) {
	cfg := minimalConfig()
	if err := Validate(cfg); err != nil {
		t.Fatal(err)
	}
	if cfg.Server.MaxRequestBodyBytes == 0 || cfg.Routes[0].TimeoutMS == 0 {
		t.Fatal("defaults were not applied")
	}
	if cfg.Logging.LogRequestBody || cfg.Logging.LogResponseBody {
		t.Fatal("body logging must default to false")
	}
}

func TestValidateRejectsUnknownHealthCheck(t *testing.T) {
	cfg := minimalConfig()
	cfg.ProxyGroups[0].Proxies[0].HealthCheck = "missing"
	if err := Validate(cfg); err == nil || !strings.Contains(err.Error(), "health_check") {
		t.Fatalf("expected health_check validation error, got %v", err)
	}
}

func TestValidateRejectsBadRoute(t *testing.T) {
	cfg := minimalConfig()
	cfg.Routes[0].AllowedPathPrefixes = []string{"v1"}
	if err := Validate(cfg); err == nil || !strings.Contains(err.Error(), "allowed_path_prefixes") {
		t.Fatalf("expected path prefix error, got %v", err)
	}
}
