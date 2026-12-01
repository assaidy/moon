package limiter

import (
	"context"
	"errors"
	"strconv"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

type stubStorage struct {
	setErr         error
	getErr         error
	incrementErr   error
	countAndLogErr error
	takeTokenErr   error

	values  map[string][]byte
	logs    map[string][]time.Time
	buckets map[string]tokenBucket

	keys          []string
	ttls          []time.Duration
	takeTokenKeys []string
}

func (me *stubStorage) Set(_ context.Context, key string, value []byte, _ time.Duration) error {
	if me.setErr != nil {
		return me.setErr
	}
	if me.values == nil {
		me.values = make(map[string][]byte)
	}
	me.values[key] = append([]byte(nil), value...)
	return nil
}

func (me *stubStorage) Get(_ context.Context, key string) ([]byte, error) {
	if me.getErr != nil {
		return nil, me.getErr
	}
	value, ok := me.values[key]
	if !ok {
		return nil, nil
	}
	return append([]byte(nil), value...), nil
}

func (me *stubStorage) Increment(_ context.Context, key string, ttl time.Duration) (int, error) {
	if me.incrementErr != nil {
		return 0, me.incrementErr
	}

	me.keys = append(me.keys, key)
	me.ttls = append(me.ttls, ttl)

	if me.values == nil {
		me.values = make(map[string][]byte)
	}
	count := 1
	if value, ok := me.values[key]; ok {
		parsed, err := strconv.Atoi(string(value))
		if err != nil {
			return 0, err
		}
		count = parsed + 1
	}
	me.values[key] = []byte(strconv.Itoa(count))
	return count, nil
}

func (me *stubStorage) CountAndLogTimestamp(_ context.Context, key string, max int, ttl time.Duration) (TimestampLogResult, error) {
	if me.countAndLogErr != nil {
		return TimestampLogResult{}, me.countAndLogErr
	}

	if me.logs == nil {
		me.logs = make(map[string][]time.Time)
	}

	now := time.Now()
	cutoff := now.Add(-ttl)

	timestamps := me.logs[key]
	filtered := timestamps[:0]
	for _, timestamp := range timestamps {
		if timestamp.After(cutoff) {
			filtered = append(filtered, timestamp)
		}
	}

	if len(filtered) >= max {
		me.logs[key] = filtered
		result := TimestampLogResult{Count: len(filtered)}
		if len(filtered) > 0 {
			result.Oldest = filtered[0]
		}
		return result, nil
	}

	filtered = append(filtered, now)
	me.logs[key] = filtered
	return TimestampLogResult{
		Count:  len(filtered),
		Logged: true,
		Oldest: filtered[0],
	}, nil
}

func (me *stubStorage) TakeToken(_ context.Context, key string, capacity, refillRate float64) (float64, bool, error) {
	if me.takeTokenErr != nil {
		return 0, false, me.takeTokenErr
	}

	me.takeTokenKeys = append(me.takeTokenKeys, key)

	if capacity < 0 || refillRate < 0 {
		return 0, false, errors.New("capacity and refill rate cannot be negative")
	}
	if capacity < 1 {
		return 0, false, nil
	}

	if me.buckets == nil {
		me.buckets = make(map[string]tokenBucket)
	}

	now := time.Now()
	bucket, ok := me.buckets[key]
	if !ok {
		bucket = tokenBucket{Tokens: capacity, LastRefill: now}
	}

	if elapsed := now.Sub(bucket.LastRefill).Seconds(); elapsed > 0 && refillRate > 0 {
		bucket.Tokens = min(capacity, bucket.Tokens+elapsed*refillRate)
	}
	bucket.LastRefill = now

	allowed := bucket.Tokens >= 1
	if allowed {
		bucket.Tokens--
	}
	me.buckets[key] = bucket
	return bucket.Tokens, allowed, nil
}

func assertReset(t *testing.T, reset int64, window int) {
	t.Helper()

	now := time.Now().Unix()
	resetSeconds := time.Unix(0, reset).Unix()
	require.GreaterOrEqual(t, resetSeconds, now)
	require.LessOrEqual(t, resetSeconds, now+int64(window))
	require.Zero(t, resetSeconds%int64(window))
}

func TestFixedWindowAlgorithmAllowsUpToLimit(t *testing.T) {
	const (
		limit  = 3
		window = 60
	)

	ctx := context.Background()
	storage := &stubStorage{}

	for wantRemaining := limit - 1; wantRemaining >= 0; wantRemaining-- {
		result, err := checkFixedWindow(ctx, "client", limit, window, storage)
		require.NoError(t, err)
		require.True(t, result.allowed)
		require.Equal(t, limit, result.limit)
		require.Equal(t, wantRemaining, result.remaining)
		require.Zero(t, result.retryAfter)
		assertReset(t, result.reset, window)
	}
}

func TestFixedWindowAlgorithmDeniesAfterLimit(t *testing.T) {
	const (
		limit  = 2
		window = 60
	)

	ctx := context.Background()
	storage := &stubStorage{}

	for range limit {
		result, err := checkFixedWindow(ctx, "client", limit, window, storage)
		require.NoError(t, err)
		require.True(t, result.allowed)
	}

	result, err := checkFixedWindow(ctx, "client", limit, window, storage)
	require.NoError(t, err)
	require.False(t, result.allowed)
	require.Equal(t, limit, result.limit)
	require.Zero(t, result.remaining)
	require.Greater(t, result.retryAfter, 0)
	require.LessOrEqual(t, result.retryAfter, window)
	assertReset(t, result.reset, window)
}

func TestFixedWindowAlgorithmZeroLimitDeniesFirstRequest(t *testing.T) {
	ctx := context.Background()
	storage := &stubStorage{}

	result, err := checkFixedWindow(ctx, "client", 0, 60, storage)
	require.NoError(t, err)
	require.False(t, result.allowed)
	require.Zero(t, result.remaining)
}

func TestFixedWindowAlgorithmStorageKeyAndTTL(t *testing.T) {
	const window = 60

	ctx := context.Background()
	storage := &stubStorage{}

	windowIdBefore := time.Now().Unix() / int64(window)
	result, err := checkFixedWindow(ctx, "client", 1, window, storage)
	windowIdAfter := time.Now().Unix() / int64(window)
	require.NoError(t, err)
	require.True(t, result.allowed)
	require.Len(t, storage.keys, 1)
	require.Contains(t, []string{
		fixedWindowKey("client", windowIdBefore),
		fixedWindowKey("client", windowIdAfter),
	}, storage.keys[0])
	require.Greater(t, storage.ttls[0], time.Duration(0))
	require.LessOrEqual(t, storage.ttls[0], window*time.Second)
}

func TestFixedWindowAlgorithmStorageError(t *testing.T) {
	storageErr := errors.New("storage unavailable")
	storage := &stubStorage{incrementErr: storageErr}

	result, err := checkFixedWindow(context.Background(), "client", 1, 60, storage)
	require.Zero(t, result)
	require.ErrorIs(t, err, storageErr)
	require.ErrorContains(t, err, "failed to increment count")
}

func TestFixedWindowKey(t *testing.T) {
	require.Equal(t, "limiter:fixed_window:client:42", fixedWindowKey("client", 42))
}

func stableSecond(t *testing.T) {
	t.Helper()

	now := time.Now()
	untilNextSecond := time.Until(now.Truncate(time.Second).Add(time.Second))
	if untilNextSecond < 100*time.Millisecond {
		time.Sleep(untilNextSecond + 10*time.Millisecond)
	}
}

func seedStorageCount(t *testing.T, storage *stubStorage, key string, count int) {
	t.Helper()

	require.NoError(t, storage.Set(context.Background(), key, []byte(strconv.Itoa(count)), time.Minute))
}

func TestSlidingCounterAlgorithmAllowsUpToLimitWithoutPreviousWindow(t *testing.T) {
	const (
		limit  = 3
		window = 3600
	)

	ctx := context.Background()
	storage := &stubStorage{}

	for wantRemaining := limit - 1; wantRemaining >= 0; wantRemaining-- {
		result, err := checkSlidingWindowCounter(ctx, "client", limit, window, storage)
		require.NoError(t, err)
		require.True(t, result.allowed)
		require.Equal(t, limit, result.limit)
		require.Equal(t, wantRemaining, result.remaining)
		require.Zero(t, result.retryAfter)
		assertReset(t, result.reset, window)
	}

	result, err := checkSlidingWindowCounter(ctx, "client", limit, window, storage)
	require.NoError(t, err)
	require.False(t, result.allowed)
	require.Equal(t, limit, result.limit)
	require.Zero(t, result.remaining)
	require.Greater(t, result.retryAfter, 0)
	require.LessOrEqual(t, result.retryAfter, window)
	assertReset(t, result.reset, window)
}

func TestSlidingCounterAlgorithmUsesPreviousWindowCount(t *testing.T) {
	const (
		limit  = 10
		window = 1
	)

	stableSecond(t)
	currentWindowID := time.Now().Unix()
	storage := &stubStorage{}
	seedStorageCount(t, storage, slidingCounterKey("client", currentWindowID-1), 5)

	result, err := checkSlidingWindowCounter(context.Background(), "client", limit, window, storage)
	require.NoError(t, err)
	require.True(t, result.allowed)
	require.Equal(t, limit, result.limit)
	require.Equal(t, 4, result.remaining)
	require.Zero(t, result.retryAfter)
	require.Equal(t, (currentWindowID+1)*int64(time.Second), result.reset)
}

func TestSlidingCounterAlgorithmAllowsWeightedCountAtLimit(t *testing.T) {
	const (
		limit  = 5
		window = 1
	)

	stableSecond(t)
	currentWindowID := time.Now().Unix()
	storage := &stubStorage{}
	seedStorageCount(t, storage, slidingCounterKey("client", currentWindowID-1), limit-1)

	result, err := checkSlidingWindowCounter(context.Background(), "client", limit, window, storage)
	require.NoError(t, err)
	require.True(t, result.allowed)
	require.Zero(t, result.remaining)
}

func TestSlidingCounterAlgorithmDeniesWhenPreviousWindowExceedsLimit(t *testing.T) {
	const (
		limit  = 5
		window = 1
	)

	stableSecond(t)
	currentWindowID := time.Now().Unix()
	storage := &stubStorage{}
	seedStorageCount(t, storage, slidingCounterKey("client", currentWindowID-1), limit)

	result, err := checkSlidingWindowCounter(context.Background(), "client", limit, window, storage)
	require.NoError(t, err)
	require.False(t, result.allowed)
	require.Equal(t, limit, result.limit)
	require.Zero(t, result.remaining)
	require.Greater(t, result.retryAfter, 0)
	require.Equal(t, (currentWindowID+1)*int64(time.Second), result.reset)
}

func TestSlidingCounterAlgorithmZeroLimitDeniesFirstRequest(t *testing.T) {
	stableSecond(t)

	result, err := checkSlidingWindowCounter(context.Background(), "client", 0, 1, &stubStorage{})
	require.NoError(t, err)
	require.False(t, result.allowed)
	require.Zero(t, result.remaining)
}

func TestSlidingCounterAlgorithmStorageKeyAndTTL(t *testing.T) {
	const window = 1

	stableSecond(t)
	currentWindowID := time.Now().Unix()
	storage := &stubStorage{}

	result, err := checkSlidingWindowCounter(context.Background(), "client", 1, window, storage)
	require.NoError(t, err)
	require.True(t, result.allowed)
	require.Len(t, storage.keys, 1)
	require.Equal(t, slidingCounterKey("client", currentWindowID), storage.keys[0])
	require.Equal(t, 2*time.Second, storage.ttls[0])
	require.Equal(t, (currentWindowID+1)*int64(time.Second), result.reset)
	require.Zero(t, result.retryAfter)
}

func TestSlidingCounterAlgorithmIncrementError(t *testing.T) {
	storageErr := errors.New("storage unavailable")
	storage := &stubStorage{incrementErr: storageErr}

	result, err := checkSlidingWindowCounter(context.Background(), "client", 1, 1, storage)
	require.Zero(t, result)
	require.ErrorIs(t, err, storageErr)
	require.ErrorContains(t, err, "failed to increment count")
}

func TestSlidingCounterAlgorithmGetError(t *testing.T) {
	storageErr := errors.New("storage read failed")
	storage := &stubStorage{getErr: storageErr}

	result, err := checkSlidingWindowCounter(context.Background(), "client", 1, 1, storage)
	require.Zero(t, result)
	require.ErrorIs(t, err, storageErr)
	require.ErrorContains(t, err, "failed to get previous window count")
}

func TestSlidingCounterAlgorithmParseError(t *testing.T) {
	stableSecond(t)
	currentWindowID := time.Now().Unix()
	storage := &stubStorage{}
	require.NoError(t, storage.Set(
		context.Background(),
		slidingCounterKey("client", currentWindowID-1),
		[]byte("not-a-number"),
		time.Minute,
	))

	result, err := checkSlidingWindowCounter(context.Background(), "client", 10, 1, storage)
	require.Zero(t, result)
	require.ErrorContains(t, err, "failed to parse int value")
}

func TestSlidingCounterKey(t *testing.T) {
	require.Equal(t, "limiter:sliding_counter:client:42", slidingCounterKey("client", 42))
}

func TestWeightedPreviousCount(t *testing.T) {
	testCases := []struct {
		name     string
		previous int
		window   int
		elapsed  int
		want     int
	}{
		{name: "no previous requests", previous: 0, window: 60, elapsed: 20, want: 0},
		{name: "fractional weight rounds up", previous: 5, window: 60, elapsed: 20, want: 4},
		{name: "whole weight is unchanged", previous: 6, window: 60, elapsed: 30, want: 3},
		{name: "almost expired rounds up", previous: 1, window: 60, elapsed: 59, want: 1},
	}

	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			require.Equal(t, testCase.want, weightedPreviousCount(
				testCase.previous,
				testCase.window,
				testCase.elapsed,
			))
		})
	}
}

