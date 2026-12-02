package limiter

import (
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"sync"
	"time"
	"uuid"

	"github.com/assaidy/moon"
	"github.com/redis/go-redis/v9"
)

// Storage persists the state used by the rate limiting algorithms.
// Implementations must be safe for concurrent use.
type Storage interface {
	// Set stores value under key, replacing any existing value. The entry
	// expires after ttl; a negative ttl means it does not expire.
	Set(ctx context.Context, key string, value []byte, ttl time.Duration) error

	// Get returns the value stored under key. It returns (nil, nil) when the
	// key is missing or its entry has expired.
	Get(ctx context.Context, key string) ([]byte, error)

	// Increment atomically adds one to the integer stored under key and returns
	// the new value. A missing or expired key starts at one. The entry expires
	// after ttl; a negative ttl means it does not expire.
	Increment(ctx context.Context, key string, ttl time.Duration) (int, error)

	// CountAndLogTimestamp atomically removes timestamps older than ttl and,
	// when fewer than max remain, appends the current time as a new timestamp.
	// ttl is the sliding window length. The result reports the count within the
	// window and the oldest timestamp, which callers can use to compute when
	// the next request will be allowed.
	CountAndLogTimestamp(ctx context.Context, key string, max int, ttl time.Duration) (TimestampLogResult, error)

	// TakeToken atomically refills the token bucket stored under key and, when
	// at least one token is available, consumes one. capacity is the maximum
	// number of tokens the bucket holds and refillRate is the number of tokens
	// added per second; neither may be negative. A missing or expired bucket
	// starts full.
	//
	// A capacity below one never allows a token, and a zero refillRate disables
	// refilling, so the bucket is consumed once and then never refills.
	//
	// It returns the number of tokens remaining and whether one was consumed.
	// The bucket is refilled and kept up to date even when no token is taken.
	TakeToken(ctx context.Context, key string, capacity, refillRate float64) (float64, bool, error)
}

// TimestampLogResult reports the state of a sliding-window timestamp log after
// [Storage.CountAndLogTimestamp] runs.
type TimestampLogResult struct {
	// Count is the number of timestamps within the window. It includes the
	// current timestamp when Logged is true.
	Count int

	// Logged reports whether the current time was appended to the log.
	Logged bool

	// Oldest is the oldest timestamp within the window, or the zero time when
	// the log is empty.
	Oldest time.Time
}

var (
	_ Storage = (*InMemoryStorage)(nil)
	_ Storage = (*RedisStorage)(nil)
)

// InMemoryStorage is an in-memory [Storage].
//
// Expired entries are skipped lazily when accessed. They can also be removed
// periodically by starting [InMemoryStorage.StartCleanup], which runs a
// background goroutine until [InMemoryStorage.StopCleanup] is called. Cleanup
// is optional and may be started and stopped multiple times.
//
// The zero value is not usable; construct one with [NewInMemoryStorage].
// InMemoryStorage is safe for concurrent use.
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

