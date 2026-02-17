package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"time"
)

// Duration wraps time.Duration for JSON unmarshaling from strings like "10s".
type Duration struct {
	time.Duration
}

func (d *Duration) UnmarshalJSON(b []byte) error {
	var s string
	if err := json.Unmarshal(b, &s); err != nil {
		return err
	}
	dur, err := time.ParseDuration(s)
	if err != nil {
		return fmt.Errorf("invalid duration %q: %w", s, err)
	}
	d.Duration = dur
	return nil
}

func (d Duration) MarshalJSON() ([]byte, error) {
	return json.Marshal(d.String())
}

// Config holds the complete gateway configuration.
type Config struct {
	Gateway GatewayConfig
	Routes  RoutesConfig
}

// GatewayConfig maps to gateway.json.
type GatewayConfig struct {
	Server  ServerConfig  `json:"server"`
	Redis   RedisConfig   `json:"redis"`
	Logging LoggingConfig `json:"logging"`
	Metrics MetricsConfig `json:"metrics"`
}

type ServerConfig struct {
	Host                    string   `json:"host"`
	Port                    int      `json:"port"`
	AdminPort               int      `json:"admin_port"`
	ReadHeaderTimeout       Duration `json:"read_header_timeout"`
	ReadTimeout             Duration `json:"read_timeout"`
	WriteTimeout            Duration `json:"write_timeout"`
	IdleTimeout             Duration `json:"idle_timeout"`
	MaxHeaderBytes          int      `json:"max_header_bytes"`
	GracefulShutdownTimeout Duration `json:"graceful_shutdown_timeout"`
}

type RedisConfig struct {
	URL          string   `json:"url"`
	PoolSize     int      `json:"pool_size"`
	MinIdleConns int      `json:"min_idle_conns"`
	DialTimeout  Duration `json:"dial_timeout"`
	ReadTimeout  Duration `json:"read_timeout"`
	WriteTimeout Duration `json:"write_timeout"`
}

type LoggingConfig struct {
	Level  string `json:"level"`
	Format string `json:"format"`
}

type MetricsConfig struct {
	Enabled bool   `json:"enabled"`
	Path    string `json:"path"`
}

// RoutesConfig maps to routes.json.
type RoutesConfig struct {
	Routes []RouteConfig `json:"routes"`
}

type RouteConfig struct {
	Name        string           `json:"name"`
	Host        string           `json:"host,omitempty"`
	Paths       []string         `json:"paths"`
	Methods     []string         `json:"methods,omitempty"`
	StripPrefix string           `json:"strip_prefix,omitempty"`
	AddPrefix   string           `json:"add_prefix,omitempty"`
	Upstream    UpstreamConfig   `json:"upstream"`
	Middlewares MiddlewareConfig `json:"middlewares"`
}

type UpstreamConfig struct {
	Targets     []TargetConfig    `json:"targets"`
	HealthCheck HealthCheckConfig `json:"health_check"`
}

type TargetConfig struct {
	Address string `json:"address"`
	Weight  int    `json:"weight"`
}

type HealthCheckConfig struct {
	Path               string   `json:"path"`
	Interval           Duration `json:"interval"`
	Timeout            Duration `json:"timeout"`
	HealthyThreshold   int      `json:"healthy_threshold"`
	UnhealthyThreshold int      `json:"unhealthy_threshold"`
}

type MiddlewareConfig struct {
	CORS      *CORSConfig      `json:"cors,omitempty"`
	RateLimit *RateLimitConfig `json:"rate_limit,omitempty"`
	JWT       *JWTConfig       `json:"jwt,omitempty"`
	Headers   *HeadersConfig   `json:"headers,omitempty"`
	Cache     *CacheConfig     `json:"cache,omitempty"`
}

type CORSConfig struct {
	AllowedOrigins []string `json:"allowed_origins"`
	AllowedMethods []string `json:"allowed_methods"`
	AllowedHeaders []string `json:"allowed_headers"`
	MaxAge         int      `json:"max_age"`
}

type RateLimitConfig struct {
	Requests int      `json:"requests"`
	Window   Duration `json:"window"`
	KeyBy    string   `json:"key_by"`
}

type JWTConfig struct {
	SecretFile     string            `json:"secret_file,omitempty"`
	PublicKeyFile  string            `json:"public_key_file,omitempty"`
	Algorithm      string            `json:"algorithm"`
	RequiredClaims map[string]string `json:"required_claims,omitempty"`
}

type HeadersConfig struct {
	Request  HeaderRules `json:"request"`
	Response HeaderRules `json:"response"`
}

type HeaderRules struct {
	Add    map[string]string `json:"add,omitempty"`
	Set    map[string]string `json:"set,omitempty"`
	Remove []string          `json:"remove,omitempty"`
}

type CacheConfig struct {
	Enabled     bool     `json:"enabled"`
	TTL         Duration `json:"ttl"`
	Methods     []string `json:"methods"`
	StatusCodes []int    `json:"status_codes"`
	VaryHeaders []string `json:"vary_headers"`
}

