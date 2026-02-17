package gateway

import (
	"fmt"
	"log/slog"
	"net/http"

	"api-gateway/internal/config"
	"api-gateway/internal/health"
	"api-gateway/internal/middleware"
	"api-gateway/internal/proxy"
	"api-gateway/internal/redis"
	"api-gateway/internal/router"
)

// BuildHandler assembles the complete HTTP handler tree from configuration.
// Creates the router, registers all routes with their middleware chains,
// and wraps everything with global middlewares.
func BuildHandler(cfg *config.Config, redisClient *redis.Client, checker *health.Checker) (http.Handler, error) {
	rt := router.New()

	var rlStore *redis.RateLimitStore
	var cacheStore *redis.CacheStore
	if redisClient != nil {
		rlStore = redis.NewRateLimitStore(redisClient)
		cacheStore = redis.NewCacheStore(redisClient)
	}

	for _, route := range cfg.Routes.Routes {
		handler, err := buildRouteHandler(route, rlStore, cacheStore, checker)
		if err != nil {
			return nil, fmt.Errorf("building route %q: %w", route.Name, err)
		}

		for _, path := range route.Paths {
			rt.Handle(route.Host, path, route.Methods, handler, route.Name)
			slog.Debug("registered route",
				"name", route.Name,
				"path", path,
				"methods", route.Methods,
				"targets", len(route.Upstream.Targets),
			)
		}
	}

	// Wrap router with global middlewares (outermost → innermost)
	var handler http.Handler = rt
	handler = middleware.Metrics()(handler)
	handler = middleware.Logger()(handler)
	handler = middleware.RequestID()(handler)
	handler = middleware.Recovery()(handler)

	return handler, nil
}

// buildRouteHandler creates the middleware chain + proxy handler for a single route.
// Middlewares are applied inside-out: the proxy is the innermost handler,
// and each middleware wraps around it.
func buildRouteHandler(
	route config.RouteConfig,
	rlStore *redis.RateLimitStore,
	cacheStore *redis.CacheStore,
	checker *health.Checker,
) (http.Handler, error) {
	// Terminal handler: reverse proxy with load balancing
	balancer := proxy.NewBalancer(route.Upstream.Targets, checker)
	var handler http.Handler = proxy.NewHandler(balancer)

	mw := route.Middlewares

	// Cache (closest to backend)
	if mw.Cache != nil && mw.Cache.Enabled && cacheStore != nil {
		handler = middleware.Cache(cacheStore, mw.Cache)(handler)
	}

	// Request rewriting
	if route.StripPrefix != "" || route.AddPrefix != "" {
		handler = middleware.Rewriter(route.StripPrefix, route.AddPrefix)(handler)
	}

	// Response/request header modification
	if mw.Headers != nil {
		handler = middleware.Headers(mw.Headers)(handler)
	}

	// JWT validation
	if mw.JWT != nil {
		jwtMw, err := middleware.JWT(mw.JWT)
		if err != nil {
			return nil, fmt.Errorf("jwt middleware: %w", err)
		}
		handler = jwtMw(handler)
	}

	// Rate limiting
	if mw.RateLimit != nil && rlStore != nil {
		handler = middleware.RateLimit(rlStore, mw.RateLimit, route.Name)(handler)
	}

	// CORS (outermost route-specific middleware)
	if mw.CORS != nil {
		handler = middleware.CORS(mw.CORS)(handler)
	}

	return handler, nil
}