func assertSlidingLogReset(t *testing.T, reset int64, window int, before, after time.Time) {
	t.Helper()

	require.GreaterOrEqual(t, reset, before.Add(time.Duration(window)*time.Second).UnixNano())
	require.LessOrEqual(t, reset, after.Add(time.Duration(window)*time.Second).UnixNano())
}

func TestSlidingLogAlgorithmAllowsUpToLimit(t *testing.T) {
	const (
		limit  = 3
		window = 60
	)

	ctx := context.Background()
	storage := &stubStorage{}

	for wantRemaining := limit - 1; wantRemaining >= 0; wantRemaining-- {
		before := time.Now()
		result, err := checkSlidingWindowLog(ctx, "client", limit, window, storage)
		after := time.Now()

		require.NoError(t, err)
		require.True(t, result.allowed)
		require.Equal(t, limit, result.limit)
		require.Equal(t, wantRemaining, result.remaining)
		require.Zero(t, result.retryAfter)
		assertSlidingLogReset(t, result.reset, window, before, after)
	}
}

func TestSlidingLogAlgorithmDeniesAfterLimit(t *testing.T) {
	const (
		limit  = 2
		window = 60
	)

	ctx := context.Background()
	storage := &stubStorage{}

	for range limit {
		result, err := checkSlidingWindowLog(ctx, "client", limit, window, storage)
		require.NoError(t, err)
		require.True(t, result.allowed)
	}

	before := time.Now()
	result, err := checkSlidingWindowLog(ctx, "client", limit, window, storage)
	after := time.Now()

	require.NoError(t, err)
	require.False(t, result.allowed)
	require.Equal(t, limit, result.limit)
	require.Zero(t, result.remaining)
	require.Equal(t, window, result.retryAfter)
	assertSlidingLogReset(t, result.reset, window, before, after)

	// Denied requests are not logged.
	require.Len(t, storage.logs[slidingLogKey("client")], limit)
}

