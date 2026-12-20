// Package admin serves the local, token-protected admin and observability API
// used by the macOS menu bar app. It is mounted on a separate loopback-only
// listener and never on the public API port.
package admin

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/olohmann/copilot-model-bridge/internal/copilot"
	"github.com/olohmann/copilot-model-bridge/internal/observe"
)

const (
	defaultRequestLimit = 100
	maxRequestLimit     = 500
	heartbeatInterval   = 15 * time.Second
)

// Deps are the server facts and sources the admin API reports.
type Deps struct {
	Version    string
	ListenAddr string
	StartedAt  time.Time
	Recorder   *observe.Recorder
	// Health returns the Copilot health snapshot, refreshing it when refresh
	// is true.
	Health func(ctx context.Context, refresh bool) copilot.Health
	// ParkedSessions returns the number of live parked tool sessions.
	ParkedSessions func() int
	// Catalog is the Copilot model catalog; nil disables the models
	// endpoints.
	Catalog Catalog
	Logger  *slog.Logger
}

// Catalog is the Copilot model catalog.
type Catalog interface {
	ListAllModels(ctx context.Context) ([]copilot.Model, error)
	ModelChanges() []copilot.ModelChange
	RefreshModels(ctx context.Context) error
}

// Models is the GET /admin/v1/models response.
type Models struct {
	Models  []ModelInfo           `json:"models"`
	Changes []copilot.ModelChange `json:"changes"`
	// Error is set when the catalog could not be loaded.
	Error string `json:"error,omitempty"`
}

// ModelInfo is a catalog model.
type ModelInfo struct {
	ID                string              `json:"id"`
	Name              string              `json:"name"`
	Vendor            string              `json:"vendor"`
	Version           string              `json:"version,omitempty"`
	Preview           bool                `json:"preview"`
	Status            copilot.ModelStatus `json:"status"`
	API               string              `json:"api,omitempty"`
	Endpoints         []string            `json:"endpoints"`
	ContextWindow     *int                `json:"context_window,omitempty"`
	MaxPromptTokens   *int                `json:"max_prompt_tokens,omitempty"`
	MaxOutputTokens   *int                `json:"max_output_tokens,omitempty"`
	Vision            bool                `json:"vision"`
	Tools             bool                `json:"tools"`
	ParallelToolCalls bool                `json:"parallel_tool_calls"`
	StructuredOutputs bool                `json:"structured_outputs"`
	Files             bool                `json:"files"`
	ReasoningEfforts  []string            `json:"reasoning_efforts"`
	FirstSeen         time.Time           `json:"first_seen"`
}

// Status is the GET /admin/v1/status response.
type Status struct {
	Version        string         `json:"version"`
	ListenAddr     string         `json:"listen_addr"`
	PID            int            `json:"pid"`
	StartedAt      time.Time      `json:"started_at"`
	UptimeSeconds  int64          `json:"uptime_seconds"`
	ParkedSessions int            `json:"parked_sessions"`
	InFlight       int            `json:"in_flight"`
	Health         copilot.Health `json:"health"`
}

// ValidateAddr requires a host:port whose host is a loopback IP or
// "localhost". The admin API must never be reachable from the network.
func ValidateAddr(addr string) error {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return fmt.Errorf("admin address %q: %w", addr, err)
	}
	if _, err := strconv.ParseUint(port, 10, 16); err != nil {
		return fmt.Errorf("admin address %q: invalid port", addr)
	}
	if host == "localhost" {
		return nil
	}
	if ip := net.ParseIP(host); ip != nil && ip.IsLoopback() {
		return nil
	}
	return fmt.Errorf("admin address %q must be a loopback address", addr)
}

