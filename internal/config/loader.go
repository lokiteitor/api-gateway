package config

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sync/atomic"
)

// Store holds the current configuration and supports atomic hot-reload.
type Store struct {
	dir    string
	config atomic.Pointer[Config]
}

// Load reads configuration files from dir, validates them, and returns a Store.
// Fails fast if the configuration is invalid.
func Load(dir string) (*Store, error) {
	s := &Store{dir: dir}
	cfg, err := s.load()
	if err != nil {
		return nil, fmt.Errorf("loading config from %s: %w", dir, err)
	}
	s.config.Store(cfg)
	return s, nil
}

// Current returns the current configuration snapshot.
// Safe for concurrent use.
func (s *Store) Current() *Config {
	return s.config.Load()
}

// Reload re-reads configuration files, validates the new config,
// and atomically swaps it if valid. Returns error without modifying
// the current config if the new config is invalid.
func (s *Store) Reload() error {
	cfg, err := s.load()
	if err != nil {
		return fmt.Errorf("reloading config: %w", err)
	}
	s.config.Store(cfg)
	return nil
}

// Dir returns the configuration directory path.
func (s *Store) Dir() string {
	return s.dir
}

func (s *Store) load() (*Config, error) {
	gatewayPath := filepath.Join(s.dir, "gateway.json")
	routesPath := filepath.Join(s.dir, "routes.json")

	var gw GatewayConfig
	if err := readJSON(gatewayPath, &gw); err != nil {
		return nil, fmt.Errorf("reading gateway.json: %w", err)
	}

	var routes RoutesConfig
	if err := readJSON(routesPath, &routes); err != nil {
		return nil, fmt.Errorf("reading routes.json: %w", err)
	}

	cfg := &Config{
		Gateway: gw,
		Routes:  routes,
	}

	cfg.ApplyDefaults()

	if err := cfg.Validate(); err != nil {
		return nil, fmt.Errorf("validation: %w", err)
	}

	return cfg, nil
}

func readJSON(path string, v any) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("reading %s: %w", path, err)
	}
	if err := json.Unmarshal(data, v); err != nil {
		return fmt.Errorf("parsing %s: %w", path, err)
	}
	return nil
}
