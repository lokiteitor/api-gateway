package redis

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"api-gateway/internal/config"

	goredis "github.com/redis/go-redis/v9"
)

// Client wraps go-redis with application-specific configuration.
type Client struct {
	rdb *goredis.Client
}

// NewClient creates a Redis client from config.
// Returns (nil, error) if the connection cannot be established.
func NewClient(cfg config.RedisConfig) (*Client, error) {
	opts, err := goredis.ParseURL(cfg.URL)
	if err != nil {
		return nil, fmt.Errorf("parsing redis URL: %w", err)
	}

	opts.PoolSize = cfg.PoolSize
	opts.MinIdleConns = cfg.MinIdleConns
	opts.DialTimeout = cfg.DialTimeout.Duration
	opts.ReadTimeout = cfg.ReadTimeout.Duration
	opts.WriteTimeout = cfg.WriteTimeout.Duration

	rdb := goredis.NewClient(opts)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	if err := rdb.Ping(ctx).Err(); err != nil {
		return nil, fmt.Errorf("redis ping: %w", err)
	}

	slog.Info("redis connected", "addr", opts.Addr)
	return &Client{rdb: rdb}, nil
}

// Close closes the Redis connection.
func (c *Client) Close() error {
	if c == nil || c.rdb == nil {
		return nil
	}
	return c.rdb.Close()
}

// RDB returns the underlying go-redis client for direct use.
func (c *Client) RDB() *goredis.Client {
	return c.rdb
}
