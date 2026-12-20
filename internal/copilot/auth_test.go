package copilot

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

func TestDo_RetriesWithFreshTokenAfter401(t *testing.T) {
	var seen []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = append(seen, r.Header.Get("Authorization"))
		if r.Header.Get("Copilot-Integration-Id") != integrationID || r.Header.Get("X-GitHub-Api-Version") != apiVersion {
			t.Errorf("missing Copilot headers: %v", r.Header)
		}
		if r.Header.Get("Authorization") == "Bearer old" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()
	tokens := []string{"old", "new"}
	c := NewClient(Options{
		APIURL: srv.URL, Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
		tokenCommand: func(context.Context) (string, error) {
			tok := tokens[0]
			tokens = tokens[1:]
			return tok, nil
		},
	})
	resp, err := c.do(context.Background(), http.MethodGet, "/models", nil, "application/json", "")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || len(seen) != 2 || seen[1] != "Bearer new" {
		t.Fatalf("status %d, attempts %v", resp.StatusCode, seen)
	}
}

func TestDo_ConfiguredTokenIsNotRetried(t *testing.T) {
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer srv.Close()
	c := NewClient(Options{GitHubToken: "static", APIURL: srv.URL})
	resp, err := c.do(context.Background(), http.MethodGet, "/models", nil, "application/json", "")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized || calls != 1 {
		t.Fatalf("status %d after %d calls", resp.StatusCode, calls)
	}
}

func TestModels_FailedRefreshKeepsCachedCatalog(t *testing.T) {
	var fail atomic.Bool
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if fail.Load() {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		w.Write([]byte(`{"data":[{"id":"m","model_picker_enabled":true,"supported_endpoints":["/responses"],"capabilities":{"type":"chat"}}]}`))
	}))
	defer srv.Close()
	c := NewClient(Options{GitHubToken: "t", APIURL: srv.URL, Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
	if _, err := c.ListModels(context.Background()); err != nil {
		t.Fatal(err)
	}
	fail.Store(true)
	c.catalogMu.Lock()
	c.catalogAt = time.Now().Add(-2 * catalogTTL)
	c.catalogTried = c.catalogAt
	c.catalogMu.Unlock()
	for range 3 {
		m, listed, err := c.lookupModel(context.Background(), "m")
		if err != nil || !listed || !m.Supports("/responses") {
			t.Fatalf("stale catalog not used: %+v %t %v", m, listed, err)
		}
		c.catalogMu.Lock()
		fetch := c.catalogFetch
		c.catalogMu.Unlock()
		if fetch != nil {
			<-fetch
		}
	}
	if got := calls.Load(); got != 2 {
		t.Fatalf("expected one failed refresh, then backoff; got %d catalog calls", got)
	}
}

func TestModels_StaleCatalogDoesNotWaitForSlowRefresh(t *testing.T) {
	release := make(chan struct{})
	var slow atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if slow.Load() {
			<-release
		}
		w.Write([]byte(`{"data":[{"id":"m","model_picker_enabled":true,"supported_endpoints":["/chat/completions"],"capabilities":{"type":"chat"}}]}`))
	}))
	defer srv.Close()
	defer close(release)
	c := NewClient(Options{GitHubToken: "t", APIURL: srv.URL, Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
	if _, err := c.ListModels(context.Background()); err != nil {
		t.Fatal(err)
	}
	slow.Store(true)
	c.catalogMu.Lock()
	c.catalogAt = time.Now().Add(-2 * catalogTTL)
	c.catalogTried = c.catalogAt
	c.catalogMu.Unlock()
	done := make(chan struct{})
	go func() {
		defer close(done)
		for range 5 {
			if _, listed, err := c.lookupModel(context.Background(), "m"); err != nil || !listed {
				t.Errorf("lookup failed: %t %v", listed, err)
			}
		}
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("lookups blocked on a slow catalog refresh")
	}
}

func TestModels_UnknownModelRespectsRetryBackoff(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.Write([]byte(`{"data":[{"id":"m","model_picker_enabled":true,"supported_endpoints":["/chat/completions"],"capabilities":{"type":"chat"}}]}`))
	}))
	defer srv.Close()
	c := NewClient(Options{GitHubToken: "t", APIURL: srv.URL, Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
	for range 5 {
		if _, listed, err := c.lookupModel(context.Background(), "unknown"); err != nil || listed {
			t.Fatalf("lookup: %t %v", listed, err)
		}
	}
	if got := calls.Load(); got != 1 {
		t.Fatalf("unknown models refetched the catalog %d times, want 1", got)
	}
}

func TestGetGitHub_RetriesWithFreshTokenAfter401(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") == "Bearer old" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Write([]byte(`{"login":"octocat"}`))
	}))
	defer srv.Close()
	tokens := []string{"old", "new"}
	c := NewClient(Options{GitHubAPIURL: srv.URL, APIURL: srv.URL, tokenCommand: func(context.Context) (string, error) {
		tok := tokens[0]
		tokens = tokens[1:]
		return tok, nil
	}})
	var user copilotUser
	if err := c.getGitHub(context.Background(), "/copilot_internal/user", &user); err != nil || user.Login != "octocat" {
		t.Fatalf("user %+v, err %v", user, err)
	}
}

