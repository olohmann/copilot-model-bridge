// Package copilot talks to the GitHub Copilot model API over HTTP. It owns
// authentication, endpoint discovery, the model catalog and the translation of
// OpenAI Chat Completions requests to the endpoint each model supports. Both
// API surfaces (OpenAI and Ollama) use it.
package copilot

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/olohmann/copilot-model-bridge/internal/metrics"
)

const (
	defaultAPIURL    = "https://api.githubcopilot.com"
	defaultGitHubAPI = "https://api.github.com"
	// integrationID and apiVersion are those of the GitHub Copilot CLI.
	// Requests otherwise identify this server in their User-Agent.
	integrationID   = "copilot-developer-cli"
	apiVersion      = "2025-05-01"
	catalogTTL      = 10 * time.Minute
	catalogRetry    = time.Minute
	metadataTimeout = 30 * time.Second
	maxErrorBody    = 64 << 10
)

// Options configures a Client.
type Options struct {
	// GitHubToken authenticates to Copilot. When empty, the token of the
	// GitHub CLI (`gh auth token`) is used.
	GitHubToken string
	// DefaultModel is used for requests that do not name a model.
	DefaultModel string
	// Version is reported in the User-Agent.
	Version string
	Logger  *slog.Logger
	// APIURL overrides the Copilot API base URL and skips endpoint discovery.
	APIURL string
	// GitHubAPIURL overrides https://api.github.com.
	GitHubAPIURL string
	// HTTPClient overrides the HTTP client. Requests are bounded by their
	// context, not by a client timeout.
	HTTPClient *http.Client
	// tokenCommand overrides `gh auth token` (tests).
	tokenCommand func(context.Context) (string, error)
}

// Client is a Copilot API client. It is safe for concurrent use.
type Client struct {
	http         *http.Client
	tokens       *tokenSource
	logger       *slog.Logger
	userAgent    string
	defaultModel string
	githubAPI    string
	fixedAPIURL  bool

	mu     sync.Mutex
	apiURL string

	history catalogHistory // guarded by catalogMu

	catalogMu    sync.Mutex
	catalog      []Model
	catalogAt    time.Time
	catalogErr   error
	catalogTried time.Time     // start of the last fetch
	catalogFetch chan struct{} // non-nil while a fetch runs

	health healthCache
}

// NewClient returns a client; call Start before use.
func NewClient(opts Options) *Client {
	logger := opts.Logger
	if logger == nil {
		logger = slog.Default()
	}
	hc := opts.HTTPClient
	if hc == nil {
		hc = &http.Client{}
	}
	version := opts.Version
	if version == "" {
		version = "dev"
	}
	c := &Client{
		http:         hc,
		tokens:       newTokenSource(opts.GitHubToken, opts.tokenCommand),
		logger:       logger,
		userAgent:    "copilot-model-bridge/" + version,
		defaultModel: opts.DefaultModel,
		githubAPI:    strings.TrimRight(orDefault(opts.GitHubAPIURL, defaultGitHubAPI), "/"),
		apiURL:       strings.TrimRight(orDefault(opts.APIURL, defaultAPIURL), "/"),
		fixedAPIURL:  opts.APIURL != "",
	}
	return c
}

func orEmpty(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

func orDefault(v, fallback string) string {
	if v != "" {
		return v
	}
	return fallback
}

// Start resolves the GitHub token, discovers the account's Copilot API
// endpoint and loads the model catalog. Only a missing token is fatal: the
// other steps are retried by later requests.
func (c *Client) Start(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, metadataTimeout)
	defer cancel()
	if _, err := c.tokens.token(ctx); err != nil {
		// Stay up: requests report the missing sign-in, and signing in
		// later needs no restart.
		c.logger.Warn("not signed in to GitHub; requests fail until you sign in", "error", err)
	} else {
		c.logger.Info("Copilot authentication configured", "source", c.tokens.source())
	}
	if _, err := c.refreshHealth(ctx); err != nil {
		c.logger.Warn("Copilot account lookup failed; using the default API endpoint", "api", c.apiBase(), "error", err)
	} else {
		c.logger.Info("Copilot API endpoint", "api", c.apiBase())
	}
	if _, err := c.ListModels(ctx); err != nil {
		c.logger.Warn("model catalog unavailable at startup; metrics label every model as other until it loads", "error", err)
	}
	return nil
}

