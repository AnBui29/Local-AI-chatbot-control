package botmanager

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"path/filepath"
	"strings"
	"sync"

	"botcontrolplane/internal/apierr"
	"botcontrolplane/internal/config"
	"botcontrolplane/internal/proxy"
	"botcontrolplane/internal/store"
)

const gowaPoolPortSpan = 400

// GOWAPool owns one GOWA process per proxy. Bots that choose the same proxy
// share its gateway, while each different proxy has its own outbound path.
type GOWAPool struct {
	settings *config.Settings
	db       *store.DB

	mu      sync.Mutex
	servers map[string]*GOWAServer
}

func NewGOWAPool(settings *config.Settings, db *store.DB) *GOWAPool {
	return &GOWAPool{
		settings: settings,
		db:       db,
		servers:  map[string]*GOWAServer{},
	}
}

func (p *GOWAPool) ForProxy(proxyID string, value proxy.Proxy) (*GOWAServer, *apierr.Error) {
	proxyID = strings.TrimSpace(proxyID)
	if proxyID == "" {
		return nil, apierr.Raise("PROXY_REQUIRED", map[string]any{
			"message": "Bot chưa được gán proxy.",
		})
	}
	if p == nil || p.settings == nil || p.db == nil {
		return nil, apierr.Raise("WORKER_UNAVAILABLE", map[string]any{
			"reason": "Chưa cấu hình GOWA cho proxy này.",
		})
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if server := p.servers[proxyID]; server != nil {
		return server, nil
	}
	instance, found, err := p.db.GetGOWAInstance(proxyID)
	if err != nil {
		return nil, apierr.Unexpected(err)
	}
	if !found || instance.Port <= 0 || strings.TrimSpace(instance.DataDir) == "" {
		allocated, apiErr := p.allocateLocked(proxyID)
		if apiErr != nil {
			return nil, apiErr
		}
		if err := p.db.SaveGOWAInstance(allocated); err != nil {
			return nil, apierr.Unexpected(err)
		}
		instance = allocated
	}
	server := NewGOWAServerFor(
		p.settings,
		instance.DataDir,
		fmt.Sprintf("http://127.0.0.1:%d", instance.Port),
		value,
	)
	p.servers[proxyID] = server
	return server, nil
}

func (p *GOWAPool) StopAll() {
	if p == nil {
		return
	}
	p.mu.Lock()
	servers := make([]*GOWAServer, 0, len(p.servers))
	for _, server := range p.servers {
		servers = append(servers, server)
	}
	p.servers = map[string]*GOWAServer{}
	p.mu.Unlock()
	for _, server := range servers {
		server.Stop()
	}
}

// Invalidate stops and forgets one proxy's gateway so a new proxy value takes
// effect on the next bot start.
func (p *GOWAPool) Invalidate(proxyID string) {
	if p == nil {
		return
	}
	proxyID = strings.TrimSpace(proxyID)
	p.mu.Lock()
	server := p.servers[proxyID]
	delete(p.servers, proxyID)
	p.mu.Unlock()
	if server != nil {
		server.Stop()
	}
}

func (p *GOWAPool) allocateLocked(proxyID string) (store.GOWAInstance, *apierr.Error) {
	instances, err := p.db.ListGOWAInstances()
	if err != nil {
		return store.GOWAInstance{}, apierr.Unexpected(err)
	}
	used := make(map[int]bool, len(instances))
	for _, instance := range instances {
		used[instance.Port] = true
	}
	base := p.settings.GOWAPort()
	if base <= 0 {
		base = 3001
	}
	for port := base; port < base+gowaPoolPortSpan; port++ {
		if used[port] || portInUse(port) {
			continue
		}
		return store.GOWAInstance{
			ProxyID: proxyID,
			Port:    port,
			DataDir: filepath.Join(p.settings.GOWADataDir, "proxies", safeGOWAOwnerDir(proxyID)),
		}, nil
	}
	return store.GOWAInstance{}, apierr.Raise("PORT_IN_USE", map[string]any{
		"reason": "Không còn cổng GOWA trống cho proxy này.",
	})
}

func safeGOWAOwnerDir(value string) string {
	cleaned := strings.Map(func(r rune) rune {
		switch {
		case r >= 'a' && r <= 'z':
			return r
		case r >= 'A' && r <= 'Z':
			return r
		case r >= '0' && r <= '9':
			return r
		case r == '-' || r == '_':
			return r
		}
		return '_'
	}, value)
	if cleaned == "" {
		cleaned = "proxy"
	}
	sum := sha256.Sum256([]byte(value))
	return cleaned + "-" + hex.EncodeToString(sum[:4])
}
