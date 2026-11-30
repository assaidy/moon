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
	closeErr       error

	values map[string][]byte
	logs   map[string][]time.Time
	keys   []string
	ttls   []time.Duration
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

func (me *stubStorage) CountAndLogTimestamp(_ context.Context, key string, max int, ttl time.Duration) (int, bool, error) {
	if me.countAndLogErr != nil {
		return 0, false, me.countAndLogErr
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
		return len(filtered), false, nil
	}

	filtered = append(filtered, now)
	me.logs[key] = filtered
	return len(filtered), true, nil
}

func (me *stubStorage) Close() error {
	return me.closeErr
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
	algorithm := NewFixedWindowAlgorithm()

	for wantRemaining := limit - 1; wantRemaining >= 0; wantRemaining-- {
		result, err := algorithm.Check(ctx, "client", limit, window, storage)
		require.NoError(t, err)
		require.True(t, result.Allowed)
		require.Equal(t, limit, result.Limit)
		require.Equal(t, wantRemaining, result.Remaining)
		require.Zero(t, result.RetryAfter)
		assertReset(t, result.Reset, window)
	}
}

func TestFixedWindowAlgorithmDeniesAfterLimit(t *testing.T) {
	const (
		limit  = 2
		window = 60
	)

	ctx := context.Background()
	storage := &stubStorage{}
	algorithm := NewFixedWindowAlgorithm()

	for range limit {
		result, err := algorithm.Check(ctx, "client", limit, window, storage)
		require.NoError(t, err)
		require.True(t, result.Allowed)
	}

	result, err := algorithm.Check(ctx, "client", limit, window, storage)
	require.NoError(t, err)
	require.False(t, result.Allowed)
	require.Equal(t, limit, result.Limit)
	require.Zero(t, result.Remaining)
	require.Greater(t, result.RetryAfter, 0)
	require.LessOrEqual(t, result.RetryAfter, window)
	assertReset(t, result.Reset, window)
}

func TestFixedWindowAlgorithmZeroLimitDeniesFirstRequest(t *testing.T) {
	ctx := context.Background()
	storage := &stubStorage{}
	algorithm := NewFixedWindowAlgorithm()

	result, err := algorithm.Check(ctx, "client", 0, 60, storage)
	require.NoError(t, err)
	require.False(t, result.Allowed)
	require.Zero(t, result.Remaining)
}

func TestFixedWindowAlgorithmStorageKeyAndTTL(t *testing.T) {
	const window = 60

	ctx := context.Background()
	storage := &stubStorage{}
	algorithm := NewFixedWindowAlgorithm()

	windowIdBefore := time.Now().Unix() / int64(window)
	result, err := algorithm.Check(ctx, "client", 1, window, storage)
	windowIdAfter := time.Now().Unix() / int64(window)
	require.NoError(t, err)
	require.True(t, result.Allowed)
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
	algorithm := NewFixedWindowAlgorithm()

	result, err := algorithm.Check(context.Background(), "client", 1, 60, storage)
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
	algorithm := NewSlidingCounterAlgorithm()

	for wantRemaining := limit - 1; wantRemaining >= 0; wantRemaining-- {
		result, err := algorithm.Check(ctx, "client", limit, window, storage)
		require.NoError(t, err)
		require.True(t, result.Allowed)
		require.Equal(t, limit, result.Limit)
		require.Equal(t, wantRemaining, result.Remaining)
		require.Zero(t, result.RetryAfter)
		assertReset(t, result.Reset, window)
	}

	result, err := algorithm.Check(ctx, "client", limit, window, storage)
	require.NoError(t, err)
	require.False(t, result.Allowed)
	require.Equal(t, limit, result.Limit)
	require.Zero(t, result.Remaining)
	require.Greater(t, result.RetryAfter, 0)
	require.LessOrEqual(t, result.RetryAfter, window)
	assertReset(t, result.Reset, window)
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

	result, err := NewSlidingCounterAlgorithm().Check(context.Background(), "client", limit, window, storage)
	require.NoError(t, err)
	require.True(t, result.Allowed)
	require.Equal(t, limit, result.Limit)
	require.Equal(t, 4, result.Remaining)
	require.Zero(t, result.RetryAfter)
	require.Equal(t, (currentWindowID+1)*int64(time.Second), result.Reset)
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

	result, err := NewSlidingCounterAlgorithm().Check(context.Background(), "client", limit, window, storage)
	require.NoError(t, err)
	require.True(t, result.Allowed)
	require.Zero(t, result.Remaining)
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

	result, err := NewSlidingCounterAlgorithm().Check(context.Background(), "client", limit, window, storage)
	require.NoError(t, err)
	require.False(t, result.Allowed)
	require.Equal(t, limit, result.Limit)
	require.Zero(t, result.Remaining)
	require.Greater(t, result.RetryAfter, 0)
	require.Equal(t, (currentWindowID+1)*int64(time.Second), result.Reset)
}

func TestSlidingCounterAlgorithmZeroLimitDeniesFirstRequest(t *testing.T) {
	stableSecond(t)

	result, err := NewSlidingCounterAlgorithm().Check(context.Background(), "client", 0, 1, &stubStorage{})
	require.NoError(t, err)
	require.False(t, result.Allowed)
	require.Zero(t, result.Remaining)
}

