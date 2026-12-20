package observe

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestTrackerLifecycleAndOutcomes(t *testing.T) {
	rec := NewRecorder(10)
	cases := []struct {
		name   string
		apply  func(*Tracker)
		status int
		cancel bool
		want   string
	}{
		{"success", func(*Tracker) {}, 200, false, OutcomeSuccess},
		{"tool calls", func(tr *Tracker) { tr.ToolCall("clipboard__copy") }, 200, false, OutcomeToolCalls},
		{"http error", func(*Tracker) {}, 400, false, OutcomeError},
		{"sse error", func(tr *Tracker) { tr.Error("rate_limit", "slow down") }, 200, false, OutcomeError},
		{"timeout", func(tr *Tracker) { tr.Error("completion_timeout", "timed out") }, 200, false, OutcomeTimeout},
		{"gateway timeout", func(*Tracker) {}, 504, false, OutcomeTimeout},
		{"cancelled", func(*Tracker) {}, 200, true, OutcomeCancelled},
	}
	for _, c := range cases {
		tr := rec.Start("openai", "/v1/chat/completions", "curl")
		tr.SetRequest("claude-sonnet-5.5", true, "high")
		c.apply(tr)
		tr.Finish(c.status, c.cancel)
		got := rec.Recent(1)[0]
		if got.Outcome != c.want {
			t.Errorf("%s: outcome = %q, want %q", c.name, got.Outcome, c.want)
		}
	}
	s := rec.Stats()
	if s.Requests != int64(len(cases)) || s.Errors != 4 || s.InFlight != 0 {
		t.Fatalf("stats = %+v", s)
	}
	if len(s.Models) != 1 || s.Models[0].Model != "claude-sonnet-5.5" || s.Models[0].ToolCalls != 1 {
		t.Fatalf("model stats = %+v", s.Models)
	}
	if s.Clients["curl"] != int64(len(cases)) {
		t.Fatalf("client stats = %+v", s.Clients)
	}
}

func TestTrackerIgnoresLateCallbacksAndNil(t *testing.T) {
	var nilTracker *Tracker
	nilTracker.ToolCall("x")
	nilTracker.Finish(200, false) // must not panic

	rec := NewRecorder(10)
	tr := rec.Start("openai", "/v1/chat/completions", "curl")
	tr.FirstToken()
	first := *rec.Recent(1)[0].FirstTokenMs
	time.Sleep(5 * time.Millisecond)
	tr.FirstToken()
	if got := *rec.Recent(1)[0].FirstTokenMs; got != first {
		t.Errorf("first token re-recorded: %d → %d", first, got)
	}
	tr.Finish(200, false)
	tr.ToolCall("late")
	tr.Error("late", "late")
	tr.Finish(500, false)
	got := rec.Recent(1)[0]
	if got.Outcome != OutcomeSuccess || len(got.ToolCalls) != 0 || got.ErrorType != "" || got.Status != 200 {
		t.Fatalf("late callbacks changed a finished record: %+v", got)
	}
}

func TestRecorderHistoryRingAndOrder(t *testing.T) {
	rec := NewRecorder(3)
	for i := 0; i < 5; i++ {
		tr := rec.Start("openai", "/v1/chat/completions", "curl")
		tr.SetRequest(fmt.Sprintf("m%d", i), false, "")
		tr.Finish(200, false)
	}
	live := rec.Start("openai", "/v1/chat/completions", "curl")
	live.SetRequest("live", true, "")
	got := rec.Recent(0)
	var models []string
	for _, r := range got {
		models = append(models, r.Model)
	}
	if strings.Join(models, ",") != "live,m4,m3,m2" {
		t.Fatalf("recent order = %v", models)
	}
	if got[0].Outcome != OutcomeInFlight {
		t.Fatalf("in-flight record outcome = %q", got[0].Outcome)
	}
	if n := len(rec.Recent(2)); n != 2 {
		t.Fatalf("limit ignored: %d", n)
	}
}

func TestUsageAndLatencyAggregates(t *testing.T) {
	rec := NewRecorder(10)
	for i := 0; i < 3; i++ {
		tr := rec.Start("openai", "/v1/chat/completions", "Raycast")
		tr.SetRequest("gpt-6-sol", false, "")
		tr.AddUsage(Usage{InputTokens: 10, OutputTokens: 5, Cost: 0.5})
		tr.AddUsage(Usage{InputTokens: 1})
		tr.Finish(200, false)
	}
	s := rec.Stats()
	if s.Usage.InputTokens != 33 || s.Usage.OutputTokens != 15 || s.Usage.Cost != 1.5 {
		t.Fatalf("total usage = %+v", s.Usage)
	}
	if s.Models[0].Usage.InputTokens != 33 || s.Models[0].LastUsed.IsZero() {
		t.Fatalf("model usage = %+v", s.Models[0])
	}
}

func TestSubscribeEventsAndSlowSubscriber(t *testing.T) {
	rec := NewRecorder(10)
	events, cancel := rec.Subscribe()
	tr := rec.Start("openai", "/v1/chat/completions", "curl")
	tr.SetRequest("m", true, "")
	tr.Finish(200, false)
	var types []string
	for len(types) < 3 {
		select {
		case e := <-events:
			types = append(types, e.Type)
		case <-time.After(time.Second):
			t.Fatalf("missing events, got %v", types)
		}
	}
	if strings.Join(types, ",") != "started,updated,finished" {
		t.Fatalf("event order = %v", types)
	}
	cancel()
	cancel() // idempotent

	// A subscriber that never reads must not block publishers.
	_, stuckCancel := rec.Subscribe()
	defer stuckCancel()
	done := make(chan struct{})
	go func() {
		for i := 0; i < subscriberBuffer*2; i++ {
			rec.Start("openai", "/x", "curl").Finish(200, false)
		}
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("slow subscriber blocked request tracking")
	}
	if rec.Stats().Dropped == 0 {
		t.Fatal("dropped events not counted")
	}
}

