package limiter

import (
	"context"
	"fmt"
	"math"
	"strconv"
	"time"
)

// Algorithm identifies the rate limiting algorithm used by [New]. Select one
// with [WithAlgorithm].
type Algorithm int8

const (
	// AlgorithmFixedWindow counts requests in fixed windows and resets the
	// count at each window boundary.
	AlgorithmFixedWindow Algorithm = iota

	// AlgorithmSlidingWindowLog logs request timestamps and allows a request
	// when fewer than the limit fall within the window.
	AlgorithmSlidingWindowLog

	// AlgorithmSlidingWindowCounter weights the previous window's count by how
	// much it overlaps the current window. It is the default.
	AlgorithmSlidingWindowCounter

	// AlgorithmTokenBucket refills a token bucket at a fixed rate and allows a
	// request when at least one token is available. The bucket is configured
	// with [WithCapacity] and [WithRefillRate].
	AlgorithmTokenBucket
)

func (me Algorithm) isValid() bool {
	switch me {
	case AlgorithmFixedWindow,
		AlgorithmSlidingWindowLog, AlgorithmSlidingWindowCounter,
		AlgorithmTokenBucket:
		return true
	}
	return false
}

// result describes the outcome of a rate limit check.
type result struct {
	// allowed reports whether the request may proceed.
	allowed bool

	// limit is the maximum number of requests permitted in the current window,
	// or the capacity of the token bucket.
	limit int

	// remaining is the number of requests or tokens left.
	// It is zero when the request is denied.
	remaining int

	// reset is the Unix timestamp in nanoseconds when the current window ends,
	// or when the token bucket is full again. It is zero when a token bucket
	// never refills.
	reset int64

	// retryAfter is the number of seconds to wait before retrying.
	// It is zero when the request is allowed or when no token can become
	// available.
	retryAfter int
}

func checkFixedWindow(ctx context.Context, key string, limit int, window int, storage Storage) (result, error) {
	now := time.Now()
	unix := now.Unix()
	windowId := unix / int64(window)
	retryAfter := int(int64(window) - unix%int64(window))
	reset := now.UnixNano() + int64(retryAfter)*int64(time.Second)
	ttl := time.Duration(retryAfter) * time.Second

	count, err := storage.Increment(ctx, fixedWindowKey(key, windowId), ttl)
	if err != nil {
		return result{}, fmt.Errorf("failed to increment count: %w", err)
	}

	if count > limit {
		return result{
			allowed:    false,
			limit:      limit,
			remaining:  0,
			reset:      reset,
			retryAfter: retryAfter,
		}, nil
	}

	return result{
		allowed:   true,
		limit:     limit,
		remaining: limit - count,
		reset:     reset,
	}, nil
}

func fixedWindowKey(key string, windowId int64) string {
	return fmt.Sprintf("limiter:fixed_window:%s:%d", key, windowId)
}

func checkSlidingWindowLog(ctx context.Context, key string, limit int, window int, storage Storage) (result, error) {
	now := time.Now()
	windowDuration := time.Duration(window) * time.Second
	reset := now.Add(windowDuration).UnixNano()

	entry, err := storage.CountAndLogTimestamp(ctx, slidingLogKey(key), limit, windowDuration)
	if err != nil {
		return result{}, fmt.Errorf("failed to count and log timestamp: %w", err)
	}

	if !entry.Logged {
		// Retry once the oldest timestamp leaves the window. A zero limit never
		// allows a request, so fall back to the full window.
		retryAfter := window
		if limit > 0 && !entry.Oldest.IsZero() {
			elapsed := now.Sub(entry.Oldest)
			if elapsed < 0 {
				elapsed = 0
			}
			retryAfter = int(math.Ceil((windowDuration - elapsed).Seconds()))
			if retryAfter < 1 {
				retryAfter = 1
			}
		}

		return result{
			allowed:    false,
			limit:      limit,
			remaining:  0,
			reset:      reset,
			retryAfter: retryAfter,
		}, nil
	}

	return result{
		allowed:   true,
		limit:     limit,
		remaining: limit - entry.Count,
		reset:     reset,
	}, nil
}

