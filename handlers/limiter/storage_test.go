package limiter

import (
	"context"
	"encoding/json/v2"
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

func TestInMemoryStorageZeroTTLExpiresImmediately(t *testing.T) {
	ctx := context.Background()
	storage := newTestStorage(t)

	require.NoError(t, storage.Set(ctx, "key", []byte("value"), 0))

	value, err := storage.Get(ctx, "key")
	require.NoError(t, err)
	require.Nil(t, value)

	got, err := storage.Increment(ctx, "counter", 0)
	require.NoError(t, err)
	require.Equal(t, 1, got)

	// The entry expired immediately, so the next increment starts over.
	got, err = storage.Increment(ctx, "counter", 0)
	require.NoError(t, err)
	require.Equal(t, 1, got)
}

func TestInMemoryStorageNegativeTTLNeverExpires(t *testing.T) {
	ctx := context.Background()
	storage := newTestStorage(t)

	require.NoError(t, storage.Set(ctx, "key", []byte("value"), -time.Second))

	value, err := storage.Get(ctx, "key")
	require.NoError(t, err)
	require.Equal(t, []byte("value"), value)

	for want := 1; want <= 2; want++ {
		got, err := storage.Increment(ctx, "counter", -time.Second)
		require.NoError(t, err)
		require.Equal(t, want, got)
	}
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

func TestInMemoryStorageCountAndLogTimestamp(t *testing.T) {
	ctx := context.Background()
	storage := newTestStorage(t)

	const max = 3
	for want := 1; want <= max; want++ {
		count, logged, err := storage.CountAndLogTimestamp(ctx, "key", max, time.Minute)
		require.NoError(t, err)
		require.True(t, logged)
		require.Equal(t, want, count)
	}

	count, logged, err := storage.CountAndLogTimestamp(ctx, "key", max, time.Minute)
	require.NoError(t, err)
	require.False(t, logged)
	require.Equal(t, max, count)

	// Denied requests must not be logged.
	value, err := storage.Get(ctx, "key")
	require.NoError(t, err)
	var timestamps []time.Time
	require.NoError(t, json.Unmarshal(value, &timestamps))
	require.Len(t, timestamps, max)
}

func TestInMemoryStorageCountAndLogTimestampDropsExpired(t *testing.T) {
	ctx := context.Background()
	storage := newTestStorage(t)

	value, err := json.Marshal([]time.Time{time.Now().Add(-2 * time.Minute)})
	require.NoError(t, err)
	storage.items["key"] = inMemoryStorageItem{
		value:     value,
		expiresAt: time.Now().Add(time.Minute),
	}

	count, logged, err := storage.CountAndLogTimestamp(ctx, "key", 1, time.Minute)
	require.NoError(t, err)
	require.True(t, logged)
	require.Equal(t, 1, count)
}

func TestInMemoryStorageCountAndLogTimestampInvalidValue(t *testing.T) {
	ctx := context.Background()
	storage := newTestStorage(t)

	storage.items["key"] = inMemoryStorageItem{
		value:     []byte("not-json"),
		expiresAt: time.Now().Add(time.Minute),
	}

	count, logged, err := storage.CountAndLogTimestamp(ctx, "key", 1, time.Minute)
	require.Zero(t, count)
	require.False(t, logged)
	require.Error(t, err)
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