// Validate checks the config for logical errors.
func (c *Config) Validate() error {
	if c.Gateway.Server.Port <= 0 || c.Gateway.Server.Port > 65535 {
		return fmt.Errorf("invalid server port: %d", c.Gateway.Server.Port)
	}
	if c.Gateway.Server.AdminPort <= 0 || c.Gateway.Server.AdminPort > 65535 {
		return fmt.Errorf("invalid admin port: %d", c.Gateway.Server.AdminPort)
	}
	if c.Gateway.Server.Port == c.Gateway.Server.AdminPort {
		return errors.New("server port and admin port must be different")
	}

	names := make(map[string]struct{})
	for i, route := range c.Routes.Routes {
		if route.Name == "" {
			return fmt.Errorf("route[%d]: name is required", i)
		}
		if _, exists := names[route.Name]; exists {
			return fmt.Errorf("route[%d]: duplicate name %q", i, route.Name)
		}
		names[route.Name] = struct{}{}

		if len(route.Paths) == 0 {
			return fmt.Errorf("route %q: at least one path is required", route.Name)
		}
		if len(route.Upstream.Targets) == 0 {
			return fmt.Errorf("route %q: at least one upstream target is required", route.Name)
		}
		for j, t := range route.Upstream.Targets {
			if t.Address == "" {
				return fmt.Errorf("route %q: target[%d] address is required", route.Name, j)
			}
			if t.Weight < 0 {
				return fmt.Errorf("route %q: target[%d] weight must be >= 0", route.Name, j)
			}
		}
		if route.Middlewares.RateLimit != nil {
			rl := route.Middlewares.RateLimit
			if rl.Requests <= 0 {
				return fmt.Errorf("route %q: rate_limit.requests must be > 0", route.Name)
			}
			if rl.Window.Duration <= 0 {
				return fmt.Errorf("route %q: rate_limit.window must be > 0", route.Name)
			}
		}
		if route.Middlewares.Cache != nil && route.Middlewares.Cache.Enabled {
			if route.Middlewares.Cache.TTL.Duration <= 0 {
				return fmt.Errorf("route %q: cache.ttl must be > 0", route.Name)
			}
		}
	}

	return nil
}

// ApplyDefaults fills in zero values with sensible defaults.
func (c *Config) ApplyDefaults() {
	s := &c.Gateway.Server
	if s.Host == "" {
		s.Host = "0.0.0.0"
	}
	if s.Port == 0 {
		s.Port = 8080
	}
	if s.AdminPort == 0 {
		s.AdminPort = 9090
	}
	if s.ReadHeaderTimeout.Duration == 0 {
		s.ReadHeaderTimeout.Duration = 10 * time.Second
	}
	if s.ReadTimeout.Duration == 0 {
		s.ReadTimeout.Duration = 30 * time.Second
	}
	if s.WriteTimeout.Duration == 0 {
		s.WriteTimeout.Duration = 60 * time.Second
	}
	if s.IdleTimeout.Duration == 0 {
		s.IdleTimeout.Duration = 120 * time.Second
	}
	if s.MaxHeaderBytes == 0 {
		s.MaxHeaderBytes = 1 << 20 // 1MB
	}
	if s.GracefulShutdownTimeout.Duration == 0 {
		s.GracefulShutdownTimeout.Duration = 30 * time.Second
	}

	r := &c.Gateway.Redis
	if r.URL == "" {
		r.URL = "redis://localhost:6379"
	}
	if r.PoolSize == 0 {
		r.PoolSize = 50
	}
	if r.MinIdleConns == 0 {
		r.MinIdleConns = 10
	}
	if r.DialTimeout.Duration == 0 {
		r.DialTimeout.Duration = 5 * time.Second
	}
	if r.ReadTimeout.Duration == 0 {
		r.ReadTimeout.Duration = 3 * time.Second
	}
	if r.WriteTimeout.Duration == 0 {
		r.WriteTimeout.Duration = 3 * time.Second
	}

	if c.Gateway.Logging.Level == "" {
		c.Gateway.Logging.Level = "info"
	}
	if c.Gateway.Logging.Format == "" {
		c.Gateway.Logging.Format = "json"
	}
	if c.Gateway.Metrics.Path == "" {
		c.Gateway.Metrics.Path = "/metrics"
	}

	for i := range c.Routes.Routes {
		route := &c.Routes.Routes[i]
		for j := range route.Upstream.Targets {
			if route.Upstream.Targets[j].Weight == 0 {
				route.Upstream.Targets[j].Weight = 1
			}
		}
		hc := &route.Upstream.HealthCheck
		if hc.Path == "" {
			hc.Path = "/health"
		}
		if hc.Interval.Duration == 0 {
			hc.Interval.Duration = 10 * time.Second
		}
		if hc.Timeout.Duration == 0 {
			hc.Timeout.Duration = 3 * time.Second
		}
		if hc.HealthyThreshold == 0 {
			hc.HealthyThreshold = 2
		}
		if hc.UnhealthyThreshold == 0 {
			hc.UnhealthyThreshold = 3
		}
	}
}