func TestSlidingLogAlgorithmRetryAfterUsesOldestTimestamp(t *testing.T) {
	const (
		limit  = 3
		window = 60
	)

	now := time.Now()
	storage := &stubStorage{
		logs: map[string][]time.Time{
			slidingLogKey("client"): {
				now.Add(-30 * time.Second),
				now.Add(-20 * time.Second),
				now.Add(-10 * time.Second),
			},
		},
	}

	result, err := checkSlidingWindowLog(context.Background(), "client", limit, window, storage)
	require.NoError(t, err)
	require.False(t, result.allowed)
	require.Equal(t, 30, result.retryAfter)
}

func TestSlidingLogAlgorithmZeroLimitDeniesFirstRequest(t *testing.T) {
	storage := &stubStorage{}

	result, err := checkSlidingWindowLog(context.Background(), "client", 0, 60, storage)
	require.NoError(t, err)
	require.False(t, result.allowed)
	require.Zero(t, result.remaining)
	require.Equal(t, 60, result.retryAfter)
	require.Empty(t, storage.logs[slidingLogKey("client")])
}

func TestSlidingLogAlgorithmZeroLimitNeverAllows(t *testing.T) {
	storage := &stubStorage{
		logs: map[string][]time.Time{
			slidingLogKey("client"): {time.Now().Add(-time.Second)},
		},
	}

	result, err := checkSlidingWindowLog(context.Background(), "client", 0, 60, storage)
	require.NoError(t, err)
	require.False(t, result.allowed)
	require.Equal(t, 60, result.retryAfter)
}

