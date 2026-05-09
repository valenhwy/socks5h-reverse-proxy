package proxygroup

import (
	"testing"
	"time"

	"socks5h_reverse_proxy/internal/config"
)

func testManager(strategy string) *Manager {
	cfg := &config.Config{
		Server:       config.ServerConfig{DefaultHealthCheck: "hc", HealthCheckIntervalSeconds: 300},
		Admin:        config.AdminConfig{Enabled: false, LoginMaxFailures: 5, LoginLockoutSeconds: 300},
		Stats:        config.StatsConfig{RetentionHours: 48, BucketMinutes: 60},
		HealthChecks: []config.HealthCheckConfig{{Name: "hc", URL: "https://example.com", Method: "GET", ExpectedStatus: []int{200}, TimeoutMS: 1000, FailThreshold: 2, SuccessThreshold: 2}},
		ProxyGroups: []config.ProxyGroupConfig{{Name: "g", Strategy: strategy, Proxies: []config.ProxyConfig{
			{Name: "a", Address: "127.0.0.1:1080", Weight: 10},
			{Name: "b", Address: "127.0.0.1:1081", Weight: 1},
		}}},
		Routes: []config.RouteConfig{{Name: "r", Listen: "127.0.0.1:9001", Target: "https://example.com", ProxyGroup: "g", TimeoutMS: 1000, StreamingIdleTimeoutMS: 1000}},
	}
	config.ApplyDefaults(cfg)
	m, err := NewManager(cfg)
	if err != nil {
		panic(err)
	}
	for _, p := range m.AllProxies() {
		p.SetAvailable(true)
	}
	return m
}

func TestHealthStateThresholds(t *testing.T) {
	m := testManager(config.StrategyWeightedRandom)
	p := m.AllProxies()[0]
	p.SetAvailable(true)
	p.ApplyHealth(false, 0, "timeout", time.Now())
	if !p.IsAvailable() {
		t.Fatal("one failure should not mark unavailable")
	}
	p.ApplyHealth(false, 0, "timeout", time.Now())
	if p.IsAvailable() {
		t.Fatal("two failures should mark unavailable")
	}
	p.ApplyHealth(true, time.Millisecond, "", time.Now())
	if p.IsAvailable() {
		t.Fatal("one success should not recover")
	}
	p.ApplyHealth(true, time.Millisecond, "", time.Now())
	if !p.IsAvailable() {
		t.Fatal("two successes should recover")
	}
}

func TestWeightedRandomSelectsAvailableOnly(t *testing.T) {
	m := testManager(config.StrategyWeightedRandom)
	group := m.Group("g")
	group.Proxies[0].SetAvailable(false)
	for i := 0; i < 10; i++ {
		p, err := group.Select()
		if err != nil {
			t.Fatal(err)
		}
		if p.Config.Name != "b" {
			t.Fatalf("selected unavailable proxy: %s", p.Config.Name)
		}
	}
}

func TestWeightedLatencyPrefersLowerLatencyOverTime(t *testing.T) {
	m := testManager(config.StrategyWeightedLatency)
	group := m.Group("g")
	group.Proxies[0].ApplyHealth(true, 10*time.Millisecond, "", time.Now())
	group.Proxies[1].ApplyHealth(true, 1000*time.Millisecond, "", time.Now())
	countA := 0
	for i := 0; i < 200; i++ {
		p, err := group.Select()
		if err != nil {
			t.Fatal(err)
		}
		if p.Config.Name == "a" {
			countA++
		}
	}
	if countA < 150 {
		t.Fatalf("expected low-latency proxy to dominate, got %d/200", countA)
	}
}
