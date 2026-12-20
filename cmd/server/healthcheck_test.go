package main

import (
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"syscall"
	"testing"
	"time"
)

func TestHealthURL(t *testing.T) {
	for _, c := range []struct{ host, port, want string }{
		{"", "8080", "http://127.0.0.1:8080/healthz"},
		{"0.0.0.0", "11434", "http://127.0.0.1:11434/healthz"},
		{"::", "8080", "http://127.0.0.1:8080/healthz"},
		{"127.0.0.1", "9090", "http://127.0.0.1:9090/healthz"},
		{"::1", "9090", "http://[::1]:9090/healthz"},
	} {
		if got := healthURL(c.host, c.port); got != c.want {
			t.Errorf("healthURL(%q,%q) = %q, want %q", c.host, c.port, got, c.want)
		}
	}
}

func TestProbeHealth(t *testing.T) {
	status := http.StatusOK
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/slow" {
			time.Sleep(200 * time.Millisecond)
		}
		w.WriteHeader(status)
	}))
	defer srv.Close()

	if !probeHealth(srv.URL+"/healthz", time.Second) {
		t.Error("2xx response must be healthy")
	}
	status = http.StatusServiceUnavailable
	if probeHealth(srv.URL+"/healthz", time.Second) {
		t.Error("5xx response must be unhealthy")
	}
	status = http.StatusOK
	if probeHealth(srv.URL+"/slow", 50*time.Millisecond) {
		t.Error("timeout must be unhealthy")
	}
	closed := srv.URL
	srv.Close()
	if probeHealth(closed+"/healthz", time.Second) {
		t.Error("unreachable server must be unhealthy")
	}
}

func TestWatchParentSignalsWhenReparented(t *testing.T) {
	quit := make(chan os.Signal, 1)
	go watchParent(-1, quit, slog.New(slog.NewTextHandler(io.Discard, nil)))
	select {
	case sig := <-quit:
		if sig != syscall.SIGTERM {
			t.Fatalf("signal = %v, want SIGTERM", sig)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("watchParent did not request shutdown after the parent changed")
	}
}