func TestSlidingLogAlgorithmIgnoresExpiredTimestamps(t *testing.T) {
	const (
		limit  = 1
		window = 1
	)

	storage := &stubStorage{
		logs: map[string][]time.Time{
			slidingLogKey("client"): {time.Now().Add(-2 * time.Second)},
		},
	}

	result, err := checkSlidingWindowLog(context.Background(), "client", limit, window, storage)
	require.NoError(t, err)
	require.True(t, result.allowed)
	require.Zero(t, result.remaining)
	require.Zero(t, result.retryAfter)
	require.Len(t, storage.logs[slidingLogKey("client")], 1)
}

func TestSlidingLogAlgorithmUsesNamespacedKey(t *testing.T) {
	storage := &stubStorage{}

	_, err := checkSlidingWindowLog(context.Background(), "client", 1, 60, storage)
	require.NoError(t, err)
	require.Contains(t, storage.logs, slidingLogKey("client"))
}

func TestSlidingLogAlgorithmStorageError(t *testing.T) {
	storageErr := errors.New("storage unavailable")
	storage := &stubStorage{countAndLogErr: storageErr}

	result, err := checkSlidingWindowLog(context.Background(), "client", 1, 60, storage)
	require.Zero(t, result)
	require.ErrorIs(t, err, storageErr)
	require.ErrorContains(t, err, "failed to count and log timestamp")
}

