package middleware

import (
	"net/http"
	"strings"
)

// Rewriter returns middleware that transforms the request URL path.
// It strips a prefix and/or adds a new prefix before forwarding.
// Example: stripPrefix="/api", addPrefix="/v2" transforms /api/users → /v2/users.
func Rewriter(stripPrefix, addPrefix string) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			path := r.URL.Path

			if stripPrefix != "" {
				path = strings.TrimPrefix(path, stripPrefix)
				if path == "" {
					path = "/"
				}
			}

			if addPrefix != "" {
				path = addPrefix + path
			}

			// Normalize double slashes
			for strings.Contains(path, "//") {
				path = strings.ReplaceAll(path, "//", "/")
			}

			r.URL.Path = path
			if r.URL.RawPath != "" {
				raw := r.URL.RawPath
				if stripPrefix != "" {
					raw = strings.TrimPrefix(raw, stripPrefix)
					if raw == "" {
						raw = "/"
					}
				}
				if addPrefix != "" {
					raw = addPrefix + raw
				}
				r.URL.RawPath = raw
			}

			next.ServeHTTP(w, r)
		})
	}
}
