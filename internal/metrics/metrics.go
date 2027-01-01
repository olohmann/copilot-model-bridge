package metrics

import (
	"net/http"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
)

// HTTP metrics
var (
	HTTPRequestsTotal = promauto.NewCounterVec(prometheus.CounterOpts{
		Name: "http_requests_total",
		Help: "Total number of HTTP requests.",
	}, []string{"method", "path", "status"})

	HTTPRequestDuration = promauto.NewHistogramVec(prometheus.HistogramOpts{
		Name:    "http_request_duration_seconds",
		Help:    "HTTP request duration in seconds.",
		Buckets: []float64{0.1, 0.5, 1, 2.5, 5, 10, 30, 60, 120, 300},
	}, []string{"method", "path"})

	HTTPRequestsInFlight = promauto.NewGauge(prometheus.GaugeOpts{
		Name: "http_requests_in_flight",
		Help: "Number of HTTP requests currently being processed.",
	})
)

// Copilot-specific metrics
var (
	ChatCompletionsTotal = promauto.NewCounterVec(prometheus.CounterOpts{
		Name: "copilot_chat_completions_total",
		Help: "Total number of chat completion requests.",
	}, []string{"model", "stream", "status"})

	ChatCompletionDuration = promauto.NewHistogramVec(prometheus.HistogramOpts{
		Name:    "copilot_chat_completion_duration_seconds",
		Help:    "Chat completion request duration in seconds.",
		Buckets: []float64{0.5, 1, 2.5, 5, 10, 30, 60, 120, 300},
	}, []string{"model", "stream"})

	TokensTotal = promauto.NewCounterVec(prometheus.CounterOpts{
		Name: "copilot_tokens_total",
		Help: "Tokens reported by Copilot. Types input, cache_read, cache_write and output are disjoint; reasoning is part of output.",
	}, []string{"model", "type"})

	AIUnitsTotal = promauto.NewCounterVec(prometheus.CounterOpts{
		Name: "copilot_ai_units_total",
		Help: "Billed Copilot cost in AI units, as reported per request.",
	}, []string{"model"})

	ModelsAvailable = promauto.NewGaugeVec(prometheus.GaugeOpts{
		Name: "copilot_models",
		Help: "Chat models in the Copilot catalog, by status (available, hidden, disabled).",
	}, []string{"status"})

	ModelCatalogChangesTotal = promauto.NewCounterVec(prometheus.CounterOpts{
		Name: "copilot_model_catalog_changes_total",
		Help: "Models added to or removed from the Copilot catalog, or whose status changed, since start.",
	}, []string{"change"})

	ImageAttachmentsTotal = promauto.NewCounter(prometheus.CounterOpts{
		Name: "copilot_image_attachments_total",
		Help: "Total number of image attachments processed.",
	})
)

// SetModelsAvailable sets the number of catalog models with a status.
func SetModelsAvailable(status string, n int) {
	ModelsAvailable.WithLabelValues(status).Set(float64(n))
}

// RecordModelChanges counts catalog changes.
func RecordModelChanges(added, removed, statusChanged int) {
	ModelCatalogChangesTotal.WithLabelValues("added").Add(float64(added))
	ModelCatalogChangesTotal.WithLabelValues("removed").Add(float64(removed))
	ModelCatalogChangesTotal.WithLabelValues("status").Add(float64(statusChanged))
}

// tokenTypes are the label values of copilot_tokens_total.
var tokenTypes = []string{"input", "cache_read", "cache_write", "output", "reasoning"}

// RecordUsage records the token usage and cost of one completion. input is
// the whole prompt; the cache_read and cache_write portions are counted under
// their own types, so the input series holds only uncached prompt tokens.
func RecordUsage(model string, input, cacheRead, cacheWrite, output, reasoning int64, aiUnits float64) {
	m := sanitizeModel(model)
	uncached := max(input-cacheRead-cacheWrite, 0)
	for i, n := range []int64{uncached, cacheRead, cacheWrite, output, reasoning} {
		if n > 0 {
			TokensTotal.WithLabelValues(m, tokenTypes[i]).Add(float64(n))
		}
	}
	if aiUnits > 0 {
		AIUnitsTotal.WithLabelValues(m).Add(aiUnits)
	}
}

// RecordCompletion records metrics for a chat completion request.
func RecordCompletion(model string, stream bool, status string, duration time.Duration) {
	s := "false"
	if stream {
		s = "true"
	}
	m := sanitizeModel(model)
	ChatCompletionsTotal.WithLabelValues(m, s, status).Inc()
	ChatCompletionDuration.WithLabelValues(m, s).Observe(duration.Seconds())
}

