package stats

import (
	"testing"
	"time"
)

func TestStatsBucketsAndTotals(t *testing.T) {
	s := New(48)
	now := time.Now().Truncate(time.Hour)
	s.Record(Record{Route: "r", Success: true, Latency: 100 * time.Millisecond, StatusCode: 200, CompletedAt: now})
	s.Record(Record{Route: "r", Success: false, Latency: 300 * time.Millisecond, StatusCode: 502, ProxyError: true, CompletedAt: now})
	total := s.Totals()
	if total.RequestCount != 2 || total.SuccessCount != 1 || total.FailureCount != 1 || total.ProxyErrorCount != 1 {
		t.Fatalf("bad totals: %+v", total)
	}
	if total.AvgLatencyMS != 200 {
		t.Fatalf("bad avg latency: %f", total.AvgLatencyMS)
	}
	if got := len(s.Route("r")); got != 48 {
		t.Fatalf("expected 48 buckets, got %d", got)
	}
}
