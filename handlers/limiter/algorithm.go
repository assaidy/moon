package limiter

import (
	"context"
	"fmt"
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

type Algorithm interface {
	Check(ctx context.Context, key string, limit int, window int, storage Storage) (Result, error)
}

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

	limiterKey := fixedWindowKey(key, windowId)

	count, err := storage.Increment(ctx, limiterKey, ttl)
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