func TestSlidingLogKey(t *testing.T) {
	require.Equal(t, "limiter:sliding_log:client", slidingLogKey("client"))
}

func TestTokenBucketAlgorithmConsumesTokens(t *testing.T) {
	const capacity = 3

	ctx := context.Background()
	storage := &stubStorage{}

	for wantRemaining := capacity - 1; wantRemaining >= 0; wantRemaining-- {
		result, err := checkTokenBucket(ctx, "client", capacity, 0, storage)
		require.NoError(t, err)
		require.True(t, result.allowed)
		require.Equal(t, capacity, result.limit)
		require.Equal(t, wantRemaining, result.remaining)
		require.Zero(t, result.retryAfter)
		require.Zero(t, result.reset)
	}

	result, err := checkTokenBucket(ctx, "client", capacity, 0, storage)
	require.NoError(t, err)
	require.False(t, result.allowed)
	require.Equal(t, capacity, result.limit)
	require.Zero(t, result.remaining)
	require.Zero(t, result.retryAfter)
	require.Zero(t, result.reset)
}

func TestTokenBucketAlgorithmRefills(t *testing.T) {
	storage := &stubStorage{
		buckets: map[string]tokenBucket{
			tokenBucketKey("client"): {
				Tokens:     0,
				LastRefill: time.Now().Add(-2500 * time.Millisecond),
			},
		},
	}

	result, err := checkTokenBucket(context.Background(), "client", 2, 1, storage)
	require.NoError(t, err)
	require.True(t, result.allowed)
	require.Equal(t, 2, result.limit)
	require.Equal(t, 1, result.remaining)
	require.Zero(t, result.retryAfter)
	require.NotZero(t, result.reset)
}

func TestTokenBucketAlgorithmDeniesWhenEmpty(t *testing.T) {
	storage := &stubStorage{
		buckets: map[string]tokenBucket{
			tokenBucketKey("client"): {
				Tokens:     0,
				LastRefill: time.Now(),
			},
		},
	}

	before := time.Now()
	result, err := checkTokenBucket(context.Background(), "client", 2, 1, storage)
	after := time.Now()

	require.NoError(t, err)
	require.False(t, result.allowed)
	require.Equal(t, 2, result.limit)
	require.Zero(t, result.remaining)
	require.Equal(t, 1, result.retryAfter)
	require.Greater(t, result.reset, before.UnixNano())
	require.LessOrEqual(t, result.reset, after.Add(3*time.Second).UnixNano())
}

func TestTokenBucketAlgorithmZeroCapacityDenies(t *testing.T) {
	result, err := checkTokenBucket(context.Background(), "client", 0, 1, &stubStorage{})
	require.NoError(t, err)
	require.False(t, result.allowed)
	require.Zero(t, result.limit)
	require.Zero(t, result.remaining)
	require.Zero(t, result.retryAfter)
}

func TestTokenBucketAlgorithmUsesNamespacedKey(t *testing.T) {
	storage := &stubStorage{}

	_, err := checkTokenBucket(context.Background(), "client", 1, 1, storage)
	require.NoError(t, err)
	require.Equal(t, []string{tokenBucketKey("client")}, storage.takeTokenKeys)
}

func TestTokenBucketAlgorithmStorageError(t *testing.T) {
	storageErr := errors.New("storage unavailable")
	storage := &stubStorage{takeTokenErr: storageErr}

	result, err := checkTokenBucket(context.Background(), "client", 1, 1, storage)
	require.Zero(t, result)
	require.ErrorIs(t, err, storageErr)
	require.ErrorContains(t, err, "failed to take token")
}

func TestTokenBucketKey(t *testing.T) {
	require.Equal(t, "limiter:token_bucket:client", tokenBucketKey("client"))
}