const (
	// maxModelLabelLen bounds model label values.
	maxModelLabelLen = 64
	// otherModel groups model names that are not in the known catalog.
	otherModel = "other"
)

// knownModels holds the model IDs reported by the Copilot catalog. Until a
// catalog has been loaded, every model is labelled "other".
var knownModels atomic.Pointer[map[string]struct{}]

// SetKnownModels replaces the set of model IDs used as metric labels and
// pre-creates their completion counters at zero, so the first request of each
// series after a restart is visible to increase() and rate(). Cardinality stays
// bounded by the catalog: request input alone can never create a new series.
func SetKnownModels(ids []string) {
	set := map[string]struct{}{"auto": {}}
	for _, id := range ids {
		if id != "" && len(id) <= maxModelLabelLen {
			set[id] = struct{}{}
		}
	}
	knownModels.Store(&set)
	for m := range set {
		initCompletionCounters(m)
	}
	initCompletionCounters(otherModel)
}

func initCompletionCounters(model string) {
	for _, stream := range []string{"true", "false"} {
		for _, status := range []string{"success", "error"} {
			ChatCompletionsTotal.WithLabelValues(model, stream, status)
		}
	}
	for _, typ := range tokenTypes {
		TokensTotal.WithLabelValues(model, typ)
	}
	AIUnitsTotal.WithLabelValues(model)
}

// sanitizeModel limits the model label to prevent unbounded cardinality from
// user-controlled input: models in the known catalog keep their name, anything
// else is grouped under "other".
func sanitizeModel(model string) string {
	if model == "" || len(model) > maxModelLabelLen {
		return otherModel
	}
	if known := knownModels.Load(); known != nil {
		if _, ok := (*known)[model]; ok {
			return model
		}
	}
	return otherModel
}

// RecordImageAttachments increments the image attachment counter.
func RecordImageAttachments(count int) {
	ImageAttachmentsTotal.Add(float64(count))
}

// responseWriter wraps http.ResponseWriter to capture the status code.
type responseWriter struct {
	http.ResponseWriter
	statusCode int
	written    bool
}

func (rw *responseWriter) WriteHeader(code int) {
	if !rw.written {
		rw.statusCode = code
		rw.written = true
	}
	rw.ResponseWriter.WriteHeader(code)
}

func (rw *responseWriter) Write(b []byte) (int, error) {
	if !rw.written {
		rw.statusCode = http.StatusOK
		rw.written = true
	}
	return rw.ResponseWriter.Write(b)
}

// Flush implements http.Flusher for SSE streaming support.
func (rw *responseWriter) Flush() {
	if f, ok := rw.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

// normalizePath maps request paths to label-safe metric paths.
func normalizePath(path string) string {
	switch path {
	case "/", "/healthz", "/models", "/openapi.json",
		"/v1/models",
		"/v1/chat/completions",
		"/v1/embeddings",
		"/v1/responses",
		"/v1/messages",
		"/v1/messages/count_tokens",
		"/api/chat",
		"/api/generate",
		"/api/tags",
		"/api/show",
		"/api/ps",
		"/api/version":
		return path
	}
	if strings.HasPrefix(path, "/v1/models/") {
		return "/v1/models/{id}"
	}
	return "/other"
}

// normalizeMethod groups non-standard methods, which clients can make up.
func normalizeMethod(method string) string {
	switch method {
	case http.MethodGet, http.MethodHead, http.MethodPost, http.MethodPut, http.MethodPatch,
		http.MethodDelete, http.MethodConnect, http.MethodOptions, http.MethodTrace:
		return method
	}
	return "OTHER"
}

// Middleware returns HTTP middleware that records request metrics.
func Middleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/metrics" {
			next.ServeHTTP(w, r)
			return
		}

		start := time.Now()
		method, path := normalizeMethod(r.Method), normalizePath(r.URL.Path)

		HTTPRequestsInFlight.Inc()
		defer HTTPRequestsInFlight.Dec()

		rw := &responseWriter{ResponseWriter: w, statusCode: http.StatusOK}
		next.ServeHTTP(rw, r)

		duration := time.Since(start)
		HTTPRequestsTotal.WithLabelValues(method, path, strconv.Itoa(rw.statusCode)).Inc()
		HTTPRequestDuration.WithLabelValues(method, path).Observe(duration.Seconds())
	})
}
