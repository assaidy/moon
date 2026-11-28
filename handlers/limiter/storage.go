package limiter

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"sync"
	"time"
)

type Storage interface {
	Set(ctx context.Context, key string, value []byte, ttl time.Duration) error
	Get(ctx context.Context, key string) ([]byte, error)
	Increment(ctx context.Context, key string, ttl time.Duration) (int, error)
	Close() error
}

type inMemoryStorage struct {
	items map[string]inMemoryStorageItem
	mu    sync.RWMutex
	stop  chan struct{}
	done  chan struct{}
}

type inMemoryStorageItem struct {
	value     []byte
	expiresAt time.Time
}

func (me inMemoryStorageItem) expired() bool {
	return !me.expiresAt.IsZero() && !time.Now().Before(me.expiresAt)
}

func NewInMemoryStorage() Storage {
	storage := &inMemoryStorage{
		items: make(map[string]inMemoryStorageItem),
		stop:  make(chan struct{}),
		done:  make(chan struct{}),
	}
	go storage.startCleanupWorker()
	return storage
}

// Get implements [Storage].
func (me *inMemoryStorage) Get(ctx context.Context, key string) ([]byte, error) {
	me.mu.RLock()
	item, ok := me.items[key]
	me.mu.RUnlock()

	if !ok || item.expired() {
		return nil, nil
	}
	return slices.Clone(item.value), nil
}

// Set implements [Storage].
func (me *inMemoryStorage) Set(ctx context.Context, key string, value []byte, ttl time.Duration) error {
	if key == "" || len(value) == 0 {
		return nil
	}
	var expiresAt time.Time
	if ttl > 0 {
		expiresAt = time.Now().Add(ttl)
	}

	me.mu.Lock()
	me.items[key] = inMemoryStorageItem{value: slices.Clone(value), expiresAt: expiresAt}
	me.mu.Unlock()
	return nil
}

// Increment implements [Storage].
func (me *inMemoryStorage) Increment(ctx context.Context, key string, ttl time.Duration) (int, error) {
	if key == "" {
		return 0, nil
	}
	var expiresAt time.Time
	if ttl > 0 {
		expiresAt = time.Now().Add(ttl)
	}

	me.mu.Lock()
	defer me.mu.Unlock()

	item, ok := me.items[key]
	if !ok || item.expired() {
		me.items[key] = inMemoryStorageItem{value: []byte("1"), expiresAt: expiresAt}
		return 1, nil
	}

	intValue, err := strconv.Atoi(string(item.value))
	if err != nil {
		return 0, fmt.Errorf("failed to parse int value: %w", err)
	}
	me.items[key] = inMemoryStorageItem{value: []byte(strconv.Itoa(intValue + 1)), expiresAt: expiresAt}
	return intValue + 1, nil
}

// Close implements [Storage].
func (me *inMemoryStorage) Close() error {
	close(me.stop)
	<-me.done
	return nil
}

func (me *inMemoryStorage) startCleanupWorker() {
	defer close(me.done)

	ticker := time.NewTicker(1 * time.Minute)
	defer ticker.Stop()

	for {
		select {
		case <-me.stop:
			return
		case <-ticker.C:
			me.mu.Lock()
			for key, item := range me.items {
				if item.expired() {
					delete(me.items, key)
				}
			}
			me.mu.Unlock()
		}
	}
}
