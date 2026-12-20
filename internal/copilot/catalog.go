package copilot

import (
	"context"
	"log/slog"
	"slices"
	"time"

	"github.com/olohmann/copilot-model-bridge/internal/metrics"
)

// maxCatalogChanges bounds the remembered catalog changes.
const maxCatalogChanges = 100

// ModelChange is a model added to or removed from the catalog, or a change of
// its status, as seen by this server since it started.
type ModelChange struct {
	Time   time.Time   `json:"time"`
	Model  string      `json:"model"`
	Name   string      `json:"name,omitempty"`
	Change string      `json:"change"` // "added", "removed" or "status"
	Status ModelStatus `json:"status,omitempty"`
}

// catalogHistory tracks when models first appeared and what changed between
// catalog refreshes. The first catalog is the baseline: nothing is "added".
type catalogHistory struct {
	firstSeen map[string]time.Time
	status    map[string]ModelStatus
	names     map[string]string
	changes   []ModelChange
	baseline  bool
}

// update records the differences to the previous catalog and fills
// FirstSeen in models.
func (h *catalogHistory) update(models []Model, now time.Time, logger *slog.Logger) {
	if h.firstSeen == nil {
		h.firstSeen, h.status, h.names = map[string]time.Time{}, map[string]ModelStatus{}, map[string]string{}
	}
	seen := make(map[string]bool, len(models))
	var added, removed, changed []string
	for i := range models {
		m := &models[i]
		seen[m.ID] = true
		if _, ok := h.firstSeen[m.ID]; !ok {
			h.firstSeen[m.ID] = now
		}
		m.FirstSeen = h.firstSeen[m.ID]
		prev, known := h.status[m.ID]
		switch {
		case !h.baseline:
		case !known:
			added = append(added, m.ID)
			h.record(ModelChange{Time: now, Model: m.ID, Name: m.Name, Change: "added", Status: m.Status})
		case prev != m.Status:
			changed = append(changed, m.ID)
			h.record(ModelChange{Time: now, Model: m.ID, Name: m.Name, Change: "status", Status: m.Status})
		}
		h.status[m.ID], h.names[m.ID] = m.Status, m.Name
	}
	for id := range h.status {
		if !seen[id] {
			removed = append(removed, id)
			h.record(ModelChange{Time: now, Model: id, Name: h.names[id], Change: "removed"})
			delete(h.status, id)
		}
	}
	h.baseline = true

	counts := map[ModelStatus]int{}
	for _, m := range models {
		counts[m.Status]++
	}
	metrics.SetModelsAvailable(string(StatusAvailable), counts[StatusAvailable])
	metrics.SetModelsAvailable(string(StatusHidden), counts[StatusHidden])
	metrics.SetModelsAvailable(string(StatusDisabled), counts[StatusDisabled])
	if len(added)+len(removed)+len(changed) > 0 {
		slices.Sort(removed)
		logger.Info("model catalog changed", "added", added, "removed", removed, "status_changed", changed)
		metrics.RecordModelChanges(len(added), len(removed), len(changed))
	}
}

func (h *catalogHistory) record(c ModelChange) {
	h.changes = append(h.changes, c)
	if len(h.changes) > maxCatalogChanges {
		h.changes = h.changes[len(h.changes)-maxCatalogChanges:]
	}
}

// ModelChanges returns the catalog changes seen since the server started,
// newest first.
func (c *Client) ModelChanges() []ModelChange {
	c.catalogMu.Lock()
	defer c.catalogMu.Unlock()
	out := slices.Clone(c.history.changes)
	slices.Reverse(out)
	return out
}

// LookupModel finds a model in the full catalog. listed is false when the
// account's catalog does not contain it.
func (c *Client) LookupModel(ctx context.Context, id string) (m Model, listed bool, err error) {
	return c.lookupModel(ctx, id)
}

// RefreshModels fetches the catalog now, waiting for the result.
func (c *Client) RefreshModels(ctx context.Context) error {
	c.catalogMu.Lock()
	c.catalogTried = time.Time{}
	c.catalogAt = time.Time{}
	c.catalogMu.Unlock()
	_, err := c.models(ctx, true)
	return err
}
