package reverseproxy

import (
	"fmt"
	"net/http"
	"sync"
	"time"

	"socks5h_reverse_proxy/internal/proxygroup"
	"socks5h_reverse_proxy/internal/socks"
)

type transportPool struct {
	mu         sync.Mutex
	transports map[string]*http.Transport
	timeout    time.Duration
}

func newTransportPool(timeout time.Duration) *transportPool {
	return &transportPool{transports: map[string]*http.Transport{}, timeout: timeout}
}

func (p *transportPool) transport(proxy *proxygroup.Proxy, sni string) (*http.Transport, error) {
	key := fmt.Sprintf("%s\x00%s\x00%s\x00%s\x00%s", proxy.GroupName, proxy.Config.Name, proxy.Config.Address, proxy.Config.Username, sni)
	p.mu.Lock()
	defer p.mu.Unlock()
	if transport := p.transports[key]; transport != nil {
		return transport, nil
	}
	transport, err := socks.NewTransport(socks.Config{
		Address:  proxy.Config.Address,
		Username: proxy.Config.Username,
		Password: proxy.Config.Password,
		SNI:      sni,
	}, p.timeout)
	if err != nil {
		return nil, err
	}
	p.transports[key] = transport
	return transport, nil
}

func (p *transportPool) closeIdleConnections() {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, transport := range p.transports {
		transport.CloseIdleConnections()
	}
}
