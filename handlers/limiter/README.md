# Rate limiter handler

Package `limiter` limits request rates per key. Register the handler returned by
`New` as middleware; each request is identified by a key, checked against the
configured algorithm, and either allowed to continue the chain or rejected with
`429 Too Many Requests`.

```go
app.UseAll(limiter.New())
```

By default, the key is the client's remote IP, the algorithm is a sliding window
counter, 5 requests are allowed per 60-second window, and state is kept in an
in-memory storage. The package also provides a token bucket algorithm for smooth
rate limiting with burst capacity.

The default storage is per process. It is not shared between instances and is
lost on restart. For multiple instances, use the built-in `RedisStorage` or
provide another shared `Storage`. See [Storage](#storage).

## Installation

```go
import "github.com/assaidy/moon/handlers/limiter"
```

## Quick start

Use the defaults: 5 requests per 60 seconds per client IP.

```go
app.UseAll(limiter.New())
```

Allow 100 requests per minute:

```go
app.UseAll(limiter.New(
    limiter.WithLimit(100),
    limiter.WithWindow(60),
))
```

Use a token bucket that allows bursts of 20 requests and refills 5 tokens per
second:

```go
app.UseAll(limiter.New(
    limiter.WithAlgorithm(limiter.AlgorithmTokenBucket),
    limiter.WithCapacity(20),
    limiter.WithRefillRate(5),
))
```

Limit by API key instead of IP:

```go
app.UseAll(limiter.New(
    limiter.WithKeyGenerator(func(ctx *moon.Context) (string, error) {
        return ctx.GetHeader("X-API-Key"), nil
    }),
))
```

Requests without the header share the empty key, so they are limited together.
Return an error from the generator only when the key cannot be derived; the
handler answers such a request with `500`, not `401`.

## How it works

For each request that is not skipped:

1. Derive a key with the configured key generator.
2. Derive only the parameters the selected algorithm uses: limit and window for
   the window algorithms, capacity and refill rate for the token bucket.
3. Run the algorithm against the key and the storage.
4. Write the rate limit headers, unless disabled.
5. Continue the chain when allowed; return `moon.ErrTooManyRequests` when denied.

A skipped request runs the chain with no key derived, no limit checked and no
rate limit headers. The predicate runs once per request, before any other work.

### Key generation

The default key generator uses the client's remote IP from `RemoteAddr`, with the
port removed. If `RemoteAddr` has no port, the value is used as-is.

The remote address is the direct peer address. Behind a reverse proxy or load
balancer, every request usually carries the proxy's address, so either configure
the proxy to preserve the client address or provide a generator that reads a
trusted forwarded header:

```go
app.UseAll(limiter.New(
    limiter.WithKeyGenerator(func(ctx *moon.Context) (string, error) {
        return ctx.GetHeader("X-Forwarded-For"), nil
    }),
))
```

Only trust forwarding headers when a trusted proxy sets them; clients can forge
them otherwise. For authenticated APIs, a stable per-user or per-API-key identity
is usually a better rate limiting key than an IP address shared by a NAT.

An empty key is valid and is limited like any other key. Returning an error fails
the request with `500 Internal Server Error`.

### Response headers

Unless disabled with `WithResponseHeaders(false)`, responses carry:

| Header                  | Value                                                                               |
| ----------------------- | ----------------------------------------------------------------------------------- |
| `X-RateLimit-Limit`     | `limit` for the window algorithms, `int(capacity)` for the token bucket.            |
| `X-RateLimit-Remaining` | Requests or tokens left. Zero on a denied request.                                  |
| `X-RateLimit-Reset`     | Unix timestamp in **nanoseconds** when the window ends or the bucket is full again. |
| `Retry-After`           | Integer seconds to wait, on denied requests only.                                   |

`X-RateLimit-Reset` uses nanoseconds, unlike the more common seconds-based
`X-RateLimit-Reset`. It is zero for a token bucket with a refill rate of zero,
because such a bucket never refills.

`Retry-After` is also zero on some denials, for example when a token bucket has a
zero refill rate or a capacity below one. In that case no token will ever become
available.

Headers are written before `ctx.Next()` runs, so they remain on the response even
if a downstream handler later returns an error. A skipped request, a key
generator error, a parameter function error or a storage error produces no rate
limit headers.

## Algorithms

Select an algorithm with `WithAlgorithm`. The window algorithms count each
request before checking it, so exactly `limit` requests are allowed per window.

| Algorithm                       | State                                  | Burst                            | Reset                              |
| ------------------------------- | -------------------------------------- | -------------------------------- | ---------------------------------- |
| `AlgorithmFixedWindow`          | One counter per fixed window.          | Up to `limit` at a boundary.     | At the next window boundary.       |
| `AlgorithmSlidingWindowLog`     | A timestamp log per key.               | Exact, no boundary burst.        | `window` after the request.        |
| `AlgorithmSlidingWindowCounter` | Two counters per key.                  | Approximate, smooths boundaries. | At the next fixed window boundary. |
| `AlgorithmTokenBucket`          | Tokens and a last-refill time per key. | Up to `capacity`.                | When the bucket is full again.     |

### Fixed window

The timeline is split into windows aligned to the Unix epoch, each `window`
seconds long. Every request increments the counter for the current window. The
response is denied once the counter exceeds `limit`.

This is the simplest and cheapest algorithm, but a client can send `limit`
requests at the end of one window and another `limit` at the start of the next,
producing a burst of up to twice the limit across the boundary.

`Reset` is computed from the time remaining until the next window boundary.
`Retry-After` is the number of whole seconds until that boundary.

### Sliding window log

The handler keeps the timestamps of allowed requests for each key. On every
request it discards timestamps older than `window` and allows the request when
fewer than `limit` timestamps remain.

This is exact: there is no fixed boundary and no burst beyond the limit. The cost
is memory proportional to `limit` per key, because every allowed timestamp is
stored.

`Reset` is `window` seconds after the request. `Retry-After` is the time until
the oldest timestamp leaves the window, rounded up to whole seconds.
A zero limit never allows a request, so it falls back to the full window.

### Sliding window counter

This is the default. It keeps a counter for the current fixed window and reads
the counter for the previous one. The previous count is weighted by how much of
it still overlaps the current window:

```text
weighted = ceil(previous * (window - elapsed) / window) + current
```

The request is denied when the weighted count exceeds `limit`. Rounding the
previous contribution up keeps the weighted total from undercounting usage. The
result is an approximation of a sliding log using constant memory per key: it
assumes previous requests are spread evenly across their window, and it smooths
the fixed-window boundary burst without storing every timestamp.

`Reset` is the end of the current fixed window. `Retry-After` is the number of
seconds until that boundary.

### Token bucket

A bucket holds up to `capacity` tokens and starts full. Every allowed request
consumes one token. Tokens are restored continuously at `refillRate` tokens per
second, capped at `capacity`. A request is denied when fewer than one token is
available.

The token bucket allows bursts of up to `capacity` requests followed by a
sustained rate of `refillRate` requests per second. Unlike the window algorithms,
it does not have a hard reset boundary.

- `capacity` may be fractional. A capacity below one denies every request
  without storing state.
- `refillRate` is tokens per second. Zero disables refilling, so the bucket
  allows `floor(capacity)` requests and then never recovers.
- A zero refill rate keeps the bucket state forever, because it never becomes
  equivalent to a full bucket.
- `X-RateLimit-Limit` is `int(capacity)` and `X-RateLimit-Remaining` is
  `int(tokens)`, so fractional values are truncated in the headers.
- `X-RateLimit-Reset` is when the bucket will be full again, or zero when the
  refill rate is zero.
- `Retry-After` is the time until at least one token is available, or zero when
  no token will ever become available.

The token bucket ignores `WithLimit`, `WithWindow`, `WithLimitFunc` and
`WithWindowFunc`. The window algorithms ignore `WithCapacity`,
`WithRefillRate`, `WithCapacityFunc` and `WithRefillRateFunc`. Only the
parameters used by the selected algorithm are derived.

### Choosing an algorithm

- **Fixed window** — cheapest; acceptable when occasional boundary bursts are
  harmless.
- **Sliding window log** — exact; use when strict limits matter and `limit` is
  modest, since memory grows with `limit`.
- **Sliding window counter** — a good default: constant memory, smoother than a
  fixed window, and only approximate near boundaries.
- **Token bucket** — use when you want a sustained rate with a controlled burst,
  such as protecting an upstream API.

## Configuration

All options are passed to `limiter.New`. Options are applied in order.

| Option | Default | Description |
| --- | --- | --- |
| `WithSkip(func(*moon.Context) bool)` | `nil` | Requests for which the predicate returns true bypass the limiter. |
| `WithKeyGenerator(func(*moon.Context) (string, error))` | client IP | Derives the rate limit key. Nil panics. |
| `WithLimit(int)` | `5` | Requests allowed per window for the window algorithms. Negative panics; zero denies all. |
| `WithLimitFunc(func(*moon.Context) (int, error))` | `nil` | Derives the limit per request, overriding `WithLimit`. |
| `WithWindow(int)` | `60` | Window length in seconds. Non-positive panics. |
| `WithWindowFunc(func(*moon.Context) (int, error))` | `nil` | Derives the window per request, overriding `WithWindow`. |
| `WithCapacity(float64)` | `60` | Token bucket capacity. Negative panics; zero denies all. |
| `WithCapacityFunc(func(*moon.Context) (float64, error))` | `nil` | Derives the capacity per request, overriding `WithCapacity`. |
| `WithRefillRate(float64)` | `1` | Tokens added per second. Negative panics; zero disables refilling. |
| `WithRefillRateFunc(func(*moon.Context) (float64, error))` | `nil` | Derives the refill rate per request, overriding `WithRefillRate`. |
| `WithAlgorithm(Algorithm)` | `AlgorithmSlidingWindowCounter` | Selects the algorithm. Invalid values panic. |
| `WithStorage(Storage)` | new `InMemoryStorage` | Persists rate limit state. Nil panics. |
| `WithResponseHeaders(bool)` | `true` | Writes the rate limit headers. |

### `WithSkip`

```go
app.UseAll(limiter.New(
    limiter.WithSkip(func(ctx *moon.Context) bool {
        return ctx.GetPath() == "/healthz"
    }),
))
```

A skipped request runs the chain with no key derived, no limit checked and no
headers. Skipping does not reset or consume any state.

For route-scoped limiting, `app.Use` with a prefix is usually clearer than a
skip predicate.

Default: `nil`.

### `WithKeyGenerator`

Sets the function that derives the rate limit key. It receives the request
context and returns a key or an error. An error fails the request with `500`.

The key is namespaced internally by the algorithm, so the same key does not
collide across algorithms. Custom keys are otherwise used as-is; trim and
normalize them yourself if that matters.

Do not return user-controlled data that changes on every request, such as a
random value or a full URL including a query string, unless you intend every
request to get a fresh bucket.

Default: the client's remote IP.

### `WithLimit` and `WithLimitFunc`

`WithLimit` sets the maximum requests per window for the window algorithms. A
negative limit panics. Zero is allowed and, with a window algorithm, denies every
request, which is useful to disable an endpoint temporarily.

`WithLimitFunc` derives the limit per request and overrides `WithLimit`:

```go
app.UseAll(limiter.New(
    limiter.WithAlgorithm(limiter.AlgorithmFixedWindow),
    limiter.WithWindow(60),
    limiter.WithLimitFunc(func(ctx *moon.Context) (int, error) {
        if ctx.GetHeader("X-API-Tier") == "pro" {
            return 1000, nil
        }
        return 60, nil
    }),
))
```

An error fails the request with `500`. A negative result logs a warning and falls
back to the configured `WithLimit` value. Zero is valid and denies every request.

Default: `5`, with no function.

### `WithWindow` and `WithWindowFunc`

`WithWindow` sets the window length in seconds for the window algorithms. It must
be positive; zero and negative values panic.

`WithWindowFunc` derives the window per request and overrides `WithWindow`. An
error fails the request with `500`; a non-positive result logs a warning and
falls back to `WithWindow`.

The window applies to the fixed window, sliding log and sliding counter
algorithms. The token bucket does not use it.

Default: `60`, with no function.

### `WithCapacity` and `WithCapacityFunc`

`WithCapacity` sets the maximum tokens held by the token bucket. It must be
non-negative. A capacity below one denies every request without storing state.

`WithCapacityFunc` derives the capacity per request and overrides `WithCapacity`.
An error fails the request with `500`; a negative result logs a warning and falls
back to `WithCapacity`.

Capacity allows fractional tokens. The `X-RateLimit-Limit` header truncates it to
an integer.

Default: `60`, with no function.

### `WithRefillRate` and `WithRefillRateFunc`

`WithRefillRate` sets the number of tokens added per second. It must be
non-negative. Zero disables refilling: the bucket allows `floor(capacity)`
requests and then never recovers.

`WithRefillRateFunc` derives the refill rate per request and overrides
`WithRefillRate`. An error fails the request with `500`; a negative result logs a
warning and falls back to `WithRefillRate`.

Fractional rates are allowed, for example `0.5` for one token every two seconds.

Default: `1`, with no function.

### `WithAlgorithm`

```go
limiter.New(limiter.WithAlgorithm(limiter.AlgorithmSlidingWindowLog))
```

Selects the rate limiting algorithm. The available values are:

```go
limiter.AlgorithmFixedWindow
limiter.AlgorithmSlidingWindowLog
limiter.AlgorithmSlidingWindowCounter
limiter.AlgorithmTokenBucket
```

An invalid value panics when the option is applied.

Default: `limiter.AlgorithmSlidingWindowCounter`.

### `WithStorage`

Sets the storage used to persist rate limit state. A nil storage panics.

When omitted, `New` creates a new `InMemoryStorage` and starts its cleanup
goroutine. That goroutine runs for the life of the process; there is no handle to
stop it because the storage is private to the handler.

Pass your own storage when you need shared state, a custom lifetime, metrics or
persistence:

```go
storage := limiter.NewInMemoryStorage()

app.OnPreServerStart(func(*moon.DependencyContainer) {
    storage.StartCleanup(30 * time.Second)
})
app.OnPostServerShutdown(func(*moon.DependencyContainer) {
    storage.StopCleanup()
})

app.UseAll(limiter.New(limiter.WithStorage(storage)))
```

The hooks tie cleanup to the application lifecycle and run after services have
started, so a custom storage can also read dependencies there. See
[Hooks](../../README.md#hooks) for the full lifecycle.

Use [Redis storage](#redis-storage) instead when several app instances must
share rate limit state.

Default: a new `InMemoryStorage` with cleanup started.

### `WithResponseHeaders`

Controls whether `X-RateLimit-Limit`, `X-RateLimit-Remaining`,
`X-RateLimit-Reset` and, on denials, `Retry-After` are written.

It does not change enforcement; disabling headers only hides them from clients.

Default: `true`.

## Dynamic limits

The `*Func` options are evaluated once per request, before the algorithm runs.
They are useful for tiered quotas, per-tenant configuration or limits stored in a
database.

All four functions follow the same contract:

| Result | Behavior |
| --- | --- |
| `(value, nil)` | Value used for this request. |
| `(invalid, nil)` | A warning is logged and the configured static default is used. |
| `(_, err)` | The request fails with `500 Internal Server Error`. |

An error is for infrastructure failures, such as an unavailable configuration
store. Do not use an error to deny a request; return an invalid value to fall
back, or set the limit to zero to deny.

Only the functions used by the selected algorithm are called. With the token
bucket, a `WithLimitFunc` is never invoked, and with a window algorithm a
`WithCapacityFunc` is never invoked.

```go
app.UseAll(limiter.New(
    limiter.WithAlgorithm(limiter.AlgorithmTokenBucket),
    limiter.WithCapacityFunc(func(ctx *moon.Context) (float64, error) {
        tier := ctx.GetLocal[string]("tier")
        switch tier {
        case "pro":
            return 100, nil
        case "free":
            return 10, nil
        default:
            return -1, nil // logged, then WithCapacity is used
        }
    }),
    limiter.WithRefillRateFunc(func(ctx *moon.Context) (float64, error) {
        return 10, nil
    }),
))
```

## Storage

`Storage` is the interface the algorithms use. Implementations must be safe for
concurrent use and must implement each operation atomically:

```go
type Storage interface {
    Set(ctx context.Context, key string, value []byte, ttl time.Duration) error
    Get(ctx context.Context, key string) ([]byte, error)
    Increment(ctx context.Context, key string, ttl time.Duration) (int, error)
    CountAndLogTimestamp(ctx context.Context, key string, max int, ttl time.Duration) (TimestampLogResult, error)
    TakeToken(ctx context.Context, key string, capacity, refillRate float64) (float64, bool, error)
}

type TimestampLogResult struct {
    Count  int
    Logged bool
    Oldest time.Time
}
```

- `Set` stores a value and replaces any existing one. A negative `ttl` means the
  entry does not expire.
- `Get` returns `(nil, nil)` when the key is missing or expired.
- `Increment` atomically adds one and returns the new value. A missing or expired
  key starts at one.
- `CountAndLogTimestamp` atomically removes timestamps older than `ttl`, then
  appends the current time when fewer than `max` remain. It returns the count,
  whether the current timestamp was logged, and the oldest timestamp still in the
  window. The oldest timestamp lets callers compute when the next request can be
  allowed.
- `TakeToken` atomically refills a token bucket and consumes one token when
  available. A missing or expired bucket starts full.

Atomicity matters. Implementing `Increment` or `TakeToken` as a read followed by
a write allows concurrent requests to exceed the limit, because two requests can
read the same value before either writes it back.

### In-memory storage

`InMemoryStorage` is the default. It is safe for concurrent use, supports TTLs,
and drops expired entries lazily when they are accessed.

```go
storage := limiter.NewInMemoryStorage()

app.OnPreServerStart(func(*moon.DependencyContainer) {
    storage.StartCleanup() // optional background cleanup, every minute by default
})
app.OnPostServerShutdown(func(*moon.DependencyContainer) {
    storage.StopCleanup()
})
```

`StartCleanup` accepts an optional interval:

```go
storage.StartCleanup(10 * time.Second)
```

The interval must be positive; more than one interval panics. Cleanup may be
started and stopped more than once. Calling `StartCleanup` while cleanup is
already running is a no-op, and `StopCleanup` is a no-op when cleanup is not
running.

In-memory state is local to one process. Multiple instances each enforce their
own limits, and all state is lost on restart. Use Redis storage or another
shared `Storage` implementation when limits must be global.

### Redis storage

`RedisStorage` is the built-in shared `Storage`. It keeps rate limit state in
Redis, so every app instance using the same Redis server enforces the same
limits.

Create it with `NewRedisStorage`, then call `SetClient` before the handler uses
it. When the Redis client comes from a service, set it in `OnPreServerStart`,
which runs after services have started:

```go
storage := limiter.NewRedisStorage()

app.OnPreServerStart(func(dependencies *moon.DependencyContainer) {
    storage.SetClient(dependencies.Get[*redis.Client]())
})

app.UseAll(limiter.New(limiter.WithStorage(storage)))
```

`SetClient` must be called before the storage is used.

### Custom distributed storage

A custom shared storage implementation must preserve the same atomicity
guarantees and the same TTL semantics. For example, an `Increment` should use an
atomic increment with expiry, and `TakeToken` should run as a single atomic
operation.

State keys are internal to the package and namespaced by algorithm. Do not rely
on their format across versions; use the exported `Storage` methods only.

If you implement cleanup for shared storage, remember that a zero-refill token
bucket never expires by design. Such keys are kept forever unless you provide a
retention policy of your own.

## Examples

### Per-route limits

Use `app.Use` to limit only a prefix:

```go
app.Use("/api", limiter.New(
    limiter.WithLimit(100),
    limiter.WithWindow(60),
))

app.Use("/login", limiter.New(
    limiter.WithAlgorithm(limiter.AlgorithmTokenBucket),
    limiter.WithCapacity(5),
    limiter.WithRefillRate(0.1),
))
```

Register the middleware before the routes it should protect: `app.Use` applies
to routes registered after the call.

### Tiered API keys

```go
func tierLimit(ctx *moon.Context) (int, error) {
    switch key := ctx.GetHeader("X-API-Key"); key {
    case "free-key":
        return 60, nil
    case "pro-key":
        return 1000, nil
    default:
        return 0, nil // unknown key: deny all
    }
}

app.UseAll(limiter.New(
    limiter.WithAlgorithm(limiter.AlgorithmSlidingWindowCounter),
    limiter.WithWindow(3600),
    limiter.WithKeyGenerator(func(ctx *moon.Context) (string, error) {
        return ctx.GetHeader("X-API-Key"), nil
    }),
    limiter.WithLimitFunc(tierLimit),
))
```

### Allow a short burst

A token bucket of capacity 30, refilling 2 tokens per second, allows an initial
burst of 30 requests and then a sustained rate of 2 requests per second:

```go
app.UseAll(limiter.New(
    limiter.WithAlgorithm(limiter.AlgorithmTokenBucket),
    limiter.WithCapacity(30),
    limiter.WithRefillRate(2),
))
```

### Deny everything temporarily

Zero limits are valid and deny every request:

```go
app.UseAll(limiter.New(
    limiter.WithAlgorithm(limiter.AlgorithmFixedWindow),
    limiter.WithLimit(0),
))
```

A token bucket with capacity zero behaves the same. Switching back restores
service; state from the zero-capacity period is not stored for the token bucket.

### Skip health checks and metrics

```go
app.UseAll(limiter.New(
    limiter.WithSkip(func(ctx *moon.Context) bool {
        switch ctx.GetPath() {
        case "/healthz", "/readyz", "/metrics":
            return true
        default:
            return false
        }
    }),
))
```

### Use with a custom logger

The handler logs warnings through the application logger when a derived value is
invalid. Configure the logger on the app:

```go
app := moon.New(moon.WithLogger(logger))
app.UseAll(limiter.New(
    limiter.WithLimitFunc(func(*moon.Context) (int, error) {
        return -1, nil // warning, then the configured limit is used
    }),
))
```

## Security and operations

- **Rate limiting is not authentication.** It limits volume; it does not prove
  identity or grant access. Keep authentication and authorization in place.
- **Choose a meaningful key.** The remote IP is shared by clients behind NAT and
  may be the proxy address. Prefer a user or API-key identity when available.
- **Trust forwarding headers carefully.** `X-Forwarded-For` is client-controlled
  unless a trusted proxy overwrites it. Do not use it directly on an
  internet-facing server.
- **Cap key cardinality.** Every distinct key consumes memory. A generator that
  includes a random value or the full URL can grow storage without bound. Cleanup
  removes expired entries, but zero-refill token buckets never expire.
- **Do not rely on headers for enforcement.** Headers are advisory information
  for clients. Enforcement happens on the server, and a client can send anything.
- **Pick limits from measured traffic.** Too low a limit rejects legitimate
  bursts; too high a limit lets a single client exhaust downstream capacity.
- **Use a shared store for multiple instances.** Per-process limits multiply with
  the number of instances. A shared store needs atomic operations.
- **Rate-limit expensive paths separately.** Login, search and export endpoints
  often need stricter limits than the rest of the API.
- **Return `429` with a useful `Retry-After`.** The handler does this
  automatically. Clients should honor it, but do not assume they will.
- **Watch memory for the sliding log.** Its state grows with `limit` per key.
  Prefer the sliding counter for high limits or high-cardinality keys.
- **Test your limits under concurrency.** A non-atomic custom `Storage` can allow
  more requests than configured when several arrive at once.

## API reference

```go
func New(options ...Option) moon.Handler

type Option func(*options)

type Algorithm int8

const (
    AlgorithmFixedWindow Algorithm = iota
    AlgorithmSlidingWindowLog
    AlgorithmSlidingWindowCounter
    AlgorithmTokenBucket
)

type Storage interface {
    Set(ctx context.Context, key string, value []byte, ttl time.Duration) error
    Get(ctx context.Context, key string) ([]byte, error)
    Increment(ctx context.Context, key string, ttl time.Duration) (int, error)
    CountAndLogTimestamp(ctx context.Context, key string, max int, ttl time.Duration) (TimestampLogResult, error)
    TakeToken(ctx context.Context, key string, capacity, refillRate float64) (float64, bool, error)
}

type TimestampLogResult struct {
    Count  int
    Logged bool
    Oldest time.Time
}

type InMemoryStorage struct { /* ... */ }

func NewInMemoryStorage() *InMemoryStorage
func (s *InMemoryStorage) StartCleanup(d ...time.Duration)
func (s *InMemoryStorage) StopCleanup()

type RedisStorage struct { /* ... */ }

func NewRedisStorage() *RedisStorage
func (s *RedisStorage) SetClient(client *redis.Client)
```

Options:

```go
func WithSkip(f func(*moon.Context) bool) Option
func WithKeyGenerator(f func(*moon.Context) (string, error)) Option
func WithLimit(i int) Option
func WithLimitFunc(f func(*moon.Context) (int, error)) Option
func WithWindow(i int) Option
func WithWindowFunc(f func(*moon.Context) (int, error)) Option
func WithCapacity(f float64) Option
func WithCapacityFunc(f func(*moon.Context) (float64, error)) Option
func WithRefillRate(f float64) Option
func WithRefillRateFunc(f func(*moon.Context) (float64, error)) Option
func WithAlgorithm(a Algorithm) Option
func WithStorage(s Storage) Option
func WithResponseHeaders(b bool) Option
```

## Limitations

- The default storage is in-memory, per process and not durable. It is not shared
  between instances or preserved across restarts. Use `RedisStorage` for shared
  state.
- `RedisStorage` depends on a reachable Redis server. Storage errors fail
  requests instead of falling back to in-memory state.
- The handler only enforces limits. It does not authenticate clients, block
  abusive accounts, or produce audit logs.
- The sliding window counter is an approximation. Its weighted count truncates
  integers and can differ slightly from an exact sliding log.
- The sliding window log stores one timestamp per allowed request, so memory per
  key grows with the limit.
- The token bucket uses floating-point tokens. Very large capacities or very
  small refill rates lose precision over time.
- Header values are integers. Fractional token bucket capacities and token counts
  are truncated in `X-RateLimit-Limit` and `X-RateLimit-Remaining`.
- `X-RateLimit-Reset` is a Unix timestamp in nanoseconds, not seconds.
- `Retry-After` is always an integer number of seconds, and it can be zero on a
  denial when no token will ever become available.
- The handler does not inspect `Forwarded` or `X-Forwarded-For`; the default key
  is the direct peer address.
- There is no built-in quota reset schedule, billing integration or per-key
  administrative API.
- Zero-refill token buckets never expire, so their state remains until removed by
  a custom storage policy.
- Limits are enforced per handler instance. Registering the same handler on
  multiple apps is safe, but separate `New` calls do not share state unless they
  share a `Storage`.
