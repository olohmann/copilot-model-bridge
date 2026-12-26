// Package observe keeps an in-memory, privacy-preserving activity log of chat
// requests for local visibility: a bounded history, per-model aggregates and a
// live event stream. Records hold metadata only — never prompts, responses,
// tool arguments or tool results.
//
// The package is API-agnostic: both the OpenAI and Ollama surfaces use it via
// [Middleware] and the request-scoped [Tracker] stored in the request context.
package observe

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"sort"
	"strings"
	"sync"
	"time"
)

// Outcome values.
const (
	OutcomeInFlight  = "in_flight"
	OutcomeSuccess   = "success"
	OutcomeToolCalls = "tool_calls"
	OutcomeError     = "error"
	OutcomeTimeout   = "timeout"
	OutcomeCancelled = "cancelled"
)

// Event types published on the event bus.
const (
	EventStarted  = "started"
	EventUpdated  = "updated"
	EventFinished = "finished"
)

const (
	defaultHistory   = 500
	latencyWindow    = 200
	subscriberBuffer = 256
	maxErrorMessage  = 500
	maxToolNames     = 32
	maxLabel         = 128 // bytes of a model, effort or tool name
	maxClients       = 100
	maxModels        = 200
	otherLabel       = "other" // groups clients and models beyond the limits
)

// Usage holds model token usage and cost reported by Copilot. InputTokens is
// the whole prompt, including cache reads and writes; Cost is in AI units.
type Usage struct {
	InputTokens      int64   `json:"input_tokens"`
	OutputTokens     int64   `json:"output_tokens"`
	CacheReadTokens  int64   `json:"cache_read_tokens"`
	CacheWriteTokens int64   `json:"cache_write_tokens"`
	ReasoningTokens  int64   `json:"reasoning_tokens"`
	Cost             float64 `json:"cost"`
}

func (u *Usage) add(o Usage) {
	u.InputTokens += o.InputTokens
	u.OutputTokens += o.OutputTokens
	u.CacheReadTokens += o.CacheReadTokens
	u.CacheWriteTokens += o.CacheWriteTokens
	u.ReasoningTokens += o.ReasoningTokens
	u.Cost += o.Cost
}

// Record describes one chat request. It intentionally holds no payloads.
type Record struct {
	ID              string    `json:"id"`
	API             string    `json:"api"`
	Endpoint        string    `json:"endpoint"`
	Client          string    `json:"client"`
	Model           string    `json:"model,omitempty"`
	Stream          bool      `json:"stream"`
	ReasoningEffort string    `json:"reasoning_effort,omitempty"`
	Attachments     int       `json:"attachments,omitempty"`
	ToolResume      bool      `json:"tool_resume,omitempty"`
	ToolCalls       []string  `json:"tool_calls,omitempty"`
	Start           time.Time `json:"start"`
	FirstTokenMs    *int64    `json:"first_token_ms,omitempty"`
	DurationMs      int64     `json:"duration_ms"`
	Status          int       `json:"status,omitempty"`
	Outcome         string    `json:"outcome"`
	ErrorType       string    `json:"error_type,omitempty"`
	ErrorMessage    string    `json:"error_message,omitempty"`
	Usage           *Usage    `json:"usage,omitempty"`
}

// Event is published for every record lifecycle change.
type Event struct {
	Type   string `json:"type"`
	Record Record `json:"record"`
}

// ModelStats aggregates finished requests per model.
type ModelStats struct {
	Model     string    `json:"model"`
	Requests  int64     `json:"requests"`
	Errors    int64     `json:"errors"`
	ToolCalls int64     `json:"tool_calls"`
	P50Ms     int64     `json:"p50_ms"`
	P95Ms     int64     `json:"p95_ms"`
	Usage     Usage     `json:"usage"`
	LastUsed  time.Time `json:"last_used"`
}

// Stats is a point-in-time summary of all recorded activity.
type Stats struct {
	Since    time.Time        `json:"since"`
	Requests int64            `json:"requests"`
	Errors   int64            `json:"errors"`
	InFlight int              `json:"in_flight"`
	Dropped  int64            `json:"dropped_events"`
	Usage    Usage            `json:"usage"`
	Models   []ModelStats     `json:"models"`
	Clients  map[string]int64 `json:"clients"`
}

type modelAgg struct {
	stats     ModelStats
	latencies []int64 // ring of recent durations
	next      int
}

