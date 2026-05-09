package proxygroup

import (
	"errors"
	"math/rand"
	"sync"
	"sync/atomic"
	"time"

	"socks5h_reverse_proxy/internal/config"
)

type Proxy struct {
	Config      config.ProxyConfig
	Health      config.HealthCheckConfig
	GroupName   string
	available   bool
	lastLatency int64
	lastError   string
	lastChecked time.Time
	failures    int
	successes   int

	selected       atomic.Uint64
	requestSuccess atomic.Uint64
	requestFailure atomic.Uint64
	healthSuccess  atomic.Uint64
	healthFailure  atomic.Uint64
	mu             sync.RWMutex
}

type Snapshot struct {
	GroupName            string    `json:"group_name"`
	Name                 string    `json:"name"`
	Address              string    `json:"address"`
	Weight               int       `json:"weight"`
	HealthCheckName      string    `json:"health_check_name"`
	HealthCheckURL       string    `json:"health_check_url"`
	Available            bool      `json:"available"`
	LastLatencyMS        int64     `json:"last_latency_ms"`
	LastError            string    `json:"last_error"`
	LastCheckedAt        time.Time `json:"last_checked_at"`
	ConsecutiveFailures  int       `json:"consecutive_failures"`
	ConsecutiveSuccesses int       `json:"consecutive_successes"`
	SelectedCount        uint64    `json:"selected_count"`
	RequestSuccessCount  uint64    `json:"request_success_count"`
	RequestFailureCount  uint64    `json:"request_failure_count"`
	HealthSuccessCount   uint64    `json:"health_success_count"`
	HealthFailureCount   uint64    `json:"health_failure_count"`
	FailThreshold        int       `json:"fail_threshold"`
	SuccessThreshold     int       `json:"success_threshold"`
}

type Group struct {
	Name     string
	Strategy string
	Proxies  []*Proxy
	rand     *rand.Rand
	mu       sync.Mutex
}

type Manager struct {
	Groups map[string]*Group
}

func NewManager(cfg *config.Config) (*Manager, error) {
	healths := config.HealthCheckMap(cfg)
	m := &Manager{Groups: map[string]*Group{}}
	for _, gc := range cfg.ProxyGroups {
		g := &Group{Name: gc.Name, Strategy: gc.Strategy, rand: rand.New(rand.NewSource(time.Now().UnixNano()))}
		for _, pc := range gc.Proxies {
			hcName := pc.HealthCheck
			if hcName == "" {
				hcName = cfg.Server.DefaultHealthCheck
			}
			hc, ok := healths[hcName]
			if !ok {
				return nil, errors.New("unknown health check")
			}
			pc.HealthCheck = hcName
			g.Proxies = append(g.Proxies, &Proxy{Config: pc, Health: hc, GroupName: gc.Name})
		}
		m.Groups[g.Name] = g
	}
	return m, nil
}

func (m *Manager) Group(name string) *Group {
	if m == nil {
		return nil
	}
	return m.Groups[name]
}

func (m *Manager) AllProxies() []*Proxy {
	var out []*Proxy
	for _, g := range m.Groups {
		out = append(out, g.Proxies...)
	}
	return out
}

func (g *Group) Select() (*Proxy, error) {
	var candidates []*Proxy
	for _, p := range g.Proxies {
		if p.IsAvailable() {
			candidates = append(candidates, p)
		}
	}
	if len(candidates) == 0 {
		return nil, errors.New("no available proxy")
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	var total int64
	weights := make([]int64, len(candidates))
	for i, p := range candidates {
		w := int64(p.Config.Weight)
		if g.Strategy == config.StrategyWeightedLatency {
			lat := p.LastLatency()
			if lat <= 0 {
				lat = 1000
			}
			w = int64(p.Config.Weight) * 1000 / lat
			if w < 1 {
				w = 1
			}
		}
		weights[i] = w
		total += w
	}
	n := g.rand.Int63n(total)
	for i, w := range weights {
		if n < w {
			candidates[i].selected.Add(1)
			return candidates[i], nil
		}
		n -= w
	}
	p := candidates[len(candidates)-1]
	p.selected.Add(1)
	return p, nil
}

func (p *Proxy) ApplyHealth(ok bool, latency time.Duration, errText string, checkedAt time.Time) {
	p.mu.Lock()
	defer p.mu.Unlock()
	firstCheck := p.lastChecked.IsZero()
	p.lastChecked = checkedAt
	if ok {
		p.healthSuccess.Add(1)
		p.successes++
		p.failures = 0
		p.lastError = ""
		p.lastLatency = latency.Milliseconds()
		if firstCheck || p.successes >= p.Health.SuccessThreshold {
			p.available = true
		}
		return
	}
	p.healthFailure.Add(1)
	p.failures++
	p.successes = 0
	p.lastError = errText
	if p.failures >= p.Health.FailThreshold {
		p.available = false
	}
}

func (p *Proxy) SetAvailable(available bool) {
	p.mu.Lock()
	p.available = available
	p.mu.Unlock()
}

func (p *Proxy) IsAvailable() bool {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.available
}

func (p *Proxy) LastLatency() int64 {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.lastLatency
}

func (p *Proxy) RecordRequest(ok bool) {
	if ok {
		p.requestSuccess.Add(1)
	} else {
		p.requestFailure.Add(1)
	}
}

func (p *Proxy) Snapshot() Snapshot {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return Snapshot{
		GroupName:            p.GroupName,
		Name:                 p.Config.Name,
		Address:              p.Config.Address,
		Weight:               p.Config.Weight,
		HealthCheckName:      p.Config.HealthCheck,
		HealthCheckURL:       p.Health.URL,
		Available:            p.available,
		LastLatencyMS:        p.lastLatency,
		LastError:            p.lastError,
		LastCheckedAt:        p.lastChecked,
		ConsecutiveFailures:  p.failures,
		ConsecutiveSuccesses: p.successes,
		SelectedCount:        p.selected.Load(),
		RequestSuccessCount:  p.requestSuccess.Load(),
		RequestFailureCount:  p.requestFailure.Load(),
		HealthSuccessCount:   p.healthSuccess.Load(),
		HealthFailureCount:   p.healthFailure.Load(),
		FailThreshold:        p.Health.FailThreshold,
		SuccessThreshold:     p.Health.SuccessThreshold,
	}
}

func (m *Manager) Snapshots() []Snapshot {
	var out []Snapshot
	for _, p := range m.AllProxies() {
		out = append(out, p.Snapshot())
	}
	return out
}

func (m *Manager) GroupAvailability() map[string][2]int {
	out := map[string][2]int{}
	for name, group := range m.Groups {
		var available int
		for _, p := range group.Proxies {
			if p.IsAvailable() {
				available++
			}
		}
		out[name] = [2]int{available, len(group.Proxies)}
	}
	return out
}

func (m *Manager) Ready() (bool, string) {
	for name, group := range m.Groups {
		ok := false
		for _, p := range group.Proxies {
			if p.IsAvailable() {
				ok = true
				break
			}
		}
		if !ok {
			return false, "proxy_group " + name + " has no available proxy"
		}
	}
	return true, "ok"
}
