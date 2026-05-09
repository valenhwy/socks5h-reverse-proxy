package stats

import (
	"sync"
	"time"
)

type RouteHourlyStats struct {
	HourStart        time.Time `json:"hour_start"`
	RequestCount     uint64    `json:"request_count"`
	SuccessCount     uint64    `json:"success_count"`
	FailureCount     uint64    `json:"failure_count"`
	AvgLatencyMS     float64   `json:"avg_latency_ms"`
	TotalLatencyMS   uint64    `json:"total_latency_ms"`
	Upstream4xxCount uint64    `json:"upstream_4xx_count"`
	Upstream5xxCount uint64    `json:"upstream_5xx_count"`
	ProxyErrorCount  uint64    `json:"proxy_error_count"`
	TimeoutCount     uint64    `json:"timeout_count"`
	StreamingCount   uint64    `json:"streaming_count"`
}

type Store struct {
	retention int
	mu        sync.RWMutex
	routes    map[string]map[time.Time]*RouteHourlyStats
}

type Record struct {
	Route       string
	Success     bool
	Latency     time.Duration
	StatusCode  int
	ProxyError  bool
	Timeout     bool
	Streaming   bool
	CompletedAt time.Time
}

func New(retentionHours int) *Store {
	if retentionHours <= 0 {
		retentionHours = 48
	}
	return &Store{retention: retentionHours, routes: map[string]map[time.Time]*RouteHourlyStats{}}
}

func (s *Store) Record(r Record) {
	if r.CompletedAt.IsZero() {
		r.CompletedAt = time.Now()
	}
	hour := r.CompletedAt.Truncate(time.Hour)
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.routes[r.Route]; !ok {
		s.routes[r.Route] = map[time.Time]*RouteHourlyStats{}
	}
	b := s.routes[r.Route][hour]
	if b == nil {
		b = &RouteHourlyStats{HourStart: hour}
		s.routes[r.Route][hour] = b
	}
	b.RequestCount++
	if r.Success {
		b.SuccessCount++
	} else {
		b.FailureCount++
	}
	lat := uint64(r.Latency.Milliseconds())
	b.TotalLatencyMS += lat
	if b.RequestCount > 0 {
		b.AvgLatencyMS = float64(b.TotalLatencyMS) / float64(b.RequestCount)
	}
	if r.StatusCode >= 400 && r.StatusCode <= 499 {
		b.Upstream4xxCount++
	}
	if r.StatusCode >= 500 && r.StatusCode <= 599 {
		b.Upstream5xxCount++
	}
	if r.ProxyError {
		b.ProxyErrorCount++
	}
	if r.Timeout {
		b.TimeoutCount++
	}
	if r.Streaming {
		b.StreamingCount++
	}
	cutoff := hour.Add(-time.Duration(s.retention-1) * time.Hour)
	for route, buckets := range s.routes {
		for h := range buckets {
			if h.Before(cutoff) {
				delete(buckets, h)
			}
		}
		if len(buckets) == 0 {
			delete(s.routes, route)
		}
	}
}

func (s *Store) Route(route string) []RouteHourlyStats {
	s.mu.RLock()
	defer s.mu.RUnlock()
	now := time.Now().Truncate(time.Hour)
	out := make([]RouteHourlyStats, 0, s.retention)
	for i := s.retention - 1; i >= 0; i-- {
		h := now.Add(-time.Duration(i) * time.Hour)
		if b := s.routes[route][h]; b != nil {
			out = append(out, *b)
		} else {
			out = append(out, RouteHourlyStats{HourStart: h})
		}
	}
	return out
}

func (s *Store) All() map[string][]RouteHourlyStats {
	s.mu.RLock()
	names := make([]string, 0, len(s.routes))
	for name := range s.routes {
		names = append(names, name)
	}
	s.mu.RUnlock()
	out := map[string][]RouteHourlyStats{}
	for _, name := range names {
		out[name] = s.Route(name)
	}
	return out
}

func (s *Store) Totals() RouteHourlyStats {
	s.mu.RLock()
	defer s.mu.RUnlock()
	var total RouteHourlyStats
	cutoff := time.Now().Add(-time.Duration(s.retention) * time.Hour)
	for _, buckets := range s.routes {
		for h, b := range buckets {
			if h.Before(cutoff) {
				continue
			}
			total.RequestCount += b.RequestCount
			total.SuccessCount += b.SuccessCount
			total.FailureCount += b.FailureCount
			total.TotalLatencyMS += b.TotalLatencyMS
			total.Upstream4xxCount += b.Upstream4xxCount
			total.Upstream5xxCount += b.Upstream5xxCount
			total.ProxyErrorCount += b.ProxyErrorCount
			total.TimeoutCount += b.TimeoutCount
			total.StreamingCount += b.StreamingCount
		}
	}
	if total.RequestCount > 0 {
		total.AvgLatencyMS = float64(total.TotalLatencyMS) / float64(total.RequestCount)
	}
	return total
}
