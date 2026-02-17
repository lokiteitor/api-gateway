package middleware

import (
	"bytes"
	"crypto/sha256"
	"fmt"
	"log/slog"
	"net/http"
	"sort"
	"strings"

	"api-gateway/internal/config"
	"api-gateway/internal/redis"
)

const maxCacheBodySize = 1 << 20 // 1MB

// Cache returns middleware that caches HTTP responses in Redis.
// Only caches GET requests (or configured methods) with cacheable status codes.
// Fail-open: if Redis is unavailable, requests pass through without caching.
func Cache(store *redis.CacheStore, cfg *config.CacheConfig) func(http.Handler) http.Handler {
	methods := make(map[string]struct{}, len(cfg.Methods))
	for _, m := range cfg.Methods {
		methods[strings.ToUpper(m)] = struct{}{}
	}

	statusCodes := make(map[int]struct{}, len(cfg.StatusCodes))
	for _, code := range cfg.StatusCodes {
		statusCodes[code] = struct{}{}
	}

	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			// Only cache configured methods
			if _, ok := methods[r.Method]; !ok {
				next.ServeHTTP(w, r)
				return
			}

			key := buildCacheKey(r, cfg.VaryHeaders)

			// Try cache hit
			cached, err := store.Get(r.Context(), key)
			if err != nil {
				slog.Warn("cache get error, bypassing", "error", err)
			}
			if cached != nil {
				// Cache HIT
				w.Header().Set("X-Cache", "HIT")
				for k, vals := range cached.Header {
					for _, v := range vals {
						w.Header().Add(k, v)
					}
				}
				w.WriteHeader(cached.StatusCode)
				w.Write(cached.Body)
				return
			}

			// Cache MISS — proxy and record response
			rec := &cacheRecorder{
				ResponseWriter: w,
				body:           &bytes.Buffer{},
				header:         make(http.Header),
				status:         http.StatusOK,
			}
			w.Header().Set("X-Cache", "MISS")

			next.ServeHTTP(rec, r)

			// Store in cache if status is cacheable and body fits
			if _, cacheable := statusCodes[rec.status]; cacheable && rec.body.Len() <= maxCacheBodySize {
				resp := &redis.CachedResponse{
					StatusCode: rec.status,
					Header:     rec.capturedHeader,
					Body:       rec.body.Bytes(),
				}
				if err := store.Set(r.Context(), key, resp, cfg.TTL.Duration); err != nil {
					slog.Warn("cache set error", "error", err)
				}
			}
		})
	}
}

// buildCacheKey creates a deterministic cache key from the request.
func buildCacheKey(r *http.Request, varyHeaders []string) string {
	h := sha256.New()
	h.Write([]byte(r.Method))
	h.Write([]byte(r.URL.Path))
	h.Write([]byte(r.URL.RawQuery))

	// Include vary headers in the key
	if len(varyHeaders) > 0 {
		sorted := make([]string, len(varyHeaders))
		copy(sorted, varyHeaders)
		sort.Strings(sorted)
		for _, header := range sorted {
			h.Write([]byte(header))
			h.Write([]byte(r.Header.Get(header)))
		}
	}

	return fmt.Sprintf("cache:%x", h.Sum(nil))
}

// cacheRecorder captures the response for caching while simultaneously
// writing to the underlying ResponseWriter.
type cacheRecorder struct {
	http.ResponseWriter
	body           *bytes.Buffer
	header         http.Header
	capturedHeader http.Header
	status         int
	wroteHeader    bool
}

func (cr *cacheRecorder) WriteHeader(code int) {
	if !cr.wroteHeader {
		cr.status = code
		cr.wroteHeader = true
		// Capture a snapshot of headers at write time
		cr.capturedHeader = cr.ResponseWriter.Header().Clone()
	}
	cr.ResponseWriter.WriteHeader(code)
}

func (cr *cacheRecorder) Write(b []byte) (int, error) {
	if !cr.wroteHeader {
		cr.WriteHeader(http.StatusOK)
	}
	// Only buffer up to max size
	if cr.body.Len()+len(b) <= maxCacheBodySize {
		cr.body.Write(b)
	}
	return cr.ResponseWriter.Write(b)
}

func (cr *cacheRecorder) Unwrap() http.ResponseWriter {
	return cr.ResponseWriter
}
