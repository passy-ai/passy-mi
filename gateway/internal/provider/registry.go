package provider

import (
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"sync"

	"github.com/mnfst/llm-gateway/internal/vault"
)

// registryKey is the vault entry holding every connection's non-secret configuration.
//
// It lives in the vault rather than a settings file because the two halves have to move
// together: a connection whose configuration survived but whose credential did not is a row the
// user cannot use, and a credential whose row is gone is a secret nothing can spend.
const registryKey = "providers"

// ErrNoProvider is returned when a connection is not registered.
var ErrNoProvider = errors.New("provider: no such connection")

// Registry is the in-memory view of the vault's provider list, written through on every change.
type Registry struct {
	store vault.SecretStore
	mu    sync.RWMutex
	items map[string]Provider
}

// LoadRegistry reads the stored connections. A vault with no list yet is an empty registry, not
// an error: a first run has to start somewhere.
func LoadRegistry(store vault.SecretStore) (*Registry, error) {
	registry := &Registry{store: store, items: map[string]Provider{}}
	raw, err := store.Get(registryKey)
	if err != nil {
		if errors.Is(err, vault.ErrNotFound) {
			return registry, nil
		}
		return nil, fmt.Errorf("provider: read registry: %w", err)
	}
	var items []Provider
	if err := json.Unmarshal(raw, &items); err != nil {
		return nil, fmt.Errorf("provider: registry is not JSON: %w", err)
	}
	for _, item := range items {
		registry.items[item.ID] = item
	}
	return registry, nil
}

// Put validates and stores one connection, replacing any connection with the same id.
func (r *Registry) Put(p Provider) error {
	if err := p.Validate(); err != nil {
		return err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	previous, had := r.items[p.ID]
	r.items[p.ID] = p
	if err := r.persistLocked(); err != nil {
		if had {
			r.items[p.ID] = previous
		} else {
			delete(r.items, p.ID)
		}
		return err
	}
	return nil
}

// Delete removes a connection. Idempotent: a caller asking twice is asking for the same state.
func (r *Registry) Delete(id string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	previous, had := r.items[id]
	if !had {
		return nil
	}
	delete(r.items, id)
	if err := r.persistLocked(); err != nil {
		r.items[id] = previous
		return err
	}
	return nil
}

// Get returns one connection.
func (r *Registry) Get(id string) (Provider, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	p, ok := r.items[id]
	if !ok {
		return Provider{}, ErrNoProvider
	}
	return p, nil
}

// List returns every connection, enabled first and then by name, so the tray app's order is
// stable across restarts and does not depend on map iteration.
func (r *Registry) List() []Provider {
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make([]Provider, 0, len(r.items))
	for _, p := range r.items {
		out = append(out, p)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Disabled != out[j].Disabled {
			return !out[i].Disabled
		}
		if out[i].Name != out[j].Name {
			return out[i].Name < out[j].Name
		}
		return out[i].ID < out[j].ID
	})
	return out
}

func (r *Registry) persistLocked() error {
	items := make([]Provider, 0, len(r.items))
	for _, p := range r.items {
		items = append(items, p)
	}
	sort.Slice(items, func(i, j int) bool { return items[i].ID < items[j].ID })
	encoded, err := json.Marshal(items)
	if err != nil {
		return err
	}
	if err := r.store.Set(registryKey, encoded); err != nil {
		return fmt.Errorf("provider: write registry: %w", err)
	}
	return nil
}
