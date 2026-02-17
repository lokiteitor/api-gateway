package proxy

import (
	"context"
	"crypto/tls"
	"log/slog"
	"net"
	"net/http"
	"net/http/httputil"
	"time"
)

type targetContextKey struct{}

// Handler is an HTTP handler that proxies requests to backend targets
// selected by the load balancer.
type Handler struct {
	balancer  *Balancer
	proxy     *httputil.ReverseProxy
	transport *http.Transport
}

// NewHandler creates a proxy handler for an upstream.
// One ReverseProxy instance is shared across all requests to this upstream.
func NewHandler(balancer *Balancer) *Handler {
	transport := &http.Transport{
		DialContext: (&net.Dialer{
			Timeout:   10 * time.Second,
			KeepAlive: 30 * time.Second,
		}).DialContext,
		MaxIdleConns:        1000,
		MaxIdleConnsPerHost: 100,
		MaxConnsPerHost:     250,
		IdleConnTimeout:     90 * time.Second,
		TLSHandshakeTimeout: 10 * time.Second,
		TLSClientConfig:     &tls.Config{MinVersion: tls.VersionTLS12},
		DisableCompression:  true,
		ForceAttemptHTTP2:   true,
		WriteBufferSize:     64 * 1024,
		ReadBufferSize:      64 * 1024,
	}

	h := &Handler{
		balancer:  balancer,
		transport: transport,
	}

	h.proxy = &httputil.ReverseProxy{
		Director:     h.director,
		Transport:    transport,
		ErrorHandler: h.errorHandler,
	}

	return h
}

// ServeHTTP selects a backend target and proxies the request.
func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	target := h.balancer.Next()
	if target == nil {
		slog.Error("no healthy targets available",
			"path", r.URL.Path,
		)
		http.Error(w, `{"error":"service unavailable"}`, http.StatusServiceUnavailable)
		return
	}

	// Pass selected target to director via context
	ctx := context.WithValue(r.Context(), targetContextKey{}, target)
	h.proxy.ServeHTTP(w, r.WithContext(ctx))
}

// director modifies the outgoing request to point to the selected target.
func (h *Handler) director(req *http.Request) {
	target := req.Context().Value(targetContextKey{}).(*Target)

	req.URL.Scheme = target.Scheme
	req.URL.Host = target.Address

	// Preserve the Host header from the original request
	if req.Header.Get("X-Forwarded-Host") == "" {
		req.Header.Set("X-Forwarded-Host", req.Host)
	}
	if req.Header.Get("X-Forwarded-Proto") == "" {
		req.Header.Set("X-Forwarded-Proto", "http")
		if req.TLS != nil {
			req.Header.Set("X-Forwarded-Proto", "https")
		}
	}

	// Set X-Forwarded-For if not already set by upstream proxy
	if req.Header.Get("X-Forwarded-For") == "" {
		if clientIP, _, err := net.SplitHostPort(req.RemoteAddr); err == nil {
			req.Header.Set("X-Forwarded-For", clientIP)
		}
	}

	// Ensure User-Agent is set (prevents Go from adding default)
	if _, ok := req.Header["User-Agent"]; !ok {
		req.Header.Set("User-Agent", "")
	}
}

func (h *Handler) errorHandler(w http.ResponseWriter, r *http.Request, err error) {
	slog.Error("proxy error",
		"error", err,
		"method", r.Method,
		"path", r.URL.Path,
		"target", r.URL.Host,
	)
	http.Error(w, `{"error":"bad gateway"}`, http.StatusBadGateway)
}