// Recorder stores request records and fans out events. Create one with
// [NewRecorder]. A nil *Recorder is a valid no-op.
type Recorder struct {
	mu       sync.Mutex
	since    time.Time
	history  []Record // ring buffer of finished records
	next     int
	full     bool
	inFlight map[string]*Tracker
	models   map[string]*modelAgg
	clients  map[string]int64
	total    Usage
	requests int64
	errors   int64

	subMu   sync.Mutex
	subs    map[chan Event]struct{}
	dropped int64
}

// NewRecorder returns a recorder that keeps the last size finished records
// (500 when size <= 0).
func NewRecorder(size int) *Recorder {
	if size <= 0 {
		size = defaultHistory
	}
	return &Recorder{
		since:    time.Now(),
		history:  make([]Record, size),
		inFlight: map[string]*Tracker{},
		models:   map[string]*modelAgg{},
		clients:  map[string]int64{},
		subs:     map[chan Event]struct{}{},
	}
}

// Start begins tracking a request.
func (r *Recorder) Start(api, endpoint, client string) *Tracker {
	if r == nil {
		return nil
	}
	t := &Tracker{rec: r, r: Record{
		ID: newID(), API: api, Endpoint: endpoint, Client: client,
		Start: time.Now(), Outcome: OutcomeInFlight,
	}}
	r.mu.Lock()
	r.inFlight[t.r.ID] = t
	r.mu.Unlock()
	r.publish(EventStarted, t.snapshot())
	return t
}

// Recent returns up to limit records, newest first: in-flight requests, then
// finished ones. limit <= 0 returns all retained records.
func (r *Recorder) Recent(limit int) []Record {
	if r == nil {
		return nil
	}
	r.mu.Lock()
	inflight := make([]*Tracker, 0, len(r.inFlight))
	for _, t := range r.inFlight {
		inflight = append(inflight, t)
	}
	finished := r.finishedLocked()
	r.mu.Unlock()
	if limit <= 0 {
		limit = len(inflight) + len(finished)
	}

	out := make([]Record, 0, len(inflight)+len(finished))
	for _, t := range inflight {
		out = append(out, t.snapshot())
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Start.After(out[j].Start) })
	for i := len(finished) - 1; i >= 0; i-- {
		out = append(out, finished[i])
	}
	if len(out) > limit {
		out = out[:limit]
	}
	return out
}

func (r *Recorder) finishedLocked() []Record {
	if !r.full {
		return append([]Record(nil), r.history[:r.next]...)
	}
	return append(append([]Record(nil), r.history[r.next:]...), r.history[:r.next]...)
}

// Stats returns aggregate statistics.
func (r *Recorder) Stats() Stats {
	if r == nil {
		return Stats{Clients: map[string]int64{}}
	}
	r.mu.Lock()
	s := Stats{
		Since: r.since, Requests: r.requests, Errors: r.errors,
		InFlight: len(r.inFlight), Usage: r.total, Clients: map[string]int64{},
		Models: []ModelStats{},
	}
	for k, v := range r.clients {
		s.Clients[k] = v
	}
	for _, agg := range r.models {
		ms := agg.stats
		ms.P50Ms, ms.P95Ms = percentiles(agg.latencies)
		s.Models = append(s.Models, ms)
	}
	r.mu.Unlock()
	sort.Slice(s.Models, func(i, j int) bool {
		if s.Models[i].Requests != s.Models[j].Requests {
			return s.Models[i].Requests > s.Models[j].Requests
		}
		return s.Models[i].Model < s.Models[j].Model
	})
	r.subMu.Lock()
	s.Dropped = r.dropped
	r.subMu.Unlock()
	return s
}

func percentiles(values []int64) (p50, p95 int64) {
	if len(values) == 0 {
		return 0, 0
	}
	sorted := append([]int64(nil), values...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i] < sorted[j] })
	at := func(p float64) int64 { return sorted[int(p*float64(len(sorted)-1)+0.5)] }
	return at(0.50), at(0.95)
}

// Subscribe returns a channel of events and a cancel function. Slow
// subscribers lose events (counted in Stats.Dropped) rather than blocking
// request handling.
func (r *Recorder) Subscribe() (<-chan Event, func()) {
	ch := make(chan Event, subscriberBuffer)
	if r == nil {
		close(ch)
		return ch, func() {}
	}
	r.subMu.Lock()
	r.subs[ch] = struct{}{}
	r.subMu.Unlock()
	var once sync.Once
	return ch, func() {
		once.Do(func() {
			r.subMu.Lock()
			delete(r.subs, ch)
			r.subMu.Unlock()
			close(ch)
		})
	}
}

