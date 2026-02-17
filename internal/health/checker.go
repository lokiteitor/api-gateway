package health

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"sync"
	"sync/atomic"
	"time"

	"api-gateway/internal/config"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
)

var upstreamHealth = promauto.NewGaugeVec(
	prometheus.GaugeOpts{
		Name: "gateway_upstream_health",
		Help: "Health status of upstream targets (1=healthy, 0=unhealthy).",
	},
	[]string{"upstream", "target"},
)

// targetStatus tracks the health state of a single target.
type targetStatus struct {
	healthy         atomic.Bool
	consecutiveOK   atomic.Int32
	consecutiveFail atomic.Int32
}

// Checker performs periodic health checks on upstream targets.
// Implements proxy.HealthChecker interface.
type Checker struct {
	mu      sync.RWMutex
	status  map[string]*targetStatus           // address → status
	cancels map[string]context.CancelFunc      // address → cancel for check goroutine
	configs map[string]targetCheckConfig        // address → check config
	client  *http.Client
}

type targetCheckConfig struct {
	upstream           string
	path               string
	interval           time.Duration
	timeout            time.Duration
	healthyThreshold   int
	unhealthyThreshold int
}

// NewChecker creates a health checker. Call Start() to begin checking.
func NewChecker() *Checker {
	return &Checker{
		status:  make(map[string]*targetStatus),
		cancels: make(map[string]context.CancelFunc),
		configs: make(map[string]targetCheckConfig),
		client: &http.Client{
			Timeout: 5 * time.Second,
			// Don't follow redirects
			CheckRedirect: func(req *http.Request, via []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
	}
}

// IsHealthy returns whether the given target address is healthy.
// Unknown targets are assumed healthy.
func (c *Checker) IsHealthy(address string) bool {
	c.mu.RLock()
	s, ok := c.status[address]
	c.mu.RUnlock()
	if !ok {
		return true
	}
	return s.healthy.Load()
}

// Start begins health checking for all targets in the given routes.
func (c *Checker) Start(routes []config.RouteConfig) {
	c.mu.Lock()
	defer c.mu.Unlock()

	for _, route := range routes {
		hc := route.Upstream.HealthCheck
		for _, target := range route.Upstream.Targets {
			addr := target.Address
			if _, exists := c.status[addr]; exists {
				continue // Already tracking this target
			}

			s := &targetStatus{}
			s.healthy.Store(true)
			c.status[addr] = s

			cfg := targetCheckConfig{
				upstream:           route.Name,
				path:               hc.Path,
				interval:           hc.Interval.Duration,
				timeout:            hc.Timeout.Duration,
				healthyThreshold:   hc.HealthyThreshold,
				unhealthyThreshold: hc.UnhealthyThreshold,
			}
			c.configs[addr] = cfg

			ctx, cancel := context.WithCancel(context.Background())
			c.cancels[addr] = cancel

			upstreamHealth.WithLabelValues(route.Name, addr).Set(1)

			go c.checkLoop(ctx, addr, cfg)
		}
	}
}

// Update reconciles the checker with a new set of routes.
// Stops checks for removed targets, starts checks for new ones,
// preserves health state for existing targets.
func (c *Checker) Update(routes []config.RouteConfig) {
	// Build set of desired targets
	desired := make(map[string]targetCheckConfig)
	for _, route := range routes {
		hc := route.Upstream.HealthCheck
		for _, target := range route.Upstream.Targets {
			desired[target.Address] = targetCheckConfig{
				upstream:           route.Name,
				path:               hc.Path,
				interval:           hc.Interval.Duration,
				timeout:            hc.Timeout.Duration,
				healthyThreshold:   hc.HealthyThreshold,
				unhealthyThreshold: hc.UnhealthyThreshold,
			}
		}
	}

	c.mu.Lock()
	defer c.mu.Unlock()

	// Remove targets no longer present
	for addr, cancel := range c.cancels {
		if _, ok := desired[addr]; !ok {
			cancel()
			delete(c.cancels, addr)
			delete(c.status, addr)
			delete(c.configs, addr)
			slog.Info("stopped health check for removed target", "target", addr)
		}
	}

	// Add new targets
	for addr, cfg := range desired {
		if _, exists := c.status[addr]; exists {
			continue
		}

		s := &targetStatus{}
		s.healthy.Store(true)
		c.status[addr] = s
		c.configs[addr] = cfg

		ctx, cancel := context.WithCancel(context.Background())
		c.cancels[addr] = cancel

		upstreamHealth.WithLabelValues(cfg.upstream, addr).Set(1)

		go c.checkLoop(ctx, addr, cfg)
		slog.Info("started health check for new target", "target", addr, "upstream", cfg.upstream)
	}
}

// Stop stops all health check goroutines.
func (c *Checker) Stop() {
	c.mu.Lock()
	defer c.mu.Unlock()

	for addr, cancel := range c.cancels {
		cancel()
		delete(c.cancels, addr)
	}
}

func (c *Checker) checkLoop(ctx context.Context, addr string, cfg targetCheckConfig) {
	ticker := time.NewTicker(cfg.interval)
	defer ticker.Stop()

	slog.Debug("health check started", "target", addr, "upstream", cfg.upstream, "interval", cfg.interval)

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			c.check(ctx, addr, cfg)
		}
	}
}

func (c *Checker) check(ctx context.Context, addr string, cfg targetCheckConfig) {
	c.mu.RLock()
	s, ok := c.status[addr]
	c.mu.RUnlock()
	if !ok {
		return
	}

	checkCtx, cancel := context.WithTimeout(ctx, cfg.timeout)
	defer cancel()

	url := fmt.Sprintf("http://%s%s", addr, cfg.path)
	req, err := http.NewRequestWithContext(checkCtx, http.MethodGet, url, nil)
	if err != nil {
		c.recordFailure(s, addr, cfg)
		return
	}

	resp, err := c.client.Do(req)
	if err != nil {
		c.recordFailure(s, addr, cfg)
		return
	}
	resp.Body.Close()

	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		c.recordSuccess(s, addr, cfg)
	} else {
		c.recordFailure(s, addr, cfg)
	}
}

func (c *Checker) recordSuccess(s *targetStatus, addr string, cfg targetCheckConfig) {
	s.consecutiveFail.Store(0)
	ok := s.consecutiveOK.Add(1)

	if !s.healthy.Load() && int(ok) >= cfg.healthyThreshold {
		s.healthy.Store(true)
		upstreamHealth.WithLabelValues(cfg.upstream, addr).Set(1)
		slog.Info("target recovered", "target", addr, "upstream", cfg.upstream)
	}
}

func (c *Checker) recordFailure(s *targetStatus, addr string, cfg targetCheckConfig) {
	s.consecutiveOK.Store(0)
	fails := s.consecutiveFail.Add(1)

	if s.healthy.Load() && int(fails) >= cfg.unhealthyThreshold {
		s.healthy.Store(false)
		upstreamHealth.WithLabelValues(cfg.upstream, addr).Set(0)
		slog.Warn("target unhealthy", "target", addr, "upstream", cfg.upstream)
	}
}