// NewInMemoryStorage returns an empty [InMemoryStorage]. Cleanup is not
// started; call [InMemoryStorage.StartCleanup] to remove expired entries
// periodically.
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
	if ttl >= 0 {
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
	if ttl >= 0 {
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

// CountAndLogTimestamp implements [Storage].
func (me *InMemoryStorage) CountAndLogTimestamp(ctx context.Context, key string, max int, ttl time.Duration) (TimestampLogResult, error) {
	me.mu.Lock()
	defer me.mu.Unlock()

	var timestamps []time.Time
	if e := me.items[key]; len(e.value) > 0 && !e.expired() {
		if err := json.Unmarshal(e.value, &timestamps); err != nil {
			return TimestampLogResult{}, err
		}
	}

	now := time.Now()
	start := now.Add(-ttl)

	filtered := timestamps[:0] // reuse memory
	for _, timestamp := range timestamps {
		if timestamp.After(start) {
			filtered = append(filtered, timestamp)
		}
	}

	if len(filtered) >= max {
		result := TimestampLogResult{Count: len(filtered)}
		if len(filtered) > 0 {
			result.Oldest = filtered[0]
		}
		return result, nil
	}

	filtered = append(filtered, now)

	value, err := json.Marshal(filtered)
	if err != nil {
		return TimestampLogResult{}, err
	}

	me.items[key] = inMemoryStorageItem{
		value:     value,
		expiresAt: now.Add(ttl),
	}

	return TimestampLogResult{
		Count:  len(filtered),
		Logged: true,
		Oldest: filtered[0],
	}, nil
}

type tokenBucket struct {
	Tokens     float64   `json:"tokens"`
	LastRefill time.Time `json:"last_refill"`
}

// TakeToken implements [Storage].
func (me *InMemoryStorage) TakeToken(ctx context.Context, key string, capacity, refillRate float64) (float64, bool, error) {
	if capacity < 0 || refillRate < 0 {
		return 0, false, fmt.Errorf("capacity and refill rate cannot be negative")
	}
	if capacity < 1 {
		// The bucket can never hold a whole token, so no request is allowed.
		return 0, false, nil
	}

	me.mu.Lock()
	defer me.mu.Unlock()

	now := time.Now()
	bucket := tokenBucket{Tokens: capacity, LastRefill: now}
	if item, ok := me.items[key]; ok && !item.expired() && len(item.value) > 0 {
		if err := json.Unmarshal(item.value, &bucket); err != nil {
			return 0, false, fmt.Errorf("failed to unmarshal token bucket: %w", err)
		}
	}

	if elapsed := now.Sub(bucket.LastRefill).Seconds(); elapsed > 0 && refillRate > 0 {
		bucket.Tokens = min(capacity, bucket.Tokens+elapsed*refillRate)
	} else {
		bucket.Tokens = min(capacity, bucket.Tokens)
	}
	bucket.LastRefill = now

	allowed := bucket.Tokens >= 1
	if allowed {
		bucket.Tokens--
	}

	value, err := json.Marshal(bucket)
	if err != nil {
		return 0, false, fmt.Errorf("failed to marshal token bucket: %w", err)
	}

	// With a zero refill rate the bucket never recovers, so its state must be
	// kept forever. Otherwise keep it until it refills back to capacity, at
	// which point expiring it is equivalent to keeping it.
	var expiresAt time.Time
	if refillRate > 0 {
		ttl := time.Duration((capacity - bucket.Tokens) / refillRate * float64(time.Second))
		ttl = max(0, ttl)
		expiresAt = now.Add(ttl)
	}

	me.items[key] = inMemoryStorageItem{value: value, expiresAt: expiresAt}
	return bucket.Tokens, allowed, nil
}

// StartCleanup starts a background goroutine that periodically removes expired
// entries. The optional d is the interval between runs and must be positive;
// when omitted, [time.Minute] is used.
//
// Calling StartCleanup while cleanup is already running is a no-op. Cleanup may
// be restarted after [InMemoryStorage.StopCleanup]. It panics if more than one
// interval is provided or the interval is not positive.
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

// StopCleanup stops the goroutine started by
// [InMemoryStorage.StartCleanup] and waits for it to exit. It is a no-op when
// cleanup is not running.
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

type RedisStorage struct {
	client *redis.Client
}

func NewRedisStorage() *RedisStorage {
	return &RedisStorage{}
}

func (me *RedisStorage) SetClient(client *redis.Client) {
	me.client = client
}

// Set implements [Storage].
func (me *RedisStorage) Set(ctx context.Context, key string, value []byte, ttl time.Duration) error {
	if key == "" {
		return nil
	}
	if ttl == 0 {
		return nil
	}
	if ttl < 0 {
		ttl = 0
	}
	return me.client.Set(ctx, key, value, ttl).Err()
}

// Get implements [Storage].
func (me *RedisStorage) Get(ctx context.Context, key string) ([]byte, error) {
	if key == "" {
		return nil, nil
	}
	result, err := me.client.Get(ctx, key).Result()
	if errors.Is(err, redis.Nil) {
		return nil, nil
	}
	return []byte(result), err
}

// Increment implements [Storage].
func (me *RedisStorage) Increment(ctx context.Context, key string, ttl time.Duration) (int, error) {
	if key == "" {
		return 0, nil
	}
	if ttl == 0 {
		return 1, nil
	}

	ttlMs := int64(-1)
	if ttl > 0 {
		ttlMs = ttl.Milliseconds()
	}

	result, err := incrementScript.Run(ctx, me.client, []string{key}, ttlMs).Int()
	if err != nil {
		return 0, err
	}
	return result, nil
}

var incrementScript = redis.NewScript(`
	local value = redis.call("incr", KEYS[1])
	local ttl = tonumber(ARGV[1])
	if ttl < 0 then
		redis.call("PERSIST", KEYS[1])
	else
		redis.call("PEXPIRE", KEYS[1], ttl)
	end
	return value
`)

// CountAndLogTimestamp implements [Storage].
func (me *RedisStorage) CountAndLogTimestamp(ctx context.Context, key string, max int, ttl time.Duration) (TimestampLogResult, error) {
	ttlMicro := ttl.Microseconds()
	if ttl > 0 && ttl%time.Microsecond != 0 {
		ttlMicro++
	}
	ttlMs := ttl.Milliseconds()
	if ttl > 0 && ttl%time.Millisecond != 0 {
		ttlMs++
	}

	result, err := countAndLogTimestampScript.Run(
		ctx,
		me.client,
		[]string{key},
		max,
		ttlMicro,
		uuid.New().String(),
		ttlMs,
	).Int64Slice()
	if err != nil {
		return TimestampLogResult{}, err
	}

	logResult := TimestampLogResult{
		Count:  int(result[0]),
		Logged: result[1] == 1,
	}
	if result[2] != 0 {
		logResult.Oldest = time.UnixMicro(result[2])
	}
	return logResult, nil
}

var countAndLogTimestampScript = redis.NewScript(`
	local key = KEYS[1]
	local max = tonumber(ARGV[1])
	local ttlMicro = tonumber(ARGV[2])
	local member = ARGV[3]
	local ttlMs = ARGV[4]

	-- get the current Redis server time in microseconds.
	local time = redis.call("TIME")
	local now = tonumber(time[1]) * 1000000 + tonumber(time[2])
	local start = now - ttlMicro

	-- remove timestamps outside the sliding window.
	redis.call("ZREMRANGEBYSCORE", key, "-inf", start)

	-- check the number of timestamps remaining.
	local count = redis.call("ZCARD", key)
	if count >= max then
		local oldest = redis.call("ZRANGE", key, 0, 0, "WITHSCORES")
		local oldestTimestamp = 0
		if #oldest > 0 then
			oldestTimestamp = tonumber(oldest[2])
		end
		return {count, 0, oldestTimestamp}
	end

	-- log the current timestamp.
	redis.call("ZADD", key, now, member)

	-- refresh the key expiration.
	redis.call("PEXPIRE", key, ttlMs)

	-- retrieve the oldest timestamp.
	local oldest = redis.call("ZRANGE", key, 0, 0, "WITHSCORES")

	return {count+1, 1, tonumber(oldest[2])}
`)

// TakeToken implements [Storage].
func (me *RedisStorage) TakeToken(ctx context.Context, key string, capacity float64, refillRate float64) (float64, bool, error) {
	if capacity < 0 || refillRate < 0 {
		return 0, false, fmt.Errorf("capacity and refill rate cannot be negative")
	}
	if capacity < 1 {
		// The bucket can never hold a whole token, so no request is allowed.
		return 0, false, nil
	}

	result, err := takeTokenScript.Run(ctx, me.client, []string{key}, capacity, refillRate).Slice()
	if err != nil {
		return 0, false, err
	}
	if len(result) != 2 {
		return 0, false, fmt.Errorf("unexpected token bucket result length: %d", len(result))
	}

	value, ok := result[0].(string)
	if !ok {
		return 0, false, fmt.Errorf("unexpected token bucket value type: %T", result[0])
	}
	tokens, err := strconv.ParseFloat(value, 64)
	if err != nil {
		return 0, false, fmt.Errorf("failed to parse token bucket value: %w", err)
	}

	allowed, ok := result[1].(int64)
	if !ok {
		return 0, false, fmt.Errorf("unexpected token bucket allowed type: %T", result[1])
	}
	return tokens, allowed == 1, nil
}

var takeTokenScript = redis.NewScript(`
	local key = KEYS[1]
	local capacity = tonumber(ARGV[1])
	local refillRate = tonumber(ARGV[2])

	-- get the current Redis server time in microseconds.
	local time = redis.call("TIME")
	local now = tonumber(time[1]) * 1000000 + tonumber(time[2])

	local tokens = capacity
	local lastRefill = now
	local stored = redis.call("HMGET", key, "tokens", "last_refill")
	if stored[1] and stored[2] then
		tokens = tonumber(stored[1])
		lastRefill = tonumber(stored[2])
		if not tokens or not lastRefill then
			return redis.error_reply("invalid token bucket state")
		end
	end

	if refillRate > 0 and now > lastRefill then
		tokens = math.min(capacity, tokens + (now - lastRefill) / 1000000 * refillRate)
	else
		tokens = math.min(capacity, tokens)
	end

	local allowed = 0
	if tokens >= 1 then
		tokens = tokens - 1
		allowed = 1
	end

	redis.call("HSET", key, "tokens", string.format("%.17g", tokens), "last_refill", now)

	-- with a zero refill rate the bucket never recovers, so its state must be
	-- kept forever. otherwise keep it until it refills back to capacity, at
	-- which point expiring it is equivalent to keeping it.
	if refillRate > 0 then
		local ttlMs = math.ceil((capacity - tokens) / refillRate * 1000)
		if ttlMs < 1 then
			ttlMs = 1
		end
		redis.call("PEXPIRE", key, ttlMs)
	else
		redis.call("PERSIST", key)
	end

	return {string.format("%.17g", tokens), allowed}
`)

// TODO: add postgres storage
