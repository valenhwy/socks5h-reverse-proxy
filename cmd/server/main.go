package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/signal"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"socks5h_reverse_proxy/internal/admin"
	"socks5h_reverse_proxy/internal/config"
	"socks5h_reverse_proxy/internal/health"
	"socks5h_reverse_proxy/internal/logging"
	"socks5h_reverse_proxy/internal/proxygroup"
	"socks5h_reverse_proxy/internal/reverseproxy"
	"socks5h_reverse_proxy/internal/stats"
)

func main() {
	configPathFlag := flag.String("config", "", "config file path")
	configCheck := flag.Bool("config-check", false, "load and validate config, then exit")
	healthURL := flag.String("healthcheck", "", "healthcheck URL")
	flag.Parse()

	if *healthURL != "" {
		os.Exit(runHealthcheck(*healthURL))
	}
	configPath := *configPathFlag
	if configPath == "" {
		configPath = os.Getenv("CONFIG_PATH")
	}
	if configPath == "" {
		configPath = "./config.json"
	}
	cfg, err := config.Load(configPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "%v\n", err)
		os.Exit(1)
	}
	if *configCheck {
		fmt.Println("config ok")
		return
	}
	logger := logging.New(cfg.Logging.RedactHeaders, cfg.Logging.RedactQueryParams)
	proxies, err := proxygroup.NewManager(cfg)
	if err != nil {
		fmt.Fprintf(os.Stderr, "%v\n", err)
		os.Exit(1)
	}
	store := stats.New(cfg.Stats.RetentionHours)
	var routeStarted atomic.Bool
	var globalSem chan struct{}
	if cfg.Server.MaxConcurrentRequests > 0 {
		globalSem = make(chan struct{}, cfg.Server.MaxConcurrentRequests)
	}

	var servers []*http.Server
	var listeners []net.Listener
	var routeHandlers []*reverseproxy.Handler
	for _, route := range cfg.Routes {
		group := proxies.Group(route.ProxyGroup)
		handler, err := reverseproxy.NewHandler(route, group, store, logger, cfg.Server.MaxRequestBodyBytes, globalSem, &routeStarted)
		if err != nil {
			fmt.Fprintf(os.Stderr, "%v\n", err)
			os.Exit(1)
		}
		routeHandlers = append(routeHandlers, handler)
		ln, err := net.Listen("tcp", route.Listen)
		if err != nil {
			fmt.Fprintf(os.Stderr, "listen %s: %v\n", route.Listen, err)
			os.Exit(1)
		}
		listeners = append(listeners, ln)
		servers = append(servers, &http.Server{
			Handler:           handler,
			ReadHeaderTimeout: time.Duration(cfg.Server.ReadHeaderTimeoutSeconds) * time.Second,
			IdleTimeout:       time.Duration(cfg.Server.IdleTimeoutSeconds) * time.Second,
			MaxHeaderBytes:    cfg.Server.MaxHeaderBytes,
		})
		logger.Info(map[string]any{"msg": "route listener ready", "route": route.Name, "listen": route.Listen})
	}
	if cfg.Admin.Enabled || cfg.Observability.HealthzEnabled || cfg.Observability.ReadyzEnabled || cfg.Observability.MetricsEnabled {
		adminServer := admin.New(cfg, proxies, store, logger, routeStarted.Load)
		ln, err := net.Listen("tcp", cfg.Admin.Listen)
		if err != nil {
			fmt.Fprintf(os.Stderr, "listen admin %s: %v\n", cfg.Admin.Listen, err)
			os.Exit(1)
		}
		listeners = append(listeners, ln)
		servers = append(servers, &http.Server{
			Handler:           adminServer.Handler(),
			ReadHeaderTimeout: time.Duration(cfg.Server.ReadHeaderTimeoutSeconds) * time.Second,
			IdleTimeout:       time.Duration(cfg.Server.IdleTimeoutSeconds) * time.Second,
			MaxHeaderBytes:    cfg.Server.MaxHeaderBytes,
		})
		logger.Info(map[string]any{"msg": "admin listener ready", "listen": cfg.Admin.Listen})
	}

	checker := health.New(proxies, time.Duration(cfg.Server.HealthCheckIntervalSeconds)*time.Second)
	checker.Start()

	var wg sync.WaitGroup
	for i, srv := range servers {
		wg.Add(1)
		go func(server *http.Server, ln net.Listener) {
			defer wg.Done()
			if err := server.Serve(ln); err != nil && err != http.ErrServerClosed {
				logger.Error(map[string]any{"msg": "server stopped unexpectedly", "error": err.Error()})
			}
		}(srv, listeners[i])
	}
	routeStarted.Store(true)

	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)
	<-sigCh
	logger.Info(map[string]any{"msg": "shutdown started"})
	ctx, cancel := context.WithTimeout(context.Background(), time.Duration(cfg.Server.ShutdownTimeoutSeconds)*time.Second)
	defer cancel()
	for _, srv := range servers {
		_ = srv.Shutdown(ctx)
	}
	for _, handler := range routeHandlers {
		handler.CloseIdleConnections()
	}
	checker.Stop()
	wg.Wait()
	logger.Info(map[string]any{"msg": "shutdown complete"})
}

func runHealthcheck(rawurl string) int {
	client := &http.Client{Timeout: 5 * time.Second}
	resp, err := client.Get(rawurl)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, resp.Body)
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		fmt.Fprintf(os.Stderr, "unexpected status: %d\n", resp.StatusCode)
		return 1
	}
	return 0
}