// Stop releases resources. It exists for symmetry with Start.
func (c *Client) Stop() {}

// ResolveModel returns the catalog ID of model, or of the configured default
// model when model is empty. It uses the cached catalog only; models not in it
// are returned as they are. The result is empty only when neither is set.
func (c *Client) ResolveModel(model string) string {
	if c == nil {
		return model
	}
	if model == "" {
		model = c.defaultModel
	}
	c.catalogMu.Lock()
	models := c.catalog
	c.catalogMu.Unlock()
	if m, ok := findModel(models, model); ok {
		return m.ID
	}
	return model
}

func (c *Client) apiBase() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.apiURL
}

// setAPIBase uses the API endpoint GitHub reports for the account. Requests
// carry the GitHub token, so only Copilot's own hosts are accepted.
func (c *Client) setAPIBase(endpoint string) {
	if c.fixedAPIURL || endpoint == "" {
		return
	}
	if !copilotURL(endpoint) {
		c.logger.Warn("ignoring an unexpected Copilot API endpoint", "endpoint", endpoint, "api", c.apiBase())
		return
	}
	c.mu.Lock()
	c.apiURL = strings.TrimRight(endpoint, "/")
	c.mu.Unlock()
}

// copilotURL reports whether endpoint is an HTTPS URL on githubcopilot.com or
// a subdomain.
func copilotURL(endpoint string) bool {
	u, err := url.Parse(endpoint)
	if err != nil || u.Scheme != "https" || u.User != nil {
		return false
	}
	host := strings.ToLower(u.Hostname())
	return host == "githubcopilot.com" || strings.HasSuffix(host, ".githubcopilot.com")
}

// do sends an authenticated request to the Copilot API. initiator, when set,
// is sent as X-Initiator. A 401 is retried once with a re-resolved token when
// the token source can produce a new one.
func (c *Client) do(ctx context.Context, method, path string, body []byte, accept, initiator string) (*http.Response, error) {
	return c.doWith(ctx, method, path, body, accept, initiator, nil)
}

// doWith is do with extra request headers.
func (c *Client) doWith(ctx context.Context, method, path string, body []byte, accept, initiator string, extra http.Header) (*http.Response, error) {
	for attempt := 0; ; attempt++ {
		token, err := c.tokens.token(ctx)
		if err != nil {
			return nil, err
		}
		req, err := http.NewRequestWithContext(ctx, method, c.apiBase()+path, bytes.NewReader(body))
		if err != nil {
			return nil, err
		}
		for k, vs := range extra {
			for _, v := range vs {
				req.Header.Add(k, v)
			}
		}
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Copilot-Integration-Id", integrationID)
		req.Header.Set("X-GitHub-Api-Version", apiVersion)
		if initiator != "" {
			req.Header.Set("X-Initiator", initiator)
		}
		req.Header.Set("User-Agent", c.userAgent)
		req.Header.Set("Accept", accept)
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		resp, err := c.http.Do(req)
		if err != nil {
			return nil, err
		}
		if resp.StatusCode == http.StatusUnauthorized && attempt == 0 && c.tokens.invalidate(token) {
			resp.Body.Close()
			continue
		}
		return resp, nil
	}
}

// getGitHub sends an authenticated GET to the GitHub REST API, retrying a 401
// once like do.
func (c *Client) getGitHub(ctx context.Context, path string, v any) error {
	for attempt := 0; ; attempt++ {
		token, err := c.tokens.token(ctx)
		if err != nil {
			return err
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.githubAPI+path, nil)
		if err != nil {
			return err
		}
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Accept", "application/json")
		req.Header.Set("User-Agent", c.userAgent)
		resp, err := c.http.Do(req)
		if err != nil {
			return err
		}
		if resp.StatusCode == http.StatusUnauthorized && attempt == 0 && c.tokens.invalidate(token) {
			resp.Body.Close()
			continue
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			return errorFromResponse(resp)
		}
		return json.NewDecoder(resp.Body).Decode(v)
	}
}

