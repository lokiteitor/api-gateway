package middleware

import (
	"context"
	"crypto/ecdsa"
	"crypto/rsa"
	"crypto/x509"
	"encoding/pem"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"strings"

	"api-gateway/internal/config"

	"github.com/golang-jwt/jwt/v5"
)

type jwtClaimsKey struct{}

// GetJWTClaims extracts validated JWT claims from the request context.
func GetJWTClaims(ctx context.Context) jwt.MapClaims {
	if claims, ok := ctx.Value(jwtClaimsKey{}).(jwt.MapClaims); ok {
		return claims
	}
	return nil
}

// JWT returns middleware that validates JWT tokens from the Authorization header.
// Supports HS256, HS384, HS512 (symmetric) and RS256, RS384, RS512, ES256, ES384, ES512 (asymmetric).
func JWT(cfg *config.JWTConfig) (func(http.Handler) http.Handler, error) {
	keyFunc, err := buildKeyFunc(cfg)
	if err != nil {
		return nil, fmt.Errorf("building JWT key func: %w", err)
	}

	parserOpts := []jwt.ParserOption{
		jwt.WithValidMethods([]string{cfg.Algorithm}),
	}
	if iss, ok := cfg.RequiredClaims["iss"]; ok {
		parserOpts = append(parserOpts, jwt.WithIssuer(iss))
	}

	parser := jwt.NewParser(parserOpts...)

	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			tokenStr := extractBearerToken(r)
			if tokenStr == "" {
				http.Error(w, `{"error":"missing authorization token"}`, http.StatusUnauthorized)
				return
			}

			token, err := parser.Parse(tokenStr, keyFunc)
			if err != nil {
				slog.Debug("jwt validation failed", "error", err)
				http.Error(w, `{"error":"invalid or expired token"}`, http.StatusUnauthorized)
				return
			}

			claims, ok := token.Claims.(jwt.MapClaims)
			if !ok || !token.Valid {
				http.Error(w, `{"error":"invalid token claims"}`, http.StatusUnauthorized)
				return
			}

			// Verify additional required claims
			for key, expected := range cfg.RequiredClaims {
				if key == "iss" {
					continue // Already handled by parser option
				}
				val, exists := claims[key]
				if !exists {
					http.Error(w, fmt.Sprintf(`{"error":"missing required claim: %s"}`, key), http.StatusForbidden)
					return
				}
				if fmt.Sprintf("%v", val) != expected {
					http.Error(w, fmt.Sprintf(`{"error":"invalid claim value: %s"}`, key), http.StatusForbidden)
					return
				}
			}

			ctx := context.WithValue(r.Context(), jwtClaimsKey{}, claims)
			next.ServeHTTP(w, r.WithContext(ctx))
		})
	}, nil
}

func buildKeyFunc(cfg *config.JWTConfig) (jwt.Keyfunc, error) {
	alg := strings.ToUpper(cfg.Algorithm)

	switch {
	case strings.HasPrefix(alg, "HS"):
		data, err := os.ReadFile(cfg.SecretFile)
		if err != nil {
			return nil, fmt.Errorf("reading secret file: %w", err)
		}
		secret := []byte(strings.TrimSpace(string(data)))
		return func(token *jwt.Token) (any, error) {
			return secret, nil
		}, nil

	case strings.HasPrefix(alg, "RS"):
		data, err := os.ReadFile(cfg.PublicKeyFile)
		if err != nil {
			return nil, fmt.Errorf("reading public key file: %w", err)
		}
		key, err := parseRSAPublicKey(data)
		if err != nil {
			return nil, err
		}
		return func(token *jwt.Token) (any, error) {
			return key, nil
		}, nil

	case strings.HasPrefix(alg, "ES"):
		data, err := os.ReadFile(cfg.PublicKeyFile)
		if err != nil {
			return nil, fmt.Errorf("reading public key file: %w", err)
		}
		key, err := parseECDSAPublicKey(data)
		if err != nil {
			return nil, err
		}
		return func(token *jwt.Token) (any, error) {
			return key, nil
		}, nil

	default:
		return nil, fmt.Errorf("unsupported algorithm: %s", cfg.Algorithm)
	}
}

func parseRSAPublicKey(data []byte) (*rsa.PublicKey, error) {
	block, _ := pem.Decode(data)
	if block == nil {
		return nil, fmt.Errorf("failed to decode PEM block")
	}
	pub, err := x509.ParsePKIXPublicKey(block.Bytes)
	if err != nil {
		return nil, fmt.Errorf("parsing RSA public key: %w", err)
	}
	rsaKey, ok := pub.(*rsa.PublicKey)
	if !ok {
		return nil, fmt.Errorf("key is not RSA public key")
	}
	return rsaKey, nil
}

func parseECDSAPublicKey(data []byte) (*ecdsa.PublicKey, error) {
	block, _ := pem.Decode(data)
	if block == nil {
		return nil, fmt.Errorf("failed to decode PEM block")
	}
	pub, err := x509.ParsePKIXPublicKey(block.Bytes)
	if err != nil {
		return nil, fmt.Errorf("parsing ECDSA public key: %w", err)
	}
	ecKey, ok := pub.(*ecdsa.PublicKey)
	if !ok {
		return nil, fmt.Errorf("key is not ECDSA public key")
	}
	return ecKey, nil
}
