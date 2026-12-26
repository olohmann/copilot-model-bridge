package config_test

import (
	"os"
	"testing"
	"time"

	"github.com/olohmann/copilot-model-bridge/internal/config"
)

func TestLoad_Defaults(t *testing.T) {
	// Unset env vars that might interfere
	os.Unsetenv("PORT")
	os.Unsetenv("API_KEY")
	os.Unsetenv("LOG_LEVEL")

	cfg := config.Load()

	if cfg.Port != "8080" {
		t.Errorf("expected default port 8080, got %s", cfg.Port)
	}
	if cfg.APIKey != "" {
		t.Errorf("expected empty API key, got %s", cfg.APIKey)
	}
	if cfg.LogLevel != "info" {
		t.Errorf("expected info log level, got %s", cfg.LogLevel)
	}
}

func TestLoad_CustomValues(t *testing.T) {
	os.Setenv("PORT", "9090")
	os.Setenv("API_KEY", "test-key")
	os.Setenv("LOG_LEVEL", "DEBUG")
	defer func() {
		os.Unsetenv("PORT")
		os.Unsetenv("API_KEY")
		os.Unsetenv("LOG_LEVEL")
	}()

	cfg := config.Load()

	if cfg.Port != "9090" {
		t.Errorf("expected 9090, got %s", cfg.Port)
	}
	if cfg.APIKey != "test-key" {
		t.Errorf("expected test-key, got %s", cfg.APIKey)
	}
	if cfg.LogLevel != "debug" {
		t.Errorf("expected debug (lowercased), got %s", cfg.LogLevel)
	}
}

func TestDefaultModel_Precedence(t *testing.T) {
	t.Setenv("DEFAULT_MODEL", "")
	if got := config.Load().DefaultModel; got != config.DefaultModel {
		t.Errorf("expected built-in default %q, got %q", config.DefaultModel, got)
	}

	t.Setenv("DEFAULT_MODEL", "gpt-6-luna")
	cfg := config.Load()
	if cfg.DefaultModel != "gpt-6-luna" {
		t.Errorf("expected env override gpt-6-luna, got %q", cfg.DefaultModel)
	}

	cfg.ApplyFlags("", "", "claude-sonnet-5")
	if cfg.DefaultModel != "claude-sonnet-5" {
		t.Errorf("expected flag override claude-sonnet-5, got %q", cfg.DefaultModel)
	}
}

func TestListenAddr(t *testing.T) {
	t.Setenv("PORT", "9090")
	for _, c := range []struct {
		host, key, flag, want string
		exposed               bool
	}{
		{want: "127.0.0.1:9090"},
		{key: "k", want: ":9090"},
		{host: "*", want: ":9090", exposed: true},
		{host: "*", key: "k", want: ":9090"},
		{host: "0.0.0.0", want: "0.0.0.0:9090", exposed: true},
		{host: "127.0.0.1", key: "k", want: "127.0.0.1:9090"},
		{host: "localhost", want: "localhost:9090"},
		{host: "*", flag: "::1", want: "[::1]:9090"},
		{flag: "*", want: ":9090", exposed: true},
	} {
		t.Setenv("HOST", c.host)
		t.Setenv("API_KEY", c.key)
		cfg := config.Load()
		cfg.ApplyFlags(c.flag, "", "")
		if got := cfg.ListenAddr(); got != c.want || cfg.Exposed() != c.exposed {
			t.Errorf("%+v: listen addr = %q, exposed = %v", c, got, cfg.Exposed())
		}
	}
}

func TestCompletionTimeoutAndKeepAlive(t *testing.T) {
	t.Setenv("COMPLETION_TIMEOUT", "")
	t.Setenv("SSE_KEEPALIVE_INTERVAL", "")
	t.Setenv("AGENT_COMPLETION_TIMEOUT", "")
	cfg := config.Load()
	if cfg.CompletionTimeout != config.DefaultCompletionTimeout || cfg.SSEKeepAlive != config.DefaultSSEKeepAlive ||
		cfg.AgentCompletionTimeout != config.DefaultAgentCompletionTimeout {
		t.Fatalf("defaults: timeout=%s keepalive=%s", cfg.CompletionTimeout, cfg.SSEKeepAlive)
	}

	t.Setenv("COMPLETION_TIMEOUT", "90s")
	t.Setenv("SSE_KEEPALIVE_INTERVAL", "0")
	cfg = config.Load()
	if cfg.CompletionTimeout != 90*time.Second || cfg.SSEKeepAlive != 0 {
		t.Fatalf("overrides: timeout=%s keepalive=%s", cfg.CompletionTimeout, cfg.SSEKeepAlive)
	}

	// A zero or invalid budget would make every request fail immediately.
	for _, v := range []string{"0", "-1m", "soon"} {
		t.Setenv("COMPLETION_TIMEOUT", v)
		if got := config.Load().CompletionTimeout; got != config.DefaultCompletionTimeout {
			t.Errorf("COMPLETION_TIMEOUT=%q gave %s, want default", v, got)
		}
	}
}
