package redis

import (
	"context"
	"fmt"
	"time"

	goredis "github.com/redis/go-redis/v9"
)

// RateLimitResult holds the outcome of a rate limit check.
type RateLimitResult struct {
	Allowed   bool
	Remaining int64
	ResetAt   time.Time
}

// slidingWindowScript implements atomic sliding window rate limiting.
// Uses a sorted set where each member is a unique request timestamp.
// KEYS[1] = rate limit key
// ARGV[1] = current timestamp in microseconds
// ARGV[2] = window size in microseconds
// ARGV[3] = max requests allowed in window
var slidingWindowScript = goredis.NewScript(`
local key = KEYS[1]
local now = tonumber(ARGV[1])
local window = tonumber(ARGV[2])
local limit = tonumber(ARGV[3])

redis.call('ZREMRANGEBYSCORE', key, 0, now - window)
local count = redis.call('ZCARD', key)

if count < limit then
    redis.call('ZADD', key, now, tostring(now) .. '-' .. tostring(math.random(1000000)))
    redis.call('PEXPIRE', key, math.ceil(window / 1000))
    return {0, limit - count - 1, now + window}
end

local oldest = redis.call('ZRANGE', key, 0, 0, 'WITHSCORES')
local reset = now + window
if #oldest >= 2 then
    reset = tonumber(oldest[2]) + window
end

return {1, 0, reset}
`)

// RateLimitStore provides rate limiting operations backed by Redis.
type RateLimitStore struct {
	client *Client
}

// NewRateLimitStore creates a new rate limit store.
func NewRateLimitStore(client *Client) *RateLimitStore {
	return &RateLimitStore{client: client}
}

// Allow checks if a request is allowed under the given rate limit.
// Returns the result with remaining quota and reset time.
func (s *RateLimitStore) Allow(ctx context.Context, key string, limit int64, window time.Duration) (*RateLimitResult, error) {
	if s.client == nil {
		return &RateLimitResult{Allowed: true, Remaining: limit}, nil
	}

	now := time.Now().UnixMicro()
	windowMicro := window.Microseconds()

	result, err := slidingWindowScript.Run(ctx, s.client.rdb, []string{key}, now, windowMicro, limit).Int64Slice()
	if err != nil {
		return nil, fmt.Errorf("rate limit script: %w", err)
	}

	if len(result) < 3 {
		return nil, fmt.Errorf("unexpected script result length: %d", len(result))
	}

	return &RateLimitResult{
		Allowed:   result[0] == 0,
		Remaining: result[1],
		ResetAt:   time.UnixMicro(result[2]),
	}, nil
}