func TestSlidingCounterAlgorithmStorageKeyAndTTL(t *testing.T) {
	const window = 1

	stableSecond(t)
	currentWindowID := time.Now().Unix()
	storage := &stubStorage{}

	result, err := NewSlidingCounterAlgorithm().Check(context.Background(), "client", 1, window, storage)
	require.NoError(t, err)
	require.True(t, result.Allowed)
	require.Len(t, storage.keys, 1)
	require.Equal(t, slidingCounterKey("client", currentWindowID), storage.keys[0])
	require.Equal(t, 2*time.Second, storage.ttls[0])
	require.Equal(t, (currentWindowID+1)*int64(time.Second), result.Reset)
	require.Zero(t, result.RetryAfter)
}

func TestSlidingCounterAlgorithmIncrementError(t *testing.T) {
	storageErr := errors.New("storage unavailable")
	storage := &stubStorage{incrementErr: storageErr}

	result, err := NewSlidingCounterAlgorithm().Check(context.Background(), "client", 1, 1, storage)
	require.Zero(t, result)
	require.ErrorIs(t, err, storageErr)
	require.ErrorContains(t, err, "failed to increment count")
}

func TestSlidingCounterAlgorithmGetError(t *testing.T) {
	storageErr := errors.New("storage read failed")
	storage := &stubStorage{getErr: storageErr}

	result, err := NewSlidingCounterAlgorithm().Check(context.Background(), "client", 1, 1, storage)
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

	result, err := NewSlidingCounterAlgorithm().Check(context.Background(), "client", 10, 1, storage)
	require.Zero(t, result)
	require.ErrorContains(t, err, "failed to parse int value")
}

func TestSlidingCounterKey(t *testing.T) {
	require.Equal(t, "limiter:sliding_counter:client:42", slidingCounterKey("client", 42))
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
	algorithm := NewSlidingLogAlgorithm()

	for wantRemaining := limit - 1; wantRemaining >= 0; wantRemaining-- {
		before := time.Now()
		result, err := algorithm.Check(ctx, "client", limit, window, storage)
		after := time.Now()

		require.NoError(t, err)
		require.True(t, result.Allowed)
		require.Equal(t, limit, result.Limit)
		require.Equal(t, wantRemaining, result.Remaining)
		require.Zero(t, result.RetryAfter)
		assertSlidingLogReset(t, result.Reset, window, before, after)
	}
}

func TestSlidingLogAlgorithmDeniesAfterLimit(t *testing.T) {
	const (
		limit  = 2
		window = 60
	)

	ctx := context.Background()
	storage := &stubStorage{}
	algorithm := NewSlidingLogAlgorithm()

	for range limit {
		result, err := algorithm.Check(ctx, "client", limit, window, storage)
		require.NoError(t, err)
		require.True(t, result.Allowed)
	}

	before := time.Now()
	result, err := algorithm.Check(ctx, "client", limit, window, storage)
	after := time.Now()

	require.NoError(t, err)
	require.False(t, result.Allowed)
	require.Equal(t, limit, result.Limit)
	require.Zero(t, result.Remaining)
	require.Equal(t, window, result.RetryAfter)
	assertSlidingLogReset(t, result.Reset, window, before, after)

	// Denied requests are not logged.
	require.Len(t, storage.logs[slidingLogKey("client")], limit)
}

func TestSlidingLogAlgorithmZeroLimitDeniesFirstRequest(t *testing.T) {
	storage := &stubStorage{}

	result, err := NewSlidingLogAlgorithm().Check(context.Background(), "client", 0, 60, storage)
	require.NoError(t, err)
	require.False(t, result.Allowed)
	require.Zero(t, result.Remaining)
	require.Equal(t, 60, result.RetryAfter)
	require.Empty(t, storage.logs[slidingLogKey("client")])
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

	result, err := NewSlidingLogAlgorithm().Check(context.Background(), "client", limit, window, storage)
	require.NoError(t, err)
	require.True(t, result.Allowed)
	require.Zero(t, result.Remaining)
	require.Zero(t, result.RetryAfter)
	require.Len(t, storage.logs[slidingLogKey("client")], 1)
}

func TestSlidingLogAlgorithmUsesNamespacedKey(t *testing.T) {
	storage := &stubStorage{}

	_, err := NewSlidingLogAlgorithm().Check(context.Background(), "client", 1, 60, storage)
	require.NoError(t, err)
	require.Contains(t, storage.logs, slidingLogKey("client"))
}

func TestSlidingLogAlgorithmStorageError(t *testing.T) {
	storageErr := errors.New("storage unavailable")
	storage := &stubStorage{countAndLogErr: storageErr}

	result, err := NewSlidingLogAlgorithm().Check(context.Background(), "client", 1, 60, storage)
	require.Zero(t, result)
	require.ErrorIs(t, err, storageErr)
	require.ErrorContains(t, err, "failed to count and log timestamp")
}

func TestSlidingLogKey(t *testing.T) {
	require.Equal(t, "limiter:sliding_log:client", slidingLogKey("client"))
}
