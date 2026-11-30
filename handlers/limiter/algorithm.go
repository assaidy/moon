package limiter

import (
	"context"
	"fmt"
	"strconv"
	"time"
)

// Result describes the outcome of a rate limit check.
type Result struct {
	// Allowed reports whether the request may proceed.
	Allowed bool

	// Limit is the maximum number of requests permitted in the current window.
	Limit int

	// Remaining is the number of requests left in the current window.
	// It is zero when the request is denied.
	Remaining int

	// Reset is the Unix timestamp in nanoseconds when the current window ends.
	Reset int64

	// RetryAfter is the number of seconds to wait before retrying.
	// It is zero when the request is allowed.
	RetryAfter int
}

// Algorithm decides whether a request identified by key may proceed within a
// window of the given number of seconds. Implementations use storage to keep
// their state and must be safe for concurrent use when storage is.
type Algorithm interface {
	// Check evaluates the request against key and reports whether it is allowed.
	// limit is the maximum number of requests permitted in window seconds.
	// Check must return a Result even when the request is denied; the error is
	// reserved for storage or internal failures.
	Check(ctx context.Context, key string, limit int, window int, storage Storage) (Result, error)
}

// NewFixedWindowAlgorithm returns an [Algorithm] that resets the count at the
// start of every window seconds.
func NewFixedWindowAlgorithm() Algorithm {
	return &fixedWindowAlgorithm{}
}

type fixedWindowAlgorithm struct{}

// Check implements [Algorithm].
func (me *fixedWindowAlgorithm) Check(ctx context.Context, key string, limit int, window int, storage Storage) (Result, error) {
	now := time.Now()
	unix := now.Unix()
	windowId := unix / int64(window)
	retryAfter := int(int64(window) - unix%int64(window))
	reset := now.UnixNano() + int64(retryAfter)*int64(time.Second)
	ttl := time.Duration(retryAfter) * time.Second

	count, err := storage.Increment(ctx, fixedWindowKey(key, windowId), ttl)
	if err != nil {
		return Result{}, fmt.Errorf("failed to increment count: %w", err)
	}

	if count > limit {
		return Result{
			Allowed:    false,
			Limit:      limit,
			Remaining:  0,
			Reset:      reset,
			RetryAfter: retryAfter,
		}, nil
	}

	return Result{
		Allowed:   true,
		Limit:     limit,
		Remaining: limit - count,
		Reset:     reset,
	}, nil
}

func fixedWindowKey(key string, windowId int64) string {
	return fmt.Sprintf("limiter:fixed_window:%s:%d", key, windowId)
}

// NewSlidingCounterAlgorithm returns an [Algorithm] that weights the previous
// window's count by how much of it still overlaps the current window.
func NewSlidingCounterAlgorithm() Algorithm {
	return &slidingCounterAlgorithm{}
}

type slidingCounterAlgorithm struct{}

// Check implements [Algorithm].
func (me *slidingCounterAlgorithm) Check(ctx context.Context, key string, limit int, window int, storage Storage) (Result, error) {
	now := time.Now()
	nowUnix := now.Unix()
	currentWindowId := nowUnix / int64(window)
	elapsedInCurrentWindow := int(nowUnix % int64(window))
	retryAfter := window - elapsedInCurrentWindow // seconds until next fixed window
	reset := (currentWindowId + 1) * int64(window) * int64(time.Second)
	ttl := time.Duration(2*window-elapsedInCurrentWindow) * time.Second

	currentWindowCount, err := storage.Increment(ctx, slidingCounterKey(key, currentWindowId), ttl)
	if err != nil {
		return Result{}, fmt.Errorf("failed to increment count: %w", err)
	}

	if currentWindowCount > limit {
		return Result{
			Allowed:    false,
			Limit:      limit,
			Remaining:  0,
			Reset:      reset,
			RetryAfter: retryAfter,
		}, nil
	}

	value, err := storage.Get(ctx, slidingCounterKey(key, currentWindowId-1))
	if err != nil {
		return Result{}, fmt.Errorf("failed to get previous window count: %w", err)
	}
	if value == nil {
		// allowed; previous window is empty
		return Result{
			Allowed:   true,
			Limit:     limit,
			Remaining: limit - currentWindowCount,
			Reset:     reset,
		}, nil
	}

	previousWindowCount, err := strconv.Atoi(string(value))
	if err != nil {
		return Result{}, fmt.Errorf("failed to parse int value: %w", err)
	}

	weightedCount := previousWindowCount*(window-elapsedInCurrentWindow)/window + currentWindowCount

	if weightedCount > limit {
		return Result{
			Allowed:    false,
			Limit:      limit,
			Remaining:  0,
			Reset:      reset,
			RetryAfter: retryAfter,
		}, nil
	}

	return Result{
		Allowed:   true,
		Limit:     limit,
		Remaining: limit - weightedCount,
		Reset:     reset,
	}, nil
}

func slidingCounterKey(key string, windowId int64) string {
	return fmt.Sprintf("limiter:sliding_counter:%s:%d", key, windowId)
}

// NewSlidingLogAlgorithm returns an [Algorithm] that keeps a timestamp log and
// allows a request when fewer than limit timestamps fall within the window.
func NewSlidingLogAlgorithm() Algorithm {
	return &slidingLogAlgorithm{}
}

type slidingLogAlgorithm struct{}

// Check implements [Algorithm].
func (me *slidingLogAlgorithm) Check(ctx context.Context, key string, limit int, window int, storage Storage) (Result, error) {
	now := time.Now()
	windowDuration := time.Duration(window) * time.Second
	reset := now.Add(windowDuration).UnixNano()

	count, ok, err := storage.CountAndLogTimestamp(ctx, slidingLogKey(key), limit, windowDuration)
	if err != nil {
		return Result{}, fmt.Errorf("failed to count and log timestamp: %w", err)
	}

	if !ok {
		return Result{
			Allowed:    false,
			Limit:      limit,
			Remaining:  0,
			Reset:      reset,
			RetryAfter: window,
		}, nil
	}

	return Result{
		Allowed:   true,
		Limit:     limit,
		Remaining: limit - count,
		Reset:     reset,
	}, nil
}

func slidingLogKey(key string) string {
	return fmt.Sprintf("limiter:sliding_log:%s", key)
}

// TODO: add token bucket algorithm