// Model is a chat model from the Copilot catalog.
type Model struct {
	ID                string
	Name              string
	Vendor            string
	Version           string
	Preview           bool
	ContextWindow     *int
	MaxPromptTokens   *int
	MaxOutputTokens   *int
	Vision            bool
	ToolCalls         bool
	ParallelToolCalls bool
	StructuredOutputs bool
	ReasoningEfforts  []string
	Endpoints         []string
	Status            ModelStatus
	// FirstSeen is when this server first saw the model in the catalog.
	FirstSeen time.Time
}

// ModelStatus is how a catalog model is available to the account.
type ModelStatus string

const (
	// StatusAvailable models are in the account's model picker.
	StatusAvailable ModelStatus = "available"
	// StatusHidden models are served but not offered in the model picker
	// (utility, legacy or pinned versions).
	StatusHidden ModelStatus = "hidden"
	// StatusDisabled models need to be enabled in the account's Copilot
	// policy settings first.
	StatusDisabled ModelStatus = "disabled"
)

// Supports reports whether the model accepts the given API endpoint, e.g.
// "/chat/completions" or "/responses".
func (m Model) Supports(endpoint string) bool { return slices.Contains(m.Endpoints, endpoint) }

// API is the upstream API this server uses for chat requests to the model:
// "chat_completions" or "responses". Empty when it supports neither.
func (m Model) API() string {
	switch {
	case m.Supports("/chat/completions"):
		return "chat_completions"
	case m.Supports("/responses"):
		return "responses"
	}
	return ""
}

// SupportsFiles reports whether file content parts (PDF, text) can be sent:
// they go through the Responses or Messages API.
func (m Model) SupportsFiles() bool { return m.Supports("/responses") || m.Supports("/v1/messages") }

type catalogResponse struct {
	Data []struct {
		ID                 string   `json:"id"`
		Name               string   `json:"name"`
		Vendor             string   `json:"vendor"`
		Version            string   `json:"version"`
		Preview            bool     `json:"preview"`
		ModelPickerEnabled bool     `json:"model_picker_enabled"`
		SupportedEndpoints []string `json:"supported_endpoints"`
		Policy             *struct {
			State string `json:"state"`
		} `json:"policy"`
		Capabilities struct {
			Type   string `json:"type"`
			Limits struct {
				MaxContextWindowTokens *int `json:"max_context_window_tokens"`
				MaxPromptTokens        *int `json:"max_prompt_tokens"`
				MaxOutputTokens        *int `json:"max_output_tokens"`
			} `json:"limits"`
			Supports struct {
				Vision            bool     `json:"vision"`
				ToolCalls         bool     `json:"tool_calls"`
				ParallelToolCalls bool     `json:"parallel_tool_calls"`
				StructuredOutputs bool     `json:"structured_outputs"`
				ReasoningEffort   []string `json:"reasoning_effort"`
			} `json:"supports"`
		} `json:"capabilities"`
	} `json:"data"`
}

// ListModels returns the chat models in the account's model picker, cached
// for ten minutes. Every successful refresh also updates metric model labels.
func (c *Client) ListModels(ctx context.Context) ([]Model, error) {
	all, err := c.models(ctx, false)
	if err != nil {
		return nil, err
	}
	available := make([]Model, 0, len(all))
	for _, m := range all {
		if m.Status == StatusAvailable {
			available = append(available, m)
		}
	}
	return available, nil
}

// ListAllModels returns every chat model in the catalog, including hidden and
// policy-disabled ones; see Model.Status.
func (c *Client) ListAllModels(ctx context.Context) ([]Model, error) {
	return c.models(ctx, false)
}

