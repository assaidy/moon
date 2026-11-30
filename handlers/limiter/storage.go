package limiter

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/assaidy/moon"
)

type Storage interface {
	Set(ctx context.Context, key string, value []byte, ttl time.Duration) error
	Get(ctx context.Context, key string) ([]byte, error)
	Increment(ctx context.Context, key string, ttl time.Duration) (int, error)
}

var _ Storage = (*InMemoryStorage)(nil)

// InMemoryStorage is an in-memory [Storage] whose expired-item cleanup can be
// started and stopped explicitly.
type InMemoryStorage struct {
	items map[string]inMemoryStorageItem
	mu    sync.RWMutex

	cleanupMu       sync.Mutex
	cleanupStop     chan struct{}
	cleanupStopDone chan struct{}
}

type inMemoryStorageItem struct {
	value     []byte
	expiresAt time.Time
}

func (me inMemoryStorageItem) expired() bool {
	return !me.expiresAt.IsZero() && !time.Now().Before(me.expiresAt)
}

func NewInMemoryStorage() *InMemoryStorage {
	return &InMemoryStorage{
		items: make(map[string]inMemoryStorageItem),
	}
}

// Get implements [Storage].
func (me *InMemoryStorage) Get(ctx context.Context, key string) ([]byte, error) {
	me.mu.RLock()
	item, ok := me.items[key]
	me.mu.RUnlock()

	if !ok || item.expired() {
		return nil, nil
	}
	return slices.Clone(item.value), nil
}

// Set implements [Storage].
func (me *InMemoryStorage) Set(ctx context.Context, key string, value []byte, ttl time.Duration) error {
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
func (me *InMemoryStorage) Increment(ctx context.Context, key string, ttl time.Duration) (int, error) {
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

func (me *InMemoryStorage) StartCleanup(d ...time.Duration) {
	tick := time.Minute
	if n := len(d); n > 0 {
		moon.Assert(n == 1, "cleanup accepts at most one interval")
		moon.Assert(d[0] > 0, "cleanup interval must be > 0")
		tick = d[0]
	}

	me.cleanupMu.Lock()
	defer me.cleanupMu.Unlock()

	if me.cleanupStop != nil {
		return
	}

	stop := make(chan struct{})
	done := make(chan struct{})
	me.cleanupStop = stop
	me.cleanupStopDone = done

	go func() {
		defer close(done)

		ticker := time.NewTicker(tick)
		defer ticker.Stop()

		for {
			select {
			case <-stop:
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
	}()
}

func (me *InMemoryStorage) StopCleanup() {
	me.cleanupMu.Lock()
	defer me.cleanupMu.Unlock()

	if me.cleanupStop == nil {
		return
	}

	stop := me.cleanupStop
	done := me.cleanupStopDone
	me.cleanupStop = nil
	me.cleanupStopDone = nil

	close(stop)
	<-done
}
