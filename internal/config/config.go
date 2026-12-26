package config

import (
	"net"
	"os"
	"strings"
	"time"
)

// Config holds the application configuration.
type Config struct {
	// Host is the interface the HTTP server binds to; "*" binds all
	// interfaces. When empty, see ListenHost.
	Host string
	// Port is the HTTP server listen port.
	Port string
	// AdminAddr is the loopback host:port of the optional admin API. The admin
	// API is enabled only when both AdminAddr and AdminToken are set.
	AdminAddr string
	// AdminToken is the bearer token required by the admin API.
	AdminToken string
	// ExitWithParent shuts the server down when its parent process exits, so
	// a supervising app never leaves an orphaned server holding the port.
	ExitWithParent bool
	// APIKey is the optional Bearer token for authenticating API requests.
	// If empty, authentication is disabled.
	APIKey string
	// AllowedOrigins are web origins, besides loopback ones, whose pages may
	// call the server when no APIKey is set.
	AllowedOrigins []string
	// LogLevel controls logging verbosity ("debug", "info", "warn", "error").
	LogLevel string
	// GitHubToken authenticates to Copilot. When empty, the GitHub CLI's token
	// (`gh auth token`) is used.
	GitHubToken string
	// DefaultModel is the model used when a request does not specify one.
	DefaultModel string
	// CompletionTimeout is the total budget of one chat request, from session
	// setup to the final response byte.
	CompletionTimeout time.Duration
	// SSEKeepAlive is how long an OpenAI stream may stay silent before a
	// keepalive comment is written. Zero disables keepalives.
	SSEKeepAlive time.Duration
	// AgentCompletionTimeout is the total budget of one request to the
	// Responses or Messages API, whose agent turns run longer.
	AgentCompletionTimeout time.Duration
}

// DefaultModel is the built-in fallback model: fast (sub-second time to first
// token), in the cheapest price tier, and strong at summarisation.
const DefaultModel = "claude-haiku-5.5"

// DefaultCompletionTimeout is the default total budget of one chat request.
const DefaultCompletionTimeout = 5 * time.Minute

// DefaultAgentCompletionTimeout is the default total budget of one Responses
// or Messages request.
const DefaultAgentCompletionTimeout = 30 * time.Minute

// DefaultSSEKeepAlive is the default silence before an SSE keepalive comment.
const DefaultSSEKeepAlive = 15 * time.Second

// Load reads configuration from environment variables.
func Load() *Config {
	return &Config{
		Host:                   os.Getenv("HOST"),
		Port:                   envOrDefault("PORT", "8080"),
		AdminAddr:              os.Getenv("ADMIN_ADDR"),
		AdminToken:             os.Getenv("ADMIN_TOKEN"),
		ExitWithParent:         os.Getenv("EXIT_WITH_PARENT") == "true",
		APIKey:                 os.Getenv("API_KEY"),
		AllowedOrigins:         envList("ALLOWED_ORIGINS"),
		LogLevel:               strings.ToLower(envOrDefault("LOG_LEVEL", "info")),
		GitHubToken:            os.Getenv("GITHUB_TOKEN"),
		DefaultModel:           envOrDefault("DEFAULT_MODEL", DefaultModel),
		CompletionTimeout:      envPositiveDurationOrDefault("COMPLETION_TIMEOUT", DefaultCompletionTimeout),
		SSEKeepAlive:           envDurationOrDefault("SSE_KEEPALIVE_INTERVAL", DefaultSSEKeepAlive),
		AgentCompletionTimeout: envPositiveDurationOrDefault("AGENT_COMPLETION_TIMEOUT", DefaultAgentCompletionTimeout),
	}
}

// ApplyFlags overrides configuration with CLI flag values (if non-empty).
func (c *Config) ApplyFlags(flagHost, flagPort, flagDefaultModel string) {
	if flagHost != "" {
		c.Host = flagHost
	}
	if flagDefaultModel != "" {
		c.DefaultModel = flagDefaultModel
	}
	if flagPort != "" {
		c.Port = flagPort
	}
}

// ListenHost returns the interface the HTTP server binds to; empty means all
// interfaces. Without a configured host, a server that requires no API key
// accepts only local clients.
func (c *Config) ListenHost() string {
	switch {
	case c.Host == "*":
		return ""
	case c.Host == "" && c.APIKey == "":
		return "127.0.0.1"
	}
	return c.Host
}

// ListenAddr returns the host:port the HTTP server binds to.
func (c *Config) ListenAddr() string {
	return net.JoinHostPort(c.ListenHost(), c.Port)
}

// Exposed reports whether the server accepts other machines' requests without
// an API key.
func (c *Config) Exposed() bool {
	if c.APIKey != "" {
		return false
	}
	host := c.ListenHost()
	ip := net.ParseIP(host)
	return host != "localhost" && (ip == nil || !ip.IsLoopback())
}

// envList splits a comma-separated variable, dropping empty items.
func envList(key string) []string {
	var out []string
	for v := range strings.SplitSeq(os.Getenv(key), ",") {
		if v = strings.TrimSpace(v); v != "" {
			out = append(out, v)
		}
	}
	return out
}

func envOrDefault(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}

// envDurationOrDefault parses a Go duration string (e.g. "10m", "30s") from the
// environment, falling back to the default on absence, parse error, or a
// negative value. Zero is kept, so callers decide what it means.
func envDurationOrDefault(key string, fallback time.Duration) time.Duration {
	if v := os.Getenv(key); v != "" {
		if d, err := time.ParseDuration(v); err == nil && d >= 0 {
			return d
		}
	}
	return fallback
}

// envPositiveDurationOrDefault is like envDurationOrDefault but also falls back
// on zero.
func envPositiveDurationOrDefault(key string, fallback time.Duration) time.Duration {
	if d := envDurationOrDefault(key, fallback); d > 0 {
		return d
	}
	return fallback
}