// models returns the catalog. A stale catalog is served while one background
// refresh runs; only a missing catalog, or a refresh forced for an unknown
// model, waits for the fetch. Fetches are bounded by metadataTimeout and never
// hold catalogMu during the HTTP call.
func (c *Client) models(ctx context.Context, refresh bool) ([]Model, error) {
	c.catalogMu.Lock()
	cached := c.catalog
	fresh := time.Since(c.catalogAt) < catalogTTL
	// Refreshes, forced or after a failure, are attempted at most once per
	// catalogRetry.
	canRetry := time.Since(c.catalogTried) > catalogRetry
	// A forced refresh joins a fetch already running, e.g. one just started
	// by the unforced lookup for the same model.
	joinFetch := refresh && c.catalogFetch != nil
	if cached != nil && (fresh && !refresh || !canRetry && !joinFetch) {
		c.catalogMu.Unlock()
		return cached, nil
	}
	if cached == nil && !canRetry && c.catalogFetch == nil {
		err := c.catalogErr
		c.catalogMu.Unlock()
		return nil, err
	}
	done := c.refreshCatalogLocked()
	c.catalogMu.Unlock()
	if cached != nil && !refresh {
		return cached, nil
	}
	select {
	case <-done:
	case <-ctx.Done():
		if cached != nil {
			return cached, nil
		}
		return nil, ctx.Err()
	}
	c.catalogMu.Lock()
	defer c.catalogMu.Unlock()
	if c.catalog == nil {
		return nil, c.catalogErr
	}
	return c.catalog, nil
}

// refreshCatalogLocked starts a catalog fetch unless one is running and
// returns a channel closed when it finishes. Caller holds catalogMu.
func (c *Client) refreshCatalogLocked() <-chan struct{} {
	if c.catalogFetch != nil {
		return c.catalogFetch
	}
	done := make(chan struct{})
	c.catalogFetch = done
	c.catalogTried = time.Now()
	go func() {
		defer close(done)
		ctx, cancel := context.WithTimeout(context.Background(), metadataTimeout)
		defer cancel()
		cat, err := c.fetchCatalog(ctx)
		c.catalogMu.Lock()
		defer c.catalogMu.Unlock()
		c.catalogFetch = nil
		c.catalogErr = err
		if err != nil {
			if c.catalog != nil {
				// Keep serving the last catalog; retry after catalogRetry.
				c.logger.Warn("model catalog refresh failed; using the cached catalog", "error", err)
			}
			return
		}
		c.setCatalogLocked(cat)
	}()
	return done
}

// setCatalogLocked stores a fetched catalog. Caller holds catalogMu.
func (c *Client) setCatalogLocked(cat *catalogResponse) {
	now := time.Now()
	models := make([]Model, 0, len(cat.Data))
	for _, m := range cat.Data {
		if m.Capabilities.Type != "chat" {
			continue
		}
		status := StatusAvailable
		switch {
		case m.Policy != nil && m.Policy.State != "" && m.Policy.State != "enabled":
			status = StatusDisabled
		case !m.ModelPickerEnabled:
			status = StatusHidden
		}
		models = append(models, Model{
			ID:                m.ID,
			Name:              m.Name,
			Vendor:            m.Vendor,
			Version:           m.Version,
			Preview:           m.Preview,
			ContextWindow:     m.Capabilities.Limits.MaxContextWindowTokens,
			MaxPromptTokens:   m.Capabilities.Limits.MaxPromptTokens,
			MaxOutputTokens:   m.Capabilities.Limits.MaxOutputTokens,
			Vision:            m.Capabilities.Supports.Vision,
			ToolCalls:         m.Capabilities.Supports.ToolCalls,
			ParallelToolCalls: m.Capabilities.Supports.ParallelToolCalls,
			StructuredOutputs: m.Capabilities.Supports.StructuredOutputs,
			// Some older catalog entries list no endpoints; clients get [], not null.
			ReasoningEfforts: orEmpty(m.Capabilities.Supports.ReasoningEffort),
			Endpoints:        orEmpty(m.SupportedEndpoints),
			Status:           status,
		})
	}
	c.history.update(models, now, c.logger)
	c.catalog, c.catalogAt = models, now
	ids := make([]string, 0, len(cat.Data))
	for _, m := range cat.Data {
		// Embedding models are not listed, but their usage is metered.
		if m.Capabilities.Type == "embeddings" {
			ids = append(ids, m.ID)
		}
	}
	available := 0
	for _, m := range models {
		ids = append(ids, m.ID)
		if m.Status == StatusAvailable {
			available++
		}
	}
	metrics.SetKnownModels(ids)
	c.setModelCount(available)
}

