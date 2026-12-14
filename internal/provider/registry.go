package provider

import (
	"fmt"
	"slices"
	"sync"

	"github.com/manikbillawria/song-setu/internal/domain"
)

// Registry stores and resolves platform providers by their canonical Platform name.
type Registry struct {
	mu        sync.RWMutex
	providers map[domain.Platform]Provider
}

// NewRegistry creates an empty provider registry.
func NewRegistry() *Registry {
	return &Registry{
		providers: make(map[domain.Platform]Provider),
	}
}

// Register adds or replaces a provider in the registry.
func (r *Registry) Register(p Provider) error {
	if p == nil {
		return fmt.Errorf("cannot register nil provider")
	}
	info := p.Info()
	if info.Platform == "" {
		return fmt.Errorf("provider platform name cannot be empty")
	}

	r.mu.Lock()
	defer r.mu.Unlock()
	r.providers[info.Platform] = p
	return nil
}

// Get retrieves a registered provider for the given platform.
func (r *Registry) Get(platform domain.Platform) (Provider, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	p, ok := r.providers[platform]
	return p, ok
}

// List returns metadata for all registered providers sorted by platform name.
func (r *Registry) List() []Info {
	r.mu.RLock()
	defer r.mu.RUnlock()

	infos := make([]Info, 0, len(r.providers))
	for _, p := range r.providers {
		info := p.Info()
		info.Capabilities = CapabilitiesOf(p)
		infos = append(infos, info)
	}
	slices.SortFunc(infos, func(a, b Info) int {
		if a.Platform < b.Platform {
			return -1
		}
		if a.Platform > b.Platform {
			return 1
		}
		return 0
	})
	return infos
}
