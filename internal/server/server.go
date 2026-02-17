package server

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"sync/atomic"
	"time"

	"api-gateway/internal/config"

	"github.com/prometheus/client_golang/prometheus/promhttp"
)

// Server manages the API and admin HTTP servers.
type Server struct {
	cfg     *config.ServerConfig
	handler atomic.Pointer[http.Handler]
	api     *http.Server
	admin   *http.Server
}

// New creates a Server with the given configuration and initial handler.
func New(cfg *config.ServerConfig, handler http.Handler, metricsPath string) *Server {
	s := &Server{cfg: cfg}
	s.handler.Store(&handler)

	s.api = &http.Server{
		Addr:              fmt.Sprintf("%s:%d", cfg.Host, cfg.Port),
		Handler:           s,
		ReadHeaderTimeout: cfg.ReadHeaderTimeout.Duration,
		ReadTimeout:       cfg.ReadTimeout.Duration,
		WriteTimeout:      cfg.WriteTimeout.Duration,
		IdleTimeout:       cfg.IdleTimeout.Duration,
		MaxHeaderBytes:    cfg.MaxHeaderBytes,
	}

	// Admin server for metrics and health
	adminMux := http.NewServeMux()
	adminMux.Handle(metricsPath, promhttp.Handler())
	adminMux.HandleFunc("/health", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		w.Write([]byte(`{"status":"ok"}`))
	})

	s.admin = &http.Server{
		Addr:              fmt.Sprintf("%s:%d", cfg.Host, cfg.AdminPort),
		Handler:           adminMux,
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       10 * time.Second,
		WriteTimeout:      10 * time.Second,
		IdleTimeout:       60 * time.Second,
	}

	return s
}

// ServeHTTP delegates to the current handler (supports atomic swap on reload).
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	h := s.handler.Load()
	(*h).ServeHTTP(w, r)
}

// SwapHandler atomically replaces the current request handler.
// In-flight requests continue with the old handler; new requests use the new one.
func (s *Server) SwapHandler(handler http.Handler) {
	s.handler.Store(&handler)
}

// Run starts both the API and admin servers and blocks until ctx is cancelled.
// Performs graceful shutdown when context is done.
func (s *Server) Run(ctx context.Context) error {
	errCh := make(chan error, 2)

	// Start admin server
	go func() {
		slog.Info("admin server starting", "addr", s.admin.Addr)
		if err := s.admin.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			errCh <- fmt.Errorf("admin server: %w", err)
		}
	}()

	// Start API server
	go func() {
		slog.Info("api server starting", "addr", s.api.Addr)
		if err := s.api.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			errCh <- fmt.Errorf("api server: %w", err)
		}
	}()

	// Wait for shutdown signal or server error
	select {
	case err := <-errCh:
		return err
	case <-ctx.Done():
	}

	// Graceful shutdown
	slog.Info("initiating graceful shutdown", "timeout", s.cfg.GracefulShutdownTimeout.Duration)
	shutdownCtx, cancel := context.WithTimeout(context.Background(), s.cfg.GracefulShutdownTimeout.Duration)
	defer cancel()

	// Shutdown both servers
	apiErr := s.api.Shutdown(shutdownCtx)
	adminErr := s.admin.Shutdown(shutdownCtx)

	if apiErr != nil {
		return fmt.Errorf("api server shutdown: %w", apiErr)
	}
	if adminErr != nil {
		return fmt.Errorf("admin server shutdown: %w", adminErr)
	}

	slog.Info("servers stopped gracefully")
	return nil
}