func (c *Client) fetchCatalog(ctx context.Context) (*catalogResponse, error) {
	resp, err := c.do(ctx, http.MethodGet, "/models", nil, "application/json", "")
	if err != nil {
		return nil, fmt.Errorf("list models: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("list models: %w", errorFromResponse(resp))
	}
	var cat catalogResponse
	if err := json.NewDecoder(resp.Body).Decode(&cat); err != nil {
		return nil, fmt.Errorf("decode model catalog: %w", err)
	}
	return &cat, nil
}

// lookupModel finds a catalog model, also by an Anthropic-style spelling of its
// ID, refreshing a stale catalog once when the model is unknown. ok is false
// when the model is not listed.
func (c *Client) lookupModel(ctx context.Context, id string) (Model, bool, error) {
	for _, refresh := range []bool{false, true} {
		models, err := c.models(ctx, refresh)
		if err != nil {
			return Model{}, false, err
		}
		if m, ok := findModel(models, id); ok {
			return m, true, nil
		}
	}
	return Model{}, false, nil
}

// Error is a failure reported by Copilot or detected in its response.
type Error struct {
	// Status is the HTTP status to report to clients.
	Status  int
	Type    string
	Code    string
	Message string
	// RetryAfter is Copilot's Retry-After header, for clients to back off.
	RetryAfter string
}

// maxLoggedMessage bounds the message in Error's text, which is logged: an
// upstream message may quote the request.
const maxLoggedMessage = 300

func (e *Error) Error() string {
	message := e.Message
	if len(message) > maxLoggedMessage {
		message = strings.ToValidUTF8(message[:maxLoggedMessage], "") + "…"
	}
	if e.Code != "" {
		return fmt.Sprintf("copilot: %s (%s, HTTP %d)", message, e.Code, e.Status)
	}
	return fmt.Sprintf("copilot: %s (HTTP %d)", message, e.Status)
}

// apiError is the error object of OpenAI-style error payloads.
type apiError struct {
	Message string `json:"message"`
	Type    string `json:"type"`
	Code    any    `json:"code"`
}

func (a *apiError) toError(status int) *Error {
	e := &Error{Status: status, Type: a.Type, Message: a.Message}
	switch code := a.Code.(type) {
	case string:
		e.Code = code
	case float64:
		e.Code = fmt.Sprint(code)
	}
	if e.Message == "" {
		e.Message = "Copilot request failed"
	}
	return e
}

// errorFromResponse reads an upstream error response.
func errorFromResponse(resp *http.Response) *Error {
	e := parseErrorResponse(resp)
	e.RetryAfter = resp.Header.Get("Retry-After")
	return e
}

func parseErrorResponse(resp *http.Response) *Error {
	body, _ := io.ReadAll(io.LimitReader(resp.Body, maxErrorBody))
	var payload struct {
		Error   json.RawMessage `json:"error"`
		Message string          `json:"message"`
	}
	if json.Unmarshal(body, &payload) == nil {
		var detail apiError
		if len(payload.Error) > 0 && json.Unmarshal(payload.Error, &detail) == nil {
			return detail.toError(resp.StatusCode)
		}
		var msg string
		if len(payload.Error) > 0 && json.Unmarshal(payload.Error, &msg) == nil && msg != "" {
			return &Error{Status: resp.StatusCode, Message: msg}
		}
		if payload.Message != "" {
			return &Error{Status: resp.StatusCode, Message: payload.Message}
		}
	}
	msg := strings.TrimSpace(string(body))
	if msg == "" || len(msg) > 300 {
		msg = http.StatusText(resp.StatusCode)
	}
	return &Error{Status: resp.StatusCode, Message: msg}
}

// invalidRequest returns a 400 error for a request this server rejects.
func invalidRequest(format string, args ...any) *Error {
	return &Error{Status: http.StatusBadRequest, Type: "invalid_request_error", Message: fmt.Sprintf(format, args...)}
}

// AsError returns err as an *Error when it is one.
func AsError(err error) (*Error, bool) {
	var e *Error
	ok := errors.As(err, &e)
	return e, ok
}
