package limiter

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func newTestStorage(t *testing.T) Storage {
	t.Helper()

	storage := NewInMemoryStorage()
	t.Cleanup(func() {
		require.NoError(t, storage.Close())
	})
	return storage
}

func TestInMemoryStorageSetAndGet(t *testing.T) {
	ctx := context.Background()
	storage := newTestStorage(t)

	require.NoError(t, storage.Set(ctx, "key", []byte("value"), time.Minute))

	value, err := storage.Get(ctx, "key")
	require.NoError(t, err)
	require.Equal(t, []byte("value"), value)

	value[0] = 'X'
	stored, err := storage.Get(ctx, "key")
	require.NoError(t, err)
	require.Equal(t, []byte("value"), stored)

	missing, err := storage.Get(ctx, "missing")
	require.NoError(t, err)
	require.Nil(t, missing)
}

func TestInMemoryStorageSetIgnoresEmptyInput(t *testing.T) {
	ctx := context.Background()
	storage := newTestStorage(t)

	require.NoError(t, storage.Set(ctx, "", []byte("value"), time.Minute))
	require.NoError(t, storage.Set(ctx, "key", nil, time.Minute))

	value, err := storage.Get(ctx, "key")
	require.NoError(t, err)
	require.Nil(t, value)
}

func TestInMemoryStorageExpiresItems(t *testing.T) {
	ctx := context.Background()
	storage := newTestStorage(t)

	require.NoError(t, storage.Set(ctx, "key", []byte("value"), 20*time.Millisecond))

	require.Eventually(t, func() bool {
		value, err := storage.Get(ctx, "key")
		return err == nil && value == nil
	}, time.Second, 5*time.Millisecond)
}

func TestInMemoryStorageIncrement(t *testing.T) {
	ctx := context.Background()
	storage := newTestStorage(t)

	for want := 1; want <= 3; want++ {
		got, err := storage.Increment(ctx, "key", time.Minute)
		require.NoError(t, err)
		require.Equal(t, want, got)
	}

	value, err := storage.Get(ctx, "key")
	require.NoError(t, err)
	require.Equal(t, "3", string(value))
}

func TestInMemoryStorageIncrementMissingKey(t *testing.T) {
	ctx := context.Background()
	storage := newTestStorage(t)

	got, err := storage.Increment(ctx, "missing", time.Minute)
	require.NoError(t, err)
	require.Equal(t, 1, got)
}

func TestInMemoryStorageIncrementExpiredKey(t *testing.T) {
	ctx := context.Background()
	storage := newTestStorage(t)

	got, err := storage.Increment(ctx, "key", 20*time.Millisecond)
	require.NoError(t, err)
	require.Equal(t, 1, got)

	got, err = storage.Increment(ctx, "key", 20*time.Millisecond)
	require.NoError(t, err)
	require.Equal(t, 2, got)

	require.Eventually(t, func() bool {
		value, err := storage.Get(ctx, "key")
		return err == nil && value == nil
	}, time.Second, 5*time.Millisecond)

	got, err = storage.Increment(ctx, "key", time.Minute)
	require.NoError(t, err)
	require.Equal(t, 1, got)
}

func TestInMemoryStorageIncrementInvalidValue(t *testing.T) {
	ctx := context.Background()
	storage := newTestStorage(t)

	require.NoError(t, storage.Set(ctx, "key", []byte("not-a-number"), time.Minute))

	_, err := storage.Increment(ctx, "key", time.Minute)
	require.ErrorContains(t, err, "failed to parse int value")
}

func TestInMemoryStorageIncrementEmptyKey(t *testing.T) {
	ctx := context.Background()
	storage := newTestStorage(t)

	got, err := storage.Increment(ctx, "", time.Minute)
	require.NoError(t, err)
	require.Zero(t, got)
}

func TestInMemoryStorageConcurrentIncrement(t *testing.T) {
	ctx := context.Background()
	storage := newTestStorage(t)

	const workers = 100
	var wg sync.WaitGroup
	errs := make(chan error, workers)

	for range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := storage.Increment(ctx, "key", time.Minute); err != nil {
				errs <- err
			}
		}()
	}

	wg.Wait()
	close(errs)
	for err := range errs {
		require.NoError(t, err)
	}

	value, err := storage.Get(ctx, "key")
	require.NoError(t, err)
	require.Equal(t, "100", string(value))
}

func TestInMemoryStorageClose(t *testing.T) {
	storage := NewInMemoryStorage()
	require.NoError(t, storage.Close())
}
