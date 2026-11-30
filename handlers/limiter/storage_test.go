package limiter

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func newTestStorage(t *testing.T) *InMemoryStorage {
	t.Helper()
	return NewInMemoryStorage()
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

func inMemoryItemExists(storage *InMemoryStorage, key string) bool {
	storage.mu.RLock()
	defer storage.mu.RUnlock()

	_, ok := storage.items[key]
	return ok
}

func TestInMemoryStorageCleanupRemovesExpiredItems(t *testing.T) {
	ctx := context.Background()
	storage := NewInMemoryStorage()
	t.Cleanup(storage.StopCleanup)
	storage.StartCleanup(5 * time.Millisecond)

	require.NoError(t, storage.Set(ctx, "expired1", []byte("value"), 20*time.Millisecond))
	require.NoError(t, storage.Set(ctx, "expired2", []byte("value"), 20*time.Millisecond))
	require.NoError(t, storage.Set(ctx, "fresh", []byte("value"), time.Minute))

	require.Eventually(t, func() bool {
		return !inMemoryItemExists(storage, "expired1") && !inMemoryItemExists(storage, "expired2")
	}, time.Second, 5*time.Millisecond)

	require.True(t, inMemoryItemExists(storage, "fresh"))
}

func TestInMemoryStorageCleanupStopsRemovingItems(t *testing.T) {
	ctx := context.Background()
	storage := NewInMemoryStorage()
	t.Cleanup(storage.StopCleanup)

	storage.StartCleanup(5 * time.Millisecond)
	storage.StopCleanup()

	require.NoError(t, storage.Set(ctx, "key", []byte("value"), 10*time.Millisecond))
	time.Sleep(30 * time.Millisecond)

	require.True(t, inMemoryItemExists(storage, "key"))
}

func TestInMemoryStorageCleanupCanRestart(t *testing.T) {
	ctx := context.Background()
	storage := NewInMemoryStorage()
	t.Cleanup(storage.StopCleanup)

	storage.StopCleanup()
	storage.StartCleanup(5 * time.Millisecond)
	storage.StartCleanup(5 * time.Millisecond)
	storage.StopCleanup()
	storage.StopCleanup()

	storage.StartCleanup(5 * time.Millisecond)
	require.NoError(t, storage.Set(ctx, "key", []byte("value"), 20*time.Millisecond))

	require.Eventually(t, func() bool {
		return !inMemoryItemExists(storage, "key")
	}, time.Second, 5*time.Millisecond)

	storage.StopCleanup()
}

func TestInMemoryStorageStopCleanupWithoutStartDoesNotBlock(t *testing.T) {
	storage := NewInMemoryStorage()

	done := make(chan struct{})
	go func() {
		storage.StopCleanup()
		close(done)
	}()

	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("StopCleanup blocked when cleanup was not started")
	}
}

func TestInMemoryStorageStartCleanupValidation(t *testing.T) {
	storage := NewInMemoryStorage()
	t.Cleanup(storage.StopCleanup)

	require.Panics(t, func() { storage.StartCleanup(0) })
	require.Panics(t, func() { storage.StartCleanup(-time.Second) })
	require.Panics(t, func() { storage.StartCleanup(time.Second, time.Second) })

	require.NotPanics(t, func() {
		storage.StartCleanup()
		storage.StopCleanup()
	})
}
