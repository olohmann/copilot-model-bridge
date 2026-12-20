package copilot

import (
	"context"
	"net/url"
	"sync"
	"time"
)

// healthTimeout bounds a single health refresh.
const healthTimeout = 15 * time.Second

// Quota is one Copilot quota bucket (e.g. "premium_interactions", "chat").
type Quota struct {
	Entitlement         int64      `json:"entitlement"`
	Used                int64      `json:"used"`
	RemainingPercentage float64    `json:"remaining_percentage"`
	Unlimited           bool       `json:"unlimited"`
	Overage             float64    `json:"overage,omitempty"`
	ResetDate           *time.Time `json:"reset_date,omitempty"`
}

// Health is a snapshot of the Copilot account as seen by this server. Every
// field is best-effort: failures are reported in the error fields rather
// than failing the snapshot.
type Health struct {
	CheckedAt     time.Time `json:"checked_at"`
	Authenticated bool      `json:"authenticated"`
	Login         string    `json:"login,omitempty"`
	AuthType      string    `json:"auth_type,omitempty"`
	Host          string    `json:"host,omitempty"`
	// AuthMessage explains a missing sign-in; AuthError reports failures.
	AuthMessage string           `json:"auth_message,omitempty"`
	Quota       map[string]Quota `json:"quota,omitempty"`
	ModelCount  int              `json:"model_count"`
	AuthError   string           `json:"auth_error,omitempty"`
}

type healthCache struct {
	mu         sync.Mutex
	snapshot   *Health
	modelCount int
}

// copilotUser is the subset of GET /copilot_internal/user this server uses.
type copilotUser struct {
	Login     string `json:"login"`
	Endpoints struct {
		API string `json:"api"`
	} `json:"endpoints"`
	QuotaResetDateUTC *time.Time `json:"quota_reset_date_utc"`
	QuotaSnapshots    map[string]struct {
		Entitlement      float64 `json:"entitlement"`
		Remaining        float64 `json:"remaining"`
		PercentRemaining float64 `json:"percent_remaining"`
		Unlimited        bool    `json:"unlimited"`
		OverageCount     float64 `json:"overage_count"`
	} `json:"quota_snapshots"`
}

// Health returns the cached health snapshot, refreshing it first when refresh
// is true or no snapshot exists yet.
func (c *Client) Health(ctx context.Context, refresh bool) Health {
	c.health.mu.Lock()
	if c.health.snapshot != nil && !refresh {
		h := *c.health.snapshot
		c.health.mu.Unlock()
		return h
	}
	c.health.mu.Unlock()
	h, _ := c.refreshHealth(ctx)
	return h
}

// StartHealthMonitor refreshes the health snapshot every interval until ctx
// is done.
func (c *Client) StartHealthMonitor(ctx context.Context, interval time.Duration) {
	go func() {
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				_, _ = c.refreshHealth(ctx)
			}
		}
	}()
}

// refreshHealth looks up the Copilot account, which also yields the
// account's API endpoint and quota.
func (c *Client) refreshHealth(ctx context.Context) (Health, error) {
	// The result is cached, so a caller's cancellation must not poison it.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), healthTimeout)
	defer cancel()
	// A health refresh, e.g. after signing in, retries the token lookup now.
	c.tokens.retry()
	h := Health{CheckedAt: time.Now(), AuthType: c.tokens.source()}

	var user copilotUser
	err := c.getGitHub(ctx, "/copilot_internal/user", &user)
	if e, ok := AsError(err); ok && e.Code == "not_signed_in" {
		h.AuthMessage = "Not signed in to GitHub. Sign in with `gh auth login` or set GITHUB_TOKEN."
	} else if err != nil {
		h.AuthError = err.Error()
	} else {
		h.Authenticated = true
		h.Login = user.Login
		c.setAPIBase(user.Endpoints.API)
		// After signing in, load a missing catalog without waiting out the
		// retry backoff of the failed attempts.
		c.catalogMu.Lock()
		if c.catalog == nil {
			c.catalogTried = time.Time{}
		}
		c.catalogMu.Unlock()
		h.Quota = map[string]Quota{}
		for name, s := range user.QuotaSnapshots {
			used := s.Entitlement - s.Remaining
			if used < 0 || s.Unlimited {
				used = 0
			}
			h.Quota[name] = Quota{
				Entitlement:         int64(s.Entitlement),
				Used:                int64(used),
				RemainingPercentage: s.PercentRemaining,
				Unlimited:           s.Unlimited,
				Overage:             s.OverageCount,
				ResetDate:           user.QuotaResetDateUTC,
			}
		}
	}
	if u, perr := url.Parse(c.apiBase()); perr == nil {
		h.Host = u.Host
	}

	c.health.mu.Lock()
	h.ModelCount = c.health.modelCount
	stored := h
	c.health.snapshot = &stored
	c.health.mu.Unlock()
	return h, err
}

func (c *Client) setModelCount(n int) {
	c.health.mu.Lock()
	c.health.modelCount = n
	if c.health.snapshot != nil {
		c.health.snapshot.ModelCount = n
	}
	c.health.mu.Unlock()
}
