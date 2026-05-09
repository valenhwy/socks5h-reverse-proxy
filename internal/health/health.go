package health

import (
	"context"
	"fmt"
	"io"
	"math/rand"
	"net/http"
	"strings"
	"time"

	"socks5h_reverse_proxy/internal/proxygroup"
	"socks5h_reverse_proxy/internal/socks"
)

type Checker struct {
	manager  *proxygroup.Manager
	interval time.Duration
	stop     chan struct{}
	done     chan struct{}
}

func New(manager *proxygroup.Manager, interval time.Duration) *Checker {
	return &Checker{manager: manager, interval: interval, stop: make(chan struct{}), done: make(chan struct{})}
}

func (c *Checker) Start() {
	go func() {
		defer close(c.done)
		c.CheckOnce(context.Background())
		timer := time.NewTimer(c.jitteredInterval())
		defer timer.Stop()
		for {
			select {
			case <-c.stop:
				return
			case <-timer.C:
				c.CheckOnce(context.Background())
				timer.Reset(c.jitteredInterval())
			}
		}
	}()
}

func (c *Checker) Stop() {
	close(c.stop)
	<-c.done
}

func (c *Checker) CheckOnce(ctx context.Context) {
	sem := make(chan struct{}, 8)
	done := make(chan struct{})
	var count int
	for _, p := range c.manager.AllProxies() {
		count++
		go func(proxy *proxygroup.Proxy) {
			sem <- struct{}{}
			defer func() {
				<-sem
				done <- struct{}{}
			}()
			c.checkProxy(ctx, proxy)
		}(p)
	}
	for i := 0; i < count; i++ {
		<-done
	}
}

func (c *Checker) checkProxy(ctx context.Context, p *proxygroup.Proxy) {
	hc := p.Health
	timeout := time.Duration(hc.TimeoutMS) * time.Millisecond
	reqCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	transport, err := socks.NewTransport(socks.Config{
		Address:  p.Config.Address,
		Username: p.Config.Username,
		Password: p.Config.Password,
		SNI:      "",
	}, timeout)
	if err != nil {
		p.ApplyHealth(false, 0, "socks_error", time.Now())
		return
	}
	defer transport.CloseIdleConnections()
	client := &http.Client{Transport: transport, Timeout: timeout}
	req, err := http.NewRequestWithContext(reqCtx, hc.Method, hc.URL, nil)
	if err != nil {
		p.ApplyHealth(false, 0, "invalid_health_request", time.Now())
		return
	}
	start := time.Now()
	resp, err := client.Do(req)
	latency := time.Since(start)
	if err != nil {
		p.ApplyHealth(false, 0, classify(err), time.Now())
		return
	}
	defer resp.Body.Close()
	_, _ = io.CopyN(io.Discard, resp.Body, 1024)
	for _, expected := range hc.ExpectedStatus {
		if resp.StatusCode == expected {
			p.ApplyHealth(true, latency, "", time.Now())
			return
		}
	}
	p.ApplyHealth(false, latency, fmt.Sprintf("unexpected_status_%d", resp.StatusCode), time.Now())
}

func (c *Checker) jitteredInterval() time.Duration {
	jitter := time.Duration(rand.Int63n(int64(c.interval / 10)))
	return c.interval + jitter
}

func classify(err error) string {
	text := strings.ToLower(err.Error())
	switch {
	case strings.Contains(text, "timeout"), strings.Contains(text, "deadline exceeded"):
		return "timeout"
	case strings.Contains(text, "tls"):
		return "tls_error"
	default:
		return "socks_error"
	}
}