func slidingLogKey(key string) string {
	return fmt.Sprintf("limiter:sliding_log:%s", key)
}

func checkSlidingWindowCounter(ctx context.Context, key string, limit int, window int, storage Storage) (result, error) {
	now := time.Now()
	nowUnix := now.Unix()
	currentWindowId := nowUnix / int64(window)
	elapsedInCurrentWindow := int(nowUnix % int64(window))
	retryAfter := window - elapsedInCurrentWindow // seconds until next fixed window
	reset := (currentWindowId + 1) * int64(window) * int64(time.Second)
	ttl := time.Duration(2*window-elapsedInCurrentWindow) * time.Second

	currentWindowCount, err := storage.Increment(ctx, slidingCounterKey(key, currentWindowId), ttl)
	if err != nil {
		return result{}, fmt.Errorf("failed to increment count: %w", err)
	}

	if currentWindowCount > limit {
		return result{
			allowed:    false,
			limit:      limit,
			remaining:  0,
			reset:      reset,
			retryAfter: retryAfter,
		}, nil
	}

	value, err := storage.Get(ctx, slidingCounterKey(key, currentWindowId-1))
	if err != nil {
		return result{}, fmt.Errorf("failed to get previous window count: %w", err)
	}
	if value == nil {
		// allowed; previous window is empty
		return result{
			allowed:   true,
			limit:     limit,
			remaining: limit - currentWindowCount,
			reset:     reset,
		}, nil
	}

	previousWindowCount, err := strconv.Atoi(string(value))
	if err != nil {
		return result{}, fmt.Errorf("failed to parse int value: %w", err)
	}

	weightedCount := weightedPreviousCount(previousWindowCount, window, elapsedInCurrentWindow) + currentWindowCount

	if weightedCount > limit {
		return result{
			allowed:    false,
			limit:      limit,
			remaining:  0,
			reset:      reset,
			retryAfter: retryAfter,
		}, nil
	}

	return result{
		allowed:   true,
		limit:     limit,
		remaining: limit - weightedCount,
		reset:     reset,
	}, nil
}

// weightedPreviousCount estimates how much of the previous window still
// overlaps the current one. The result is rounded up so the weighted total
// never undercounts usage.
func weightedPreviousCount(previous int, window int, elapsed int) int {
	return int(math.Ceil(float64(previous) * float64(window-elapsed) / float64(window)))
}

func slidingCounterKey(key string, windowId int64) string {
	return fmt.Sprintf("limiter:sliding_counter:%s:%d", key, windowId)
}

func checkTokenBucket(ctx context.Context, key string, capacity float64, refillRate float64, storage Storage) (result, error) {
	now := time.Now()
	tokens, allowed, err := storage.TakeToken(ctx, tokenBucketKey(key), capacity, refillRate)
	if err != nil {
		return result{}, fmt.Errorf("failed to take token: %w", err)
	}

	// Seconds until the bucket is full again. With a zero refill rate it never
	// refills, so reset stays zero.
	var reset int64
	if refillRate > 0 {
		reset = now.Add(time.Duration((capacity - tokens) / refillRate * float64(time.Second))).UnixNano()
	}

	if allowed {
		return result{
			allowed:   allowed,
			limit:     int(capacity),
			remaining: int(tokens),
			reset:     reset,
		}, nil
	}

	// Seconds until at least one token is available. A zero refill rate or a
	// capacity below one means no token will ever become available.
	retryAfter := 0
	if refillRate > 0 && capacity >= 1 {
		retryAfter = int(math.Ceil((1 - tokens) / refillRate))
	}

	return result{
		allowed:    false,
		limit:      int(capacity),
		remaining:  0,
		reset:      reset,
		retryAfter: retryAfter,
	}, nil
}

func tokenBucketKey(key string) string {
	return fmt.Sprintf("limiter:token_bucket:%s", key)
}
