package middleware

import (
	"net/http"
	"strconv"
	"strings"

	"api-gateway/internal/config"
)

// CORS returns middleware that handles Cross-Origin Resource Sharing.
// Handles preflight OPTIONS requests and sets appropriate response headers.
func CORS(cfg *config.CORSConfig) func(http.Handler) http.Handler {
	allowedOrigins := make(map[string]struct{}, len(cfg.AllowedOrigins))
	allowAll := false
	for _, o := range cfg.AllowedOrigins {
		if o == "*" {
			allowAll = true
		}
		allowedOrigins[o] = struct{}{}
	}

	methods := strings.Join(cfg.AllowedMethods, ", ")
	headers := strings.Join(cfg.AllowedHeaders, ", ")
	maxAge := strconv.Itoa(cfg.MaxAge)

	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			origin := r.Header.Get("Origin")
			if origin == "" {
				next.ServeHTTP(w, r)
				return
			}

			_, originAllowed := allowedOrigins[origin]
			if !allowAll && !originAllowed {
				next.ServeHTTP(w, r)
				return
			}

			respOrigin := origin
			if allowAll {
				respOrigin = "*"
			}

			w.Header().Set("Access-Control-Allow-Origin", respOrigin)
			w.Header().Set("Vary", "Origin")

			// Preflight request
			if r.Method == http.MethodOptions {
				w.Header().Set("Access-Control-Allow-Methods", methods)
				w.Header().Set("Access-Control-Allow-Headers", headers)
				if cfg.MaxAge > 0 {
					w.Header().Set("Access-Control-Max-Age", maxAge)
				}
				w.WriteHeader(http.StatusNoContent)
				return
			}

			next.ServeHTTP(w, r)
		})
	}
}