func TestModels_ForcedRefreshSeesNewModelInStaleCatalog(t *testing.T) {
	var added atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		data := `{"id":"m","model_picker_enabled":true,"supported_endpoints":["/chat/completions"],"capabilities":{"type":"chat"}}`
		if added.Load() {
			time.Sleep(50 * time.Millisecond)
			data += `,{"id":"new","model_picker_enabled":true,"supported_endpoints":["/responses"],"capabilities":{"type":"chat"}}`
		}
		w.Write([]byte(`{"data":[` + data + `]}`))
	}))
	defer srv.Close()
	c := NewClient(Options{GitHubToken: "t", APIURL: srv.URL, Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
	if _, err := c.ListModels(context.Background()); err != nil {
		t.Fatal(err)
	}
	added.Store(true)
	c.catalogMu.Lock()
	c.catalogAt = time.Now().Add(-2 * catalogTTL)
	c.catalogTried = c.catalogAt
	c.catalogMu.Unlock()
	if m, listed, err := c.lookupModel(context.Background(), "new"); err != nil || !listed || !m.Supports("/responses") {
		t.Fatalf("new model not found after refresh: %+v %t %v", m, listed, err)
	}
}

func TestSignedOut_StartsAndRecoversAfterSignIn(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/copilot_internal/user":
			w.Write([]byte(`{"login":"octocat"}`))
		case "/models":
			w.Write([]byte(`{"data":[{"id":"m","model_picker_enabled":true,"supported_endpoints":["/chat/completions"],"capabilities":{"type":"chat"}}]}`))
		default:
			w.Write([]byte("data: {\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n"))
		}
	}))
	defer srv.Close()
	var signedIn atomic.Bool
	var lookups atomic.Int32
	c := NewClient(Options{
		APIURL: srv.URL, GitHubAPIURL: srv.URL, Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
		tokenCommand: func(context.Context) (string, error) {
			lookups.Add(1)
			if !signedIn.Load() {
				return "", errors.New("gh: not logged in")
			}
			return "token", nil
		},
	})
	if err := c.Start(context.Background()); err != nil {
		t.Fatalf("start must not fail when signed out: %v", err)
	}
	body := map[string]json.RawMessage{"model": json.RawMessage(`"m"`), "messages": json.RawMessage(`[{"role":"user","content":"hi"}]`)}
	for range 3 {
		_, err := c.ChatCompletion(context.Background(), body)
		if e, ok := AsError(err); !ok || e.Status != http.StatusUnauthorized || e.Code != "not_signed_in" {
			t.Fatalf("err = %v", err)
		}
	}
	if _, err := c.ListModels(context.Background()); err == nil {
		t.Fatal("models listed while signed out")
	}
	if h := c.Health(context.Background(), false); h.Authenticated || h.AuthMessage == "" || h.AuthError != "" {
		t.Fatalf("health = %+v", h)
	}
	if n := lookups.Load(); n > 2 {
		t.Fatalf("gh ran %d times while signed out; failures should be reused", n)
	}

	signedIn.Store(true)
	if h := c.Health(context.Background(), true); !h.Authenticated {
		t.Fatalf("health after sign-in = %+v", h)
	}
	stream, err := c.ChatCompletion(context.Background(), body)
	if err != nil {
		t.Fatalf("completion after sign-in: %v", err)
	}
	stream.Close()
	if models, err := c.ListModels(context.Background()); err != nil || len(models) != 1 {
		t.Fatalf("models after sign-in: %v %v", models, err)
	}
}

func TestToken_CancelledRequestDoesNotCacheSignOut(t *testing.T) {
	var calls atomic.Int32
	s := newTokenSource("", func(ctx context.Context) (string, error) {
		calls.Add(1)
		if err := ctx.Err(); err != nil {
			return "", err
		}
		return "token", nil
	})
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if tok, err := s.token(ctx); err != nil || tok != "token" {
		t.Fatalf("a cancelled request must not abort the gh lookup: %q %v", tok, err)
	}
}

func TestGHPath_PrefersGHPath(t *testing.T) {
	t.Setenv("GH_PATH", "/custom/gh")
	if p, err := ghPath(); err != nil || p != "/custom/gh" {
		t.Fatalf("ghPath = %q, %v", p, err)
	}
}
