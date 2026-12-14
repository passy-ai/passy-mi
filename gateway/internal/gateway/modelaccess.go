package gateway

import (
	"net/http"
	"net/url"
	"strings"

	"github.com/mnfst/llm-gateway/internal/settings"
)

// setModelAccess is PATCH /v1/models/<id>/enable|disable and its provider-wide sibling.
//
// The panel has two switches on the Models page and both of them were writes into a
// document nothing called: the routes did not exist, every press answered 404, and the page
// looked like it had saved because the switch moved before the request was made. This is
// the write.
func (s *Server) setModelAccess(w http.ResponseWriter, rest string) {
	target := strings.TrimSuffix(strings.TrimSuffix(rest, "/"), "")
	enabled := strings.HasSuffix(target, "/enable")
	target = strings.TrimSuffix(strings.TrimSuffix(target, "/enable"), "/disable")
	if decoded, err := url.PathUnescape(target); err == nil {
		target = decoded
	}
	target = strings.TrimSpace(target)
	if target == "" {
		http.Error(w, `{"error":{"message":"which model?"}}`, http.StatusBadRequest)
		return
	}

	wide := strings.HasPrefix(target, "provider/")
	key := strings.TrimPrefix(target, "provider/")

	err := s.cfg.Store.Update(func(doc *settings.Settings) error {
		if wide {
			doc.DisabledModelProviders = toggle(doc.DisabledModelProviders, key, enabled)
			return nil
		}
		doc.DisabledModels = toggle(doc.DisabledModels, key, enabled)
		return nil
	})
	if err != nil {
		http.Error(w, `{"error":{"message":"could not save that switch"}}`, http.StatusInternalServerError)
		return
	}

	cfg := s.cfg.Store.Snapshot()
	restricted := len(cfg.DisabledModels) > 0 || len(cfg.DisabledModelProviders) > 0

	if wide {
		// What the switch affects, from the catalogue already in hand: asking every provider
		// again to count a list the panel is about to redraw would make the press wait on
		// the slowest connection.
		s.cat.mu.Lock()
		cached := s.cat.models
		s.cat.mu.Unlock()
		models := 0
		for _, entry := range cached {
			for _, ref := range entry.Provider {
				if ref.ProviderID == key {
					models++
					break
				}
			}
		}
		writeJSON(w, map[string]any{"data": map[string]any{
			"provider":   key,
			"enabled":    enabled,
			"models":     models,
			"restricted": restricted,
		}})
		return
	}

	writeJSON(w, map[string]any{"data": map[string]any{
		"model":      key,
		"enabled":    enabled,
		"restricted": restricted,
	}})
}

// toggle adds or removes one entry from a switch list, leaving the rest in order.
func toggle(list []string, value string, enabled bool) []string {
	out := make([]string, 0, len(list)+1)
	for _, item := range list {
		if item != value {
			out = append(out, item)
		}
	}
	if !enabled {
		out = append(out, value)
	}
	return out
}
