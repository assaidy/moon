package limiter

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

type stubStorage struct {
	setErr       error
	getErr       error
	incrementErr error
	closeErr     error

	count int
	keys  []string
	ttls  []time.Duration
}

func (me *stubStorage) Set(context.Context, string, []byte, time.Duration) error {
	return me.setErr
}

func (me *stubStorage) Get(context.Context, string) ([]byte, error) {
	return nil, me.getErr
}

func (me *stubStorage) Increment(_ context.Context, key string, ttl time.Duration) (int, error) {
	if me.incrementErr != nil {
		return 0, me.incrementErr
	}

	me.count++
	me.keys = append(me.keys, key)
	me.ttls = append(me.ttls, ttl)
	return me.count, nil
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
