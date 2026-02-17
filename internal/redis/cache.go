package redis

import (
	"bytes"
	"context"
	"encoding/gob"
	"fmt"
	"net/http"
	"time"
)

// CachedResponse holds a serializable HTTP response.
type CachedResponse struct {
	StatusCode int
	Header     http.Header
	Body       []byte
}

// CacheStore provides HTTP response caching backed by Redis.
type CacheStore struct {
	client *Client
}

// NewCacheStore creates a new cache store.
func NewCacheStore(client *Client) *CacheStore {
	return &CacheStore{client: client}
}

// Get retrieves a cached response by key. Returns nil if not found.
func (s *CacheStore) Get(ctx context.Context, key string) (*CachedResponse, error) {
	if s.client == nil {
		return nil, nil
	}

	data, err := s.client.rdb.Get(ctx, key).Bytes()
	if err != nil {
		if isNil(err) {
			return nil, nil
		}
		return nil, fmt.Errorf("cache get: %w", err)
	}

	var resp CachedResponse
	if err := gob.NewDecoder(bytes.NewReader(data)).Decode(&resp); err != nil {
		return nil, fmt.Errorf("cache decode: %w", err)
	}

	return &resp, nil
}

// Set stores a response in cache with the given TTL.
func (s *CacheStore) Set(ctx context.Context, key string, resp *CachedResponse, ttl time.Duration) error {
	if s.client == nil {
		return nil
	}

	var buf bytes.Buffer
	if err := gob.NewEncoder(&buf).Encode(resp); err != nil {
		return fmt.Errorf("cache encode: %w", err)
	}

	if err := s.client.rdb.Set(ctx, key, buf.Bytes(), ttl).Err(); err != nil {
		return fmt.Errorf("cache set: %w", err)
	}

	return nil
}

func isNil(err error) bool {
	return err != nil && err.Error() == "redis: nil"
}