func (r *Recorder) publish(typ string, rec Record) {
	r.subMu.Lock()
	defer r.subMu.Unlock()
	for ch := range r.subs {
		select {
		case ch <- Event{Type: typ, Record: rec}:
		default:
			r.dropped++
		}
	}
}

func (r *Recorder) finish(rec Record) {
	r.mu.Lock()
	delete(r.inFlight, rec.ID)
	r.history[r.next] = rec
	r.next++
	if r.next == len(r.history) {
		r.next, r.full = 0, true
	}
	r.requests++
	failed := rec.Outcome == OutcomeError || rec.Outcome == OutcomeTimeout
	if failed {
		r.errors++
	}
	client := rec.Client
	if _, ok := r.clients[client]; !ok && len(r.clients) >= maxClients {
		client = otherLabel
	}
	r.clients[client]++
	model := rec.Model
	if model == "" {
		model = "unknown"
	}
	agg := r.models[model]
	if agg == nil && len(r.models) >= maxModels {
		model = otherLabel
		agg = r.models[model]
	}
	if agg == nil {
		agg = &modelAgg{stats: ModelStats{Model: model}}
		r.models[model] = agg
	}
	agg.stats.Requests++
	if failed {
		agg.stats.Errors++
	}
	if rec.Outcome == OutcomeToolCalls {
		agg.stats.ToolCalls++
	}
	if rec.Usage != nil {
		agg.stats.Usage.add(*rec.Usage)
		r.total.add(*rec.Usage)
	}
	if len(agg.latencies) < latencyWindow {
		agg.latencies = append(agg.latencies, rec.DurationMs)
	} else {
		agg.latencies[agg.next] = rec.DurationMs
		agg.next = (agg.next + 1) % latencyWindow
	}
	agg.stats.LastUsed = rec.Start
	r.mu.Unlock()
	r.publish(EventFinished, rec)
}

// Tracker records one request. All methods are safe for concurrent use, are
// no-ops on a nil receiver and are ignored once the request has finished (SDK
// callbacks may still fire after a handler returns).
type Tracker struct {
	rec      *Recorder
	mu       sync.Mutex
	r        Record
	finished bool
}

func (t *Tracker) snapshot() Record {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.copyLocked()
}

func (t *Tracker) copyLocked() Record {
	c := t.r
	c.ToolCalls = append([]string(nil), t.r.ToolCalls...)
	if t.r.Usage != nil {
		u := *t.r.Usage
		c.Usage = &u
	}
	if t.r.FirstTokenMs != nil {
		v := *t.r.FirstTokenMs
		c.FirstTokenMs = &v
	}
	if !t.finished {
		c.DurationMs = time.Since(t.r.Start).Milliseconds()
	}
	return c
}

// update applies fn and, when fn reports a change worth announcing, publishes
// an update event.
func (t *Tracker) update(fn func(r *Record) bool) {
	if t == nil {
		return
	}
	t.mu.Lock()
	if t.finished {
		t.mu.Unlock()
		return
	}
	// Publish while holding t.mu so a tracker's events can never be
	// reordered relative to Finish.
	defer t.mu.Unlock()
	if fn(&t.r) {
		t.rec.publish(EventUpdated, t.copyLocked())
	}
}

// clip shortens s to n bytes. The result never shares a longer s's memory.
func clip(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return strings.ToValidUTF8(s[:n], "") + "…"
}

// SetRequest records the decoded request parameters.
func (t *Tracker) SetRequest(model string, stream bool, reasoningEffort string) {
	t.update(func(r *Record) bool {
		r.Model, r.Stream, r.ReasoningEffort = clip(model, maxLabel), stream, clip(reasoningEffort, maxLabel)
		return true
	})
}

// SetAttachments records the number of attachments.
func (t *Tracker) SetAttachments(n int) {
	t.update(func(r *Record) bool { r.Attachments = n; return false })
}

// MarkToolResume marks the request as delivering tool results to the model.
func (t *Tracker) MarkToolResume() {
	t.update(func(r *Record) bool { r.ToolResume = true; return true })
}

