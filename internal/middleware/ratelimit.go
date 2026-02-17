package middleware

import (
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"api-gateway/internal/config"
	"api-gateway/internal/redis"

	"github.com/golang-jwt/jwt/v5"
)

// RateLimitRejectedTotal is exported for the metrics package to track.
var RateLimitRejectedTotal func()

// RateLimit returns middleware that enforces request rate limits using Redis.
// Fail-open: if Redis is unavailable, requests are allowed through.
func RateLimit(store *redis.RateLimitStore, cfg *config.RateLimitConfig, routeName string) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			clientID := extractClientID(r, cfg.KeyBy)
			key := fmt.Sprintf("rl:%s:%s", routeName, clientID)

			result, err := store.Allow(
				r.Context(),
				key,
				int64(cfg.Requests),
				cfg.Window.Duration,
			)
			if err != nil {
				// Fail-open: allow request if Redis is unavailable
				slog.Warn("rate limiter unavailable, fail-open",
					"error", err,
					"route", routeName,
					"client", clientID,
				)
				next.ServeHTTP(w, r)
				return
			}

			// Set rate limit headers
			w.Header().Set("X-RateLimit-Limit", strconv.Itoa(cfg.Requests))
			w.Header().Set("X-RateLimit-Remaining", strconv.FormatInt(result.Remaining, 10))
			w.Header().Set("X-RateLimit-Reset", strconv.FormatInt(result.ResetAt.Unix(), 10))

			if !result.Allowed {
				retryAfter := time.Until(result.ResetAt).Seconds()
				if retryAfter < 1 {
					retryAfter = 1
				}
				w.Header().Set("Retry-After", strconv.Itoa(int(retryAfter)))
				http.Error(w, `{"error":"rate limit exceeded"}`, http.StatusTooManyRequests)

				if RateLimitRejectedTotal != nil {
					RateLimitRejectedTotal()
				}
				return
			}

			next.ServeHTTP(w, r)
		})
	}
}

// extractClientID determines the client identifier for rate limiting.
// Priority: JWT claim > X-Forwarded-For > RemoteAddr.
func extractClientID(r *http.Request, keyBy string) string {
	// Try JWT claim
	if strings.HasPrefix(keyBy, "jwt:") {
		claimName := keyBy[4:]
		if tokenStr := extractBearerToken(r); tokenStr != "" {
			// Parse without validation — JWT middleware already validated
			parser := jwt.NewParser(jwt.WithoutClaimsValidation())
			token, _, err := parser.ParseUnverified(tokenStr, jwt.MapClaims{})
			if err == nil {
				if claims, ok := token.Claims.(jwt.MapClaims); ok {
					if val, exists := claims[claimName]; exists {
						return fmt.Sprintf("%v", val)
					}
				}
			}
		}
	}

	// Try X-Forwarded-For
	if xff := r.Header.Get("X-Forwarded-For"); xff != "" {
		if idx := strings.Index(xff, ","); idx != -1 {
			return strings.TrimSpace(xff[:idx])
		}
		return strings.TrimSpace(xff)
	}

	// Fall back to remote address
	addr := r.RemoteAddr
	if idx := strings.LastIndex(addr, ":"); idx != -1 {
		return addr[:idx]
	}
	return addr
}

func extractBearerToken(r *http.Request) string {
	auth := r.Header.Get("Authorization")
	if len(auth) > 7 && strings.EqualFold(auth[:7], "bearer ") {
		return auth[7:]
	}
	return ""
}
