package main

import (
	"context"
	"flag"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"

	"api-gateway/internal/config"
	"api-gateway/internal/gateway"
	"api-gateway/internal/health"
	"api-gateway/internal/redis"
	"api-gateway/internal/server"
)

var version = "dev"

func main() {
	configDir := flag.String("config", getEnv("GATEWAY_CONFIG_DIR", "/etc/gateway/config"), "configuration directory")
	doHealthcheck := flag.Bool("healthcheck", false, "run healthcheck against admin port and exit")
	flag.Parse()

	if *doHealthcheck {
		os.Exit(runHealthcheck(*configDir))
	}

	// Setup structured logging
	logLevel := getEnv("GATEWAY_LOG_LEVEL", "")
	setupLogger(logLevel)

	slog.Info("starting api-gateway", "version", version)

	// Load configuration
	store, err := config.Load(*configDir)
	if err != nil {
		slog.Error("failed to load configuration", "error", err)
		os.Exit(1)
	}
	cfg := store.Current()

	// Override log level from config if not set via env
	if logLevel == "" {
		setupLogger(cfg.Gateway.Logging.Level)
	}

	slog.Info("configuration loaded",
		"routes", len(cfg.Routes.Routes),
		"api_port", cfg.Gateway.Server.Port,
		"admin_port", cfg.Gateway.Server.AdminPort,
	)

	// Override Redis URL from environment if set
	if redisURL := os.Getenv("GATEWAY_REDIS_URL"); redisURL != "" {
		cfg.Gateway.Redis.URL = redisURL
	}

	// Initialize Redis (non-fatal: operate in degraded mode if unavailable)
	var redisClient *redis.Client
	redisClient, err = redis.NewClient(cfg.Gateway.Redis)
	if err != nil {
		slog.Warn("redis unavailable, operating in degraded mode (no rate limiting, no cache)",
			"error", err,
		)
	}

	// Initialize health checker
	checker := health.NewChecker()
	checker.Start(cfg.Routes.Routes)

	// Build the request handler tree
	handler, err := gateway.BuildHandler(cfg, redisClient, checker)
	if err != nil {
		slog.Error("failed to build handler", "error", err)
		os.Exit(1)
	}

	// Create and configure server
	metricsPath := cfg.Gateway.Metrics.Path
	if !cfg.Gateway.Metrics.Enabled {
		metricsPath = "" // Will still register but won't be announced
	}
	srv := server.New(&cfg.Gateway.Server, handler, metricsPath)

	// Context for graceful shutdown
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	// Handle SIGHUP for hot reload
	go func() {
		sigs := make(chan os.Signal, 1)
		signal.Notify(sigs, syscall.SIGHUP)
		for range sigs {
			slog.Info("received SIGHUP, reloading configuration")
			if err := store.Reload(); err != nil {
				slog.Error("config reload failed, keeping current config", "error", err)
				continue
			}

			newCfg := store.Current()

			// Update health checker with new targets
			checker.Update(newCfg.Routes.Routes)

			// Rebuild handler tree
			newHandler, err := gateway.BuildHandler(newCfg, redisClient, checker)
			if err != nil {
				slog.Error("handler rebuild failed, keeping current handler", "error", err)
				continue
			}

			// Atomic swap
			srv.SwapHandler(newHandler)
			slog.Info("configuration reloaded successfully",
				"routes", len(newCfg.Routes.Routes),
			)
		}
	}()

	// Handle SIGINT/SIGTERM for graceful shutdown
	go func() {
		sigs := make(chan os.Signal, 1)
		signal.Notify(sigs, syscall.SIGINT, syscall.SIGTERM)
		sig := <-sigs
		slog.Info("received shutdown signal", "signal", sig)
		cancel()
	}()

	// Start serving
	if err := srv.Run(ctx); err != nil {
		slog.Error("server error", "error", err)
		os.Exit(1)
	}

	// Cleanup
	checker.Stop()
	if redisClient != nil {
		redisClient.Close()
	}
	slog.Info("api-gateway stopped")
}

// runHealthcheck makes an HTTP request to the admin health endpoint.
// Used by Docker HEALTHCHECK.
func runHealthcheck(configDir string) int {
	// Try to read config to get admin port
	store, err := config.Load(configDir)
	if err != nil {
		// Default to port 9090
		return doHealthcheck(9090)
	}
	return doHealthcheck(store.Current().Gateway.Server.AdminPort)
}

func doHealthcheck(port int) int {
	resp, err := http.Get(fmt.Sprintf("http://localhost:%d/health", port))
	if err != nil {
		fmt.Fprintf(os.Stderr, "healthcheck failed: %v\n", err)
		return 1
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusOK {
		return 0
	}
	fmt.Fprintf(os.Stderr, "healthcheck failed: status %d\n", resp.StatusCode)
	return 1
}

func getEnv(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}

func setupLogger(level string) {
	var logLevel slog.Level
	switch strings.ToLower(level) {
	case "debug":
		logLevel = slog.LevelDebug
	case "warn", "warning":
		logLevel = slog.LevelWarn
	case "error":
		logLevel = slog.LevelError
	default:
		logLevel = slog.LevelInfo
	}

	handler := slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{
		Level: logLevel,
	})
	slog.SetDefault(slog.New(handler))
}
