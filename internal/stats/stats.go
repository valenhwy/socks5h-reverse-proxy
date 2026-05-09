package stats

import (
	"sync"
	"time"
)

type RouteHourlyStats struct {
	HourStart        time.Time         `json:"hour_start"`
	RequestCount     uint64            `json:"request_count"`
	SuccessCount     uint64            `json:"success_count"`
	FailureCount     uint64            `json:"failure_count"`
	AvgLatencyMS     float64           `json:"avg_latency_ms"`
	TotalLatencyMS   uint64            `json:"total_latency_ms"`
	Upstream4xxCount uint64            `json:"upstream_4xx_count"`
	Upstream5xxCount uint64            `json:"upstream_5xx_count"`
	ProxyErrorCount  uint64            `json:"proxy_error_count"`
	TimeoutCount     uint64            `json:"timeout_count"`
	StreamingCount   uint64            `json:"streaming_count"`
	Status1xxCount   uint64            `json:"status_1xx_count"`
	Status2xxCount   uint64            `json:"status_2xx_count"`
	Status3xxCount   uint64            `json:"status_3xx_count"`
	Status4xxCount   uint64            `json:"status_4xx_count"`
	Status5xxCount   uint64            `json:"status_5xx_count"`
	ErrorTypeCounts  map[string]uint64 `json:"error_type_counts,omitempty"`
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
	ErrorType   string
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
		b = &RouteHourlyStats{HourStart: hour, ErrorTypeCounts: map[string]uint64{}}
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
	switch {
	case r.StatusCode >= 100 && r.StatusCode <= 199:
		b.Status1xxCount++
	case r.StatusCode >= 200 && r.StatusCode <= 299:
		b.Status2xxCount++
	case r.StatusCode >= 300 && r.StatusCode <= 399:
		b.Status3xxCount++
	case r.StatusCode >= 400 && r.StatusCode <= 499:
		b.Status4xxCount++
	case r.StatusCode >= 500 && r.StatusCode <= 599:
		b.Status5xxCount++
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
	if r.ErrorType != "" {
		if b.ErrorTypeCounts == nil {
			b.ErrorTypeCounts = map[string]uint64{}
		}
		b.ErrorTypeCounts[r.ErrorType]++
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
			copy := *b
			if b.ErrorTypeCounts != nil {
				copy.ErrorTypeCounts = make(map[string]uint64, len(b.ErrorTypeCounts))
				for k, v := range b.ErrorTypeCounts {
					copy.ErrorTypeCounts[k] = v
				}
			}
			out = append(out, copy)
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
			total.Status1xxCount += b.Status1xxCount
			total.Status2xxCount += b.Status2xxCount
			total.Status3xxCount += b.Status3xxCount
			total.Status4xxCount += b.Status4xxCount
			total.Status5xxCount += b.Status5xxCount
			if len(b.ErrorTypeCounts) > 0 {
				if total.ErrorTypeCounts == nil {
					total.ErrorTypeCounts = map[string]uint64{}
				}
				for k, v := range b.ErrorTypeCounts {
					total.ErrorTypeCounts[k] += v
				}
			}
		}
	}
	if total.RequestCount > 0 {
		total.AvgLatencyMS = float64(total.TotalLatencyMS) / float64(total.RequestCount)
	}
	return total
}