func TestRecorderConcurrentUse(t *testing.T) {
	rec := NewRecorder(50)
	events, cancel := rec.Subscribe()
	defer cancel()
	go func() {
		for range events {
		}
	}()
	var wg sync.WaitGroup
	for i := 0; i < 32; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			tr := rec.Start("openai", "/v1/chat/completions", "curl")
			tr.SetRequest(fmt.Sprintf("m%d", i%4), true, "")
			tr.FirstToken()
			tr.ToolCall("t")
			tr.AddUsage(Usage{InputTokens: 1})
			_ = rec.Recent(10)
			_ = rec.Stats()
			tr.Finish(200, false)
		}(i)
	}
	wg.Wait()
	if s := rec.Stats(); s.Requests != 32 || s.InFlight != 0 {
		t.Fatalf("stats = %+v", s)
	}
}

func TestMiddlewareCapturesStatusAndErrors(t *testing.T) {
	rec := NewRecorder(10)
	mw := Middleware(rec, map[string]string{"/v1/chat/completions": "openai", "/api/chat": "ollama"})
	cases := []struct {
		path, body, wantType, wantMsg, outcome string
		status                                 int
	}{
		{"/v1/chat/completions", `{"error":{"message":"bad model","type":"invalid_request_error","code":null}}`, "invalid_request_error", "bad model", OutcomeError, 400},
		{"/v1/chat/completions", `{"error":{"message":"gone","type":"invalid_request_error","code":"tool_session_expired"}}`, "tool_session_expired", "gone", OutcomeError, 409},
		{"/api/chat", `{"error":"model not found"}`, "error", "model not found", OutcomeError, 404},
		{"/v1/chat/completions", `{"ok":true}`, "", "", OutcomeSuccess, 200},
	}
	for _, c := range cases {
		h := mw(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if From(r.Context()) == nil {
				t.Error("tracked request lacks a tracker")
			}
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(c.status)
			_, _ = w.Write([]byte(c.body))
		}))
		req := httptest.NewRequest(http.MethodPost, c.path, nil)
		req.Header.Set("User-Agent", "Raycast/1.100 (macOS)")
		h.ServeHTTP(httptest.NewRecorder(), req)
		got := rec.Recent(1)[0]
		if got.Status != c.status || got.Outcome != c.outcome || got.ErrorType != c.wantType || got.ErrorMessage != c.wantMsg || got.Client != "Raycast" {
			t.Errorf("%s %d: record = %+v", c.path, c.status, got)
		}
	}

	// Untracked paths pass through without a tracker or record.
	before := rec.Stats().Requests
	mw(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if From(r.Context()) != nil {
			t.Error("untracked path got a tracker")
		}
	})).ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/v1/models", nil))
	if rec.Stats().Requests != before {
		t.Error("untracked path was recorded")
	}
}

func TestMiddlewarePreservesFlusherAndCancellation(t *testing.T) {
	rec := NewRecorder(10)
	mw := Middleware(rec, map[string]string{"/v1/chat/completions": "openai"})
	ctx, cancel := context.WithCancel(context.Background())
	h := mw(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, ok := w.(http.Flusher); !ok {
			t.Error("wrapped writer lost http.Flusher (SSE would break)")
		}
		cancel()
	}))
	h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil).WithContext(ctx))
	if got := rec.Recent(1)[0].Outcome; got != OutcomeCancelled {
		t.Fatalf("outcome = %q, want cancelled", got)
	}
}

func TestClientFromUserAgent(t *testing.T) {
	for ua, want := range map[string]string{
		"":                                       "unknown",
		"Raycast/1.98.0":                         "Raycast",
		"OpenAI/Python 2.3.0":                    "OpenAI Python",
		"OpenAI/JS 5.1.0":                        "OpenAI JS",
		"curl/8.7.1":                             "curl",
		"Go-http-client/1.1":                     "Go",
		"python-httpx/0.28":                      "Python",
		"ollama-js/0.5":                          "Ollama client",
		"claude-cli/2.1.332 (external, sdk-cli)": "Claude Code",
		"codex_exec/0.172.0 (Mac OS 27.2.1; arm64) ghostty": "Codex",
		"MyTool/1.0 (+https://x)":                           "MyTool",
		"<script>alert(1)</script>/1":                       "scriptalert",
		strings.Repeat("a", 100) + "/":                      strings.Repeat("a", 32),
	} {
		if got := ClientFromUserAgent(ua); got != want {
			t.Errorf("ClientFromUserAgent(%q) = %q, want %q", ua, got, want)
		}
	}
}

func TestErrorMessageTruncated(t *testing.T) {
	rec := NewRecorder(1)
	tr := rec.Start("openai", "/v1/chat/completions", "curl")
	tr.Error("x", strings.Repeat("e", 2000))
	tr.Finish(200, false)
	if n := len(rec.Recent(1)[0].ErrorMessage); n > maxErrorMessage+4 {
		t.Fatalf("error message not truncated: %d bytes", n)
	}
}