// Handler returns the admin API. Every request must carry
// "Authorization: Bearer <token>" and a loopback Host header (the latter
// defeats DNS-rebinding attempts from browsers).
func Handler(token string, d Deps) http.Handler {
	if d.Logger == nil {
		d.Logger = slog.Default()
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /admin/v1/status", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, d.status(r.Context(), false))
	})
	mux.HandleFunc("POST /admin/v1/health/refresh", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, d.status(r.Context(), true))
	})
	mux.HandleFunc("GET /admin/v1/requests", func(w http.ResponseWriter, r *http.Request) {
		limit := defaultRequestLimit
		if v := r.URL.Query().Get("limit"); v != "" {
			n, err := strconv.Atoi(v)
			if err != nil || n <= 0 {
				writeError(w, http.StatusBadRequest, "limit must be a positive integer")
				return
			}
			limit = min(n, maxRequestLimit)
		}
		records := d.Recorder.Recent(limit)
		if records == nil {
			records = []observe.Record{}
		}
		writeJSON(w, map[string]any{"requests": records})
	})
	mux.HandleFunc("GET /admin/v1/stats", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, d.Recorder.Stats())
	})
	mux.HandleFunc("GET /admin/v1/events", d.events)
	if d.Catalog != nil {
		mux.HandleFunc("GET /admin/v1/models", func(w http.ResponseWriter, r *http.Request) {
			writeJSON(w, d.models(r.Context(), nil))
		})
		mux.HandleFunc("POST /admin/v1/models/refresh", func(w http.ResponseWriter, r *http.Request) {
			writeJSON(w, d.models(r.Context(), d.Catalog.RefreshModels(r.Context())))
		})
	}

	want := []byte("Bearer " + token)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !loopbackHost(r.Host) {
			writeError(w, http.StatusForbidden, "admin API accepts loopback hosts only")
			return
		}
		if subtle.ConstantTimeCompare([]byte(r.Header.Get("Authorization")), want) != 1 {
			w.Header().Set("WWW-Authenticate", `Bearer realm="ghcp-admin"`)
			writeError(w, http.StatusUnauthorized, "invalid or missing admin token")
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		mux.ServeHTTP(w, r)
	})
}

func (d Deps) status(ctx context.Context, refresh bool) Status {
	s := Status{
		Version: d.Version, ListenAddr: d.ListenAddr, PID: os.Getpid(),
		StartedAt: d.StartedAt, UptimeSeconds: int64(time.Since(d.StartedAt).Seconds()),
		InFlight: d.Recorder.Stats().InFlight,
	}
	if d.ParkedSessions != nil {
		s.ParkedSessions = d.ParkedSessions()
	}
	if d.Health != nil {
		s.Health = d.Health(ctx, refresh)
	}
	return s
}

// models reports the catalog; refreshErr is the error of a refresh just
// attempted, which takes precedence over the cached catalog.
func (d Deps) models(ctx context.Context, refreshErr error) Models {
	out := Models{Models: []ModelInfo{}, Changes: d.Catalog.ModelChanges()}
	if out.Changes == nil {
		out.Changes = []copilot.ModelChange{}
	}
	models, err := d.Catalog.ListAllModels(ctx)
	if refreshErr != nil {
		err = refreshErr
	}
	if err != nil {
		out.Error = err.Error()
		if e, ok := copilot.AsError(err); ok {
			out.Error = e.Message
		}
	}
	for _, m := range models {
		efforts := m.ReasoningEfforts
		if efforts == nil {
			efforts = []string{}
		}
		out.Models = append(out.Models, ModelInfo{
			ID: m.ID, Name: m.Name, Vendor: m.Vendor, Version: m.Version, Preview: m.Preview,
			Status: m.Status, API: m.API(), Endpoints: m.Endpoints,
			ContextWindow: m.ContextWindow, MaxPromptTokens: m.MaxPromptTokens, MaxOutputTokens: m.MaxOutputTokens,
			Vision: m.Vision, Tools: m.ToolCalls, ParallelToolCalls: m.ParallelToolCalls,
			StructuredOutputs: m.StructuredOutputs, Files: m.SupportsFiles(),
			ReasoningEfforts: efforts, FirstSeen: m.FirstSeen,
		})
	}
	return out
}

// events streams record lifecycle events as SSE ("data: <event json>") with
// periodic comment heartbeats so clients can detect stalled connections.
func (d Deps) events(w http.ResponseWriter, r *http.Request) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		writeError(w, http.StatusInternalServerError, "streaming not supported")
		return
	}
	events, cancel := d.Recorder.Subscribe()
	defer cancel()
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	fmt.Fprint(w, ": connected\n\n")
	flusher.Flush()

	heartbeat := time.NewTicker(heartbeatInterval)
	defer heartbeat.Stop()
	for {
		select {
		case <-r.Context().Done():
			return
		case <-heartbeat.C:
			if _, err := fmt.Fprint(w, ": ping\n\n"); err != nil {
				return
			}
			flusher.Flush()
		case e, ok := <-events:
			if !ok {
				return
			}
			data, err := json.Marshal(e)
			if err != nil {
				d.Logger.Warn("admin event encode failed", "error", err)
				continue
			}
			if _, err := fmt.Fprintf(w, "data: %s\n\n", data); err != nil {
				return
			}
			flusher.Flush()
		}
	}
}

func loopbackHost(hostport string) bool {
	host := hostport
	if h, _, err := net.SplitHostPort(hostport); err == nil {
		host = h
	}
	host = strings.Trim(host, "[]")
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, status int, message string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]string{"error": message})
}