// FirstToken records the time to the first streamed output (first call only).
func (t *Tracker) FirstToken() {
	t.update(func(r *Record) bool {
		if r.FirstTokenMs != nil {
			return false
		}
		ms := time.Since(r.Start).Milliseconds()
		r.FirstTokenMs = &ms
		return true
	})
}

// ToolCall records a tool requested by the model (name only).
func (t *Tracker) ToolCall(name string) {
	t.update(func(r *Record) bool {
		if len(r.ToolCalls) >= maxToolNames {
			return false
		}
		r.ToolCalls = append(r.ToolCalls, clip(name, maxLabel))
		return true
	})
}

// AddUsage accumulates model usage.
func (t *Tracker) AddUsage(u Usage) {
	t.update(func(r *Record) bool {
		if r.Usage == nil {
			r.Usage = &Usage{}
		}
		r.Usage.add(u)
		return false
	})
}

// Error records the first error reported for the request.
func (t *Tracker) Error(errType, message string) {
	t.update(func(r *Record) bool {
		if r.ErrorType != "" {
			return false
		}
		if errType == "" {
			errType = "error"
		}
		r.ErrorType = errType
		r.ErrorMessage = clip(message, maxErrorMessage)
		return true
	})
}

// Finish completes the record with the response status. cancelled reports
// whether the client went away before the response finished.
func (t *Tracker) Finish(status int, cancelled bool) {
	if t == nil {
		return
	}
	t.mu.Lock()
	if t.finished {
		t.mu.Unlock()
		return
	}
	t.finished = true
	r := &t.r
	r.Status = status
	r.DurationMs = time.Since(r.Start).Milliseconds()
	switch {
	case status == 504 || r.ErrorType == "completion_timeout":
		r.Outcome = OutcomeTimeout
	case r.ErrorType != "" || status >= 400:
		r.Outcome = OutcomeError
	case cancelled:
		r.Outcome = OutcomeCancelled
	case len(r.ToolCalls) > 0:
		r.Outcome = OutcomeToolCalls
	default:
		r.Outcome = OutcomeSuccess
	}
	defer t.mu.Unlock()
	t.rec.finish(t.copyLocked())
}

type trackerKey struct{}

// WithTracker returns ctx carrying t.
func WithTracker(ctx context.Context, t *Tracker) context.Context {
	return context.WithValue(ctx, trackerKey{}, t)
}

// From returns the tracker in ctx, or nil (a valid no-op tracker).
func From(ctx context.Context) *Tracker {
	t, _ := ctx.Value(trackerKey{}).(*Tracker)
	return t
}

func newID() string {
	var b [8]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

// ClientFromUserAgent maps a User-Agent to a short client label. Only the
// label is retained, never the raw header.
func ClientFromUserAgent(ua string) string {
	l := strings.ToLower(ua)
	switch {
	case strings.TrimSpace(ua) == "":
		return "unknown"
	case strings.Contains(l, "raycast"):
		return "Raycast"
	case strings.HasPrefix(l, "claude-cli/"), strings.HasPrefix(l, "claude-code"):
		return "Claude Code"
	case strings.HasPrefix(l, "codex"):
		return "Codex"
	case strings.Contains(l, "openai/python"), strings.Contains(l, "openai-python"):
		return "OpenAI Python"
	case strings.Contains(l, "openai/js"), strings.Contains(l, "openai-node"):
		return "OpenAI JS"
	case strings.Contains(l, "openai"):
		return "OpenAI SDK"
	case strings.HasPrefix(l, "curl/"):
		return "curl"
	case strings.Contains(l, "ollama"):
		return "Ollama client"
	case strings.HasPrefix(l, "python-requests"), strings.HasPrefix(l, "python-httpx"), strings.HasPrefix(l, "aiohttp"):
		return "Python"
	case strings.HasPrefix(l, "go-http-client"):
		return "Go"
	case strings.HasPrefix(l, "node"), strings.HasPrefix(l, "undici"), strings.Contains(l, "axios"):
		return "Node.js"
	}
	name := ua
	if i := strings.IndexAny(name, "/ ("); i > 0 {
		name = name[:i]
	}
	var b strings.Builder
	for _, c := range name {
		if b.Len() >= 32 {
			break
		}
		if c == '-' || c == '_' || c == '.' || (c >= '0' && c <= '9') || (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') {
			b.WriteRune(c)
		}
	}
	if b.Len() == 0 {
		return "other"
	}
	return b.String()
}
