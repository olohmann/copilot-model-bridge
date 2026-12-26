package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/olohmann/copilot-model-bridge/internal/admin"
	"github.com/olohmann/copilot-model-bridge/internal/config"
	"github.com/olohmann/copilot-model-bridge/internal/copilot"
	"github.com/olohmann/copilot-model-bridge/internal/observe"
	"github.com/olohmann/copilot-model-bridge/internal/server"
)

// version is set at build time via ldflags:
//
//	go build -ldflags "-X main.version=1.2.3"
var version = "dev"

// overrideUpstream is set only in binaries built with the integration tag,
// which point the client at a fake Copilot API.
var overrideUpstream func(*copilot.Options)

func main() {
	// Captured first: the parent may already be gone once startup finishes.
	parentPID := os.Getppid()
	// Handle --version and --healthcheck before flag parsing (exit immediately).
	if len(os.Args) > 1 && os.Args[1] == "--version" {
		fmt.Println(version)
		os.Exit(0)
	}
	if len(os.Args) > 1 && os.Args[1] == "--healthcheck" {
		cfg := config.Load()
		if !probeHealth(healthURL(cfg.ListenHost(), cfg.Port), 3*time.Second) {
			os.Exit(1)
		}
		os.Exit(0)
	}

	// Parse CLI flags.
	var flagHost, flagPort, flagDefaultModel string
	flag.StringVar(&flagHost, "host", "", "HTTP listen host, * for all interfaces; defaults to 127.0.0.1, or to all interfaces when API_KEY is set (overrides HOST env var)")
	flag.StringVar(&flagPort, "port", "", "HTTP listen port (overrides PORT env var)")
	flag.StringVar(&flagDefaultModel, "default-model", "", "Model used when a request omits one (overrides DEFAULT_MODEL env var)")
	flag.Parse()

	cfg := config.Load()
	cfg.ApplyFlags(flagHost, flagPort, flagDefaultModel)

	logLevel := slog.LevelInfo
	switch cfg.LogLevel {
	case "debug":
		logLevel = slog.LevelDebug
	case "warn":
		logLevel = slog.LevelWarn
	case "error":
		logLevel = slog.LevelError
	}
	logger := slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: logLevel}))
	logger.Info("copilot-model-bridge", "version", version)
	startedAt := time.Now()

	adminEnabled := cfg.AdminAddr != "" || cfg.AdminToken != ""
	if adminEnabled {
		if cfg.AdminAddr == "" || cfg.AdminToken == "" {
			logger.Error("ADMIN_ADDR and ADMIN_TOKEN must be set together")
			os.Exit(1)
		}
		if err := admin.ValidateAddr(cfg.AdminAddr); err != nil {
			logger.Error("invalid admin address", "error", err)
			os.Exit(1)
		}
	}

	// Bind listeners before starting the Copilot runtime so a busy port fails
	// fast, with a dedicated exit code supervisors can surface.
	listener := listenOrExit(cfg.ListenAddr(), logger)
	if cfg.Exposed() {
		logger.Warn("listening beyond this machine without an API key: anyone who can reach the server can use your Copilot account; set API_KEY",
			"addr", listener.Addr().String())
	}
	var adminListener net.Listener
	if adminEnabled {
		adminListener = listenOrExit(cfg.AdminAddr, logger)
	}

	clientOpts := copilot.Options{
		GitHubToken:  cfg.GitHubToken,
		DefaultModel: cfg.DefaultModel,
		Version:      version,
		Logger:       logger,
	}
	if overrideUpstream != nil {
		overrideUpstream(&clientOpts)
	}
	client := copilot.NewClient(clientOpts)
	if err := client.Start(context.Background()); err != nil {
		logger.Error("failed to start Copilot client", "error", err)
		os.Exit(1)
	}
	defer client.Stop()

	recorder := observe.NewRecorder(0)
	srv := &http.Server{
		Handler:     server.Handler(client, cfg, version, recorder, logger),
		ReadTimeout: 30 * time.Second,
		// Streams stay open for the whole completion budget (the agent APIs
		// have the longer one); the margin leaves room to deliver a timeout
		// error before the connection closes.
		WriteTimeout: max(cfg.CompletionTimeout, cfg.AgentCompletionTimeout) + time.Minute,
		IdleTimeout:  120 * time.Second,
	}

	// Start server
	go func() {
		logger.Info("server starting", "addr", listener.Addr().String(), "auth_enabled", cfg.APIKey != "")
		if err := srv.Serve(listener); err != nil && err != http.ErrServerClosed {
			logger.Error("server error", "error", err)
			os.Exit(1)
		}
	}()

	var adminSrv *http.Server
	if adminEnabled {
		healthCtx, stopHealth := context.WithCancel(context.Background())
		defer stopHealth()
		client.StartHealthMonitor(healthCtx, time.Minute)
		adminSrv = &http.Server{
			Handler: admin.Handler(cfg.AdminToken, admin.Deps{
				Version: version, ListenAddr: listener.Addr().String(), StartedAt: startedAt,
				Recorder: recorder, Health: client.Health, Catalog: client, Logger: logger,
			}),
			ReadHeaderTimeout: 10 * time.Second,
			IdleTimeout:       120 * time.Second,
		}
		go func() {
			logger.Info("admin API starting", "addr", adminListener.Addr().String())
			if err := adminSrv.Serve(adminListener); err != nil && err != http.ErrServerClosed {
				logger.Error("admin server error", "error", err)
			}
		}()
	}

	// Graceful shutdown
	quit := make(chan os.Signal, 1)
	signal.Notify(quit, syscall.SIGINT, syscall.SIGTERM)
	if cfg.ExitWithParent {
		go watchParent(parentPID, quit, logger)
	}
	sig := <-quit
	logger.Info("shutting down", "signal", sig.String())

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	if adminSrv != nil {
		// Event streams never end on their own; close rather than drain.
		_ = adminSrv.Close()
	}
	if err := srv.Shutdown(ctx); err != nil {
		logger.Error("server shutdown error", "error", err)
	}

	logger.Info("server stopped")
}

// exitPortInUse is the exit code used when a listen address is already taken.
const exitPortInUse = 3

func listenOrExit(addr string, logger *slog.Logger) net.Listener {
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		if errors.Is(err, syscall.EADDRINUSE) {
			logger.Error("address already in use", "addr", addr)
			os.Exit(exitPortInUse)
		}
		logger.Error("failed to listen", "addr", addr, "error", err)
		os.Exit(1)
	}
	return ln
}

// watchParent requests shutdown once the original parent process is gone
// (the process is then re-parented, changing its parent PID).
func watchParent(ppid int, quit chan<- os.Signal, logger *slog.Logger) {
	ticker := time.NewTicker(2 * time.Second)
	defer ticker.Stop()
	for {
		// Re-parenting to launchd (PID 1) also means the supervisor is gone.
		if current := os.Getppid(); current != ppid || current == 1 {
			logger.Warn("parent process exited; shutting down", "parent_pid", ppid)
			quit <- syscall.SIGTERM
			return
		}
		<-ticker.C
	}
}
