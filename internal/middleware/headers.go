package middleware

import (
	"net/http"
	"strconv"
	"strings"
	"time"

	"api-gateway/internal/config"
)

// Headers returns middleware that modifies request and response headers
// according to the provided rules.
func Headers(cfg *config.HeadersConfig) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			start := time.Now()

			// Modify request headers before forwarding
			applyRequestHeaders(r, cfg.Request)

			// Wrap response writer for response header modification
			wrapped := &headerWriter{
				ResponseWriter: w,
				rules:          cfg.Response,
				start:          start,
			}

			next.ServeHTTP(wrapped, r)
		})
	}
}

func applyRequestHeaders(r *http.Request, rules config.HeaderRules) {
	for k, v := range rules.Add {
		r.Header.Add(k, v)
	}
	for k, v := range rules.Set {
		r.Header.Set(k, v)
	}
	for _, k := range rules.Remove {
		r.Header.Del(k)
	}
}

// headerWriter intercepts WriteHeader to modify response headers.
type headerWriter struct {
	http.ResponseWriter
	rules       config.HeaderRules
	start       time.Time
	wroteHeader bool
}

func (hw *headerWriter) WriteHeader(code int) {
	if !hw.wroteHeader {
		hw.applyResponseHeaders()
		hw.wroteHeader = true
	}
	hw.ResponseWriter.WriteHeader(code)
}

func (hw *headerWriter) Write(b []byte) (int, error) {
	if !hw.wroteHeader {
		hw.applyResponseHeaders()
		hw.wroteHeader = true
	}
	return hw.ResponseWriter.Write(b)
}

func (hw *headerWriter) Unwrap() http.ResponseWriter {
	return hw.ResponseWriter
}

func (hw *headerWriter) applyResponseHeaders() {
	h := hw.ResponseWriter.Header()
	for k, v := range hw.rules.Add {
		h.Add(k, hw.resolveVariable(v))
	}
	for k, v := range hw.rules.Set {
		h.Set(k, hw.resolveVariable(v))
	}
	for _, k := range hw.rules.Remove {
		h.Del(k)
	}
}

// resolveVariable replaces special variables in header values.
// Supported: $duration — request duration in milliseconds.
func (hw *headerWriter) resolveVariable(v string) string {
	if strings.Contains(v, "$duration") {
		ms := time.Since(hw.start).Milliseconds()
		return strings.ReplaceAll(v, "$duration", strconv.FormatInt(ms, 10)+"ms")
	}
	return v
}
