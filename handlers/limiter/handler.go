// Package limiter provides a handler that limits request rates per key.
// Register the handler returned by [New] as a middleware:
//
//	app.UseAll(limiter.New(
//		limiter.WithLimit(100),
//		limiter.WithWindow(60),
//	))
//
// Each request is identified by a key produced by [WithKeyGenerator], by
// default the client's remote IP, and is passed to the configured [Algorithm].
// Denied requests are answered with [moon.ErrTooManyRequests]; allowed requests
// continue the chain. By default, a sliding-counter algorithm allows 5 requests
// per 60-second window and state is kept in an in-memory storage.
//
// Responses carry X-RateLimit-Limit, X-RateLimit-Remaining and
// X-RateLimit-Reset headers, and denied responses also carry Retry-After.
// Headers can be disabled with [WithResponseHeaders].
//
// Choose a different algorithm with [WithAlgorithm]:
//
//	limiter.New(limiter.WithAlgorithm(limiter.AlgorithmSlidingWindowLog))
//
// The token bucket algorithm is tuned with [WithCapacity] and [WithRefillRate].
// Provide a custom storage implementation with [WithStorage].
package limiter

import (
	"fmt"
	"net"
	"strconv"

	"github.com/assaidy/moon"
)

// New returns a handler built from sensible defaults, customized by the given
// options, then register the returned handler in the chain:
//
//	app.UseAll(limiter.New())
//	app.UseAll(limiter.New(limiter.WithLimit(100), limiter.WithWindow(60)))
//
// Each request is identified by a key (see [WithKeyGenerator]) and passed to
// the configured [Algorithm]. Allowed requests run the chain; denied requests
// are answered with [moon.ErrTooManyRequests]. When response headers are
// enabled, the result is written to X-RateLimit-Limit, X-RateLimit-Remaining
// and X-RateLimit-Reset, plus Retry-After on denials.
//
// Defaults: limit 5, window 60 seconds, keyed by the client's remote IP,
// [AlgorithmSlidingWindowCounter], a new [InMemoryStorage] with cleanup
// started, and response headers enabled. The token bucket defaults to a
// capacity of 60 and a refill rate of one token per second.
func New(opts ...Option) moon.Handler {
	options := options{
		limit:        5,
		window:       60,
		capacity:     60,
		refillRate:   1,
		keyGenerator: defaultKeyGenerator,
		algorithm:    AlgorithmSlidingWindowCounter,
		sendHeaders:  true,
	}
	for _, opt := range opts {
		opt(&options)
	}
	if options.storage == nil {
		ims := NewInMemoryStorage()
		ims.StartCleanup()
		options.storage = ims
	}

	return func(ctx *moon.Context) error {
		if options.skip != nil && options.skip(ctx) {
			return ctx.Next()
		}

		key, err := options.keyGenerator(ctx)
		if err != nil {
			return moon.ErrInternalServerError.WithDetails(err)
		}

		result, err := checkRateLimit(ctx, key, options)
		if err != nil {
			return moon.ErrInternalServerError.WithDetails(err)
		}

		if options.sendHeaders {
			setResponseHeaders(ctx, result)
		}

		if !result.allowed {
			return moon.ErrTooManyRequests
		}

		return ctx.Next()
	}
}

func setResponseHeaders(ctx *moon.Context, result result) {
	ctx.SetHeader("X-RateLimit-Limit", strconv.Itoa(result.limit))
	ctx.SetHeader("X-RateLimit-Remaining", strconv.Itoa(result.remaining))
	ctx.SetHeader("X-RateLimit-Reset", strconv.FormatInt(result.reset, 10))
	if !result.allowed {
		ctx.SetHeader("Retry-After", strconv.Itoa(result.retryAfter))
	}
}

// options holds the configuration of the handler returned by [New]. All fields
// are private; pass [Option]s to [New] to configure it.
type options struct {
	skip           func(*moon.Context) bool
	keyGenerator   func(*moon.Context) (string, error)
	limit          int
	limitFunc      func(*moon.Context) (int, error)
	window         int
	windowFunc     func(*moon.Context) (int, error)
	capacity       float64
	capacityFunc   func(*moon.Context) (float64, error)
	refillRate     float64
	refillRateFunc func(*moon.Context) (float64, error)
	algorithm      Algorithm
	storage        Storage
	sendHeaders    bool
}

// Option configures the handler returned by [New]. Pass them to [New]:
//
//	app.UseAll(limiter.New(limiter.WithLimit(100), limiter.WithWindow(60)))
type Option func(opts *options)

// WithSkip bypasses the limiter for requests where f returns true. The chain
// still runs: no key is derived, no limit is checked, and no rate limit headers
// are set. Pass it to [New].
//
// Default: nil (nothing is skipped).
func WithSkip(f func(*moon.Context) bool) Option {
	return func(opts *options) {
		opts.skip = f
	}
}

// WithKeyGenerator sets the function deriving the rate limit key from a
// request. An error fails the request with [moon.ErrInternalServerError]. It
// panics if f is nil. Pass it to [New].
//
// Default: the client's remote IP.
func WithKeyGenerator(f func(*moon.Context) (string, error)) Option {
	moon.Assert(f != nil, "key generator func cannot be nil")
	return func(opts *options) {
		opts.keyGenerator = f
	}
}

func defaultKeyGenerator(ctx *moon.Context) (string, error) {
	remote := ctx.GetRemoteAddress()
	ip, _, err := net.SplitHostPort(remote)
	if err != nil {
		ip = remote // fallback if RemoteAddr doesn't contain a port
	}
	return ip, nil
}

// WithLimit sets the maximum number of requests allowed per window. It panics
// on a negative limit. Pass it to [New].
//
// Default: 5.
func WithLimit(i int) Option {
	moon.Assert(i >= 0)
	return func(opts *options) {
		opts.limit = i
	}
}

// WithLimitFunc sets a function deriving the limit per request, overriding
// [WithLimit]. An error fails the request with [moon.ErrInternalServerError]; a
// negative result logs a warning and falls back to [WithLimit]. Pass it to
// [New].
//
// Default: nil (disabled; [WithLimit] is used).
func WithLimitFunc(f func(*moon.Context) (int, error)) Option {
	return func(opts *options) {
		opts.limitFunc = f
	}
}

// WithWindow sets the length of the rate limit window in seconds. It panics on
// a non-positive window. Pass it to [New].
//
// Default: 60.
func WithWindow(i int) Option {
	moon.Assert(i > 0)
	return func(opts *options) {
		opts.window = i
	}
}

// WithWindowFunc sets a function deriving the window in seconds per request,
// overriding [WithWindow]. An error fails the request with
// [moon.ErrInternalServerError]; a non-positive result logs a warning and falls
// back to [WithWindow]. Pass it to [New].
//
// Default: nil (disabled; [WithWindow] is used).
func WithWindowFunc(f func(*moon.Context) (int, error)) Option {
	return func(opts *options) {
		opts.windowFunc = f
	}
}

// WithCapacity sets the maximum number of tokens held by the token bucket when
// [WithAlgorithm] selects [AlgorithmTokenBucket]. It panics on a negative
// capacity. Pass it to [New].
//
// Default: 60.
func WithCapacity(f float64) Option {
	moon.Assert(f >= 0)
	return func(opts *options) {
		opts.capacity = f
	}
}

// WithCapacityFunc sets a function deriving the token bucket capacity per
// request, overriding [WithCapacity]. An error fails the request with
// [moon.ErrInternalServerError]; a negative result logs a warning and falls
// back to [WithCapacity]. Pass it to [New].
//
// Default: nil (disabled; [WithCapacity] is used).
func WithCapacityFunc(f func(*moon.Context) (float64, error)) Option {
	return func(opts *options) {
		opts.capacityFunc = f
	}
}

// WithRefillRate sets the number of tokens added to the token bucket per
// second when [WithAlgorithm] selects [AlgorithmTokenBucket]. A zero rate
// never refills the bucket. It panics on a negative rate. Pass it to [New].
//
// Default: 1.
func WithRefillRate(f float64) Option {
	moon.Assert(f >= 0)
	return func(opts *options) {
		opts.refillRate = f
	}
}

// WithRefillRateFunc sets a function deriving the token bucket refill rate per
// request, overriding [WithRefillRate]. An error fails the request with
// [moon.ErrInternalServerError]; a negative result logs a warning and falls
// back to [WithRefillRate]. Pass it to [New].
//
// Default: nil (disabled; [WithRefillRate] is used).
func WithRefillRateFunc(f func(*moon.Context) (float64, error)) Option {
	return func(opts *options) {
		opts.refillRateFunc = f
	}
}

// WithAlgorithm sets the algorithm deciding whether a request is allowed. It
// panics on an invalid algorithm. Pass it to [New].
//
// Default: [AlgorithmSlidingWindowCounter].
func WithAlgorithm(a Algorithm) Option {
	moon.Assert(a.isValid(), "invalid algorithm")
	return func(opts *options) {
		opts.algorithm = a
	}
}

// WithStorage sets the [Storage] used to persist rate limit state. It panics if
// s is nil. Pass it to [New].
//
// Default: a new [InMemoryStorage] whose cleanup is started when [New] is
// called.
func WithStorage(s Storage) Option {
	moon.Assert(s != nil, "storage cannot be nil")
	return func(opts *options) {
		opts.storage = s
	}
}

// WithResponseHeaders controls whether rate limit headers are written on
// responses: X-RateLimit-Limit, X-RateLimit-Remaining and X-RateLimit-Reset,
// plus Retry-After on denials. Pass it to [New].
//
// Default: true.
func WithResponseHeaders(b bool) Option {
	return func(opts *options) {
		opts.sendHeaders = b
	}
}

func checkRateLimit(ctx *moon.Context, key string, options options) (result, error) {
	if options.algorithm == AlgorithmTokenBucket {
		capacity, refillRate, err := getCapacityAndRefillRate(ctx, options)
		if err != nil {
			return result{}, err
		}
		return checkTokenBucket(ctx, key, capacity, refillRate, options.storage)
	}

	limit, window, err := getLimitAndWindow(ctx, options)
	if err != nil {
		return result{}, err
	}

	switch options.algorithm {
	case AlgorithmFixedWindow:
		return checkFixedWindow(ctx, key, limit, window, options.storage)
	case AlgorithmSlidingWindowLog:
		return checkSlidingWindowLog(ctx, key, limit, window, options.storage)
	case AlgorithmSlidingWindowCounter:
		return checkSlidingWindowCounter(ctx, key, limit, window, options.storage)
	}

	return result{}, fmt.Errorf("unsupported algorithm: %d", options.algorithm)
}

func getLimitAndWindow(ctx *moon.Context, options options) (int, int, error) {
	limit := options.limit
	if options.limitFunc != nil {
		derived, err := options.limitFunc(ctx)
		if err != nil {
			return 0, 0, err
		}
		if derived < 0 {
			ctx.GetAppLogger().Warn("derived rate limit is negative, using default", "limit", derived, "default", options.limit)
		} else {
			limit = derived
		}
	}

	window := options.window
	if options.windowFunc != nil {
		derived, err := options.windowFunc(ctx)
		if err != nil {
			return 0, 0, err
		}
		if derived <= 0 {
			ctx.GetAppLogger().Warn("derived rate limit window is non-positive, using default", "window", derived, "default", options.window)
		} else {
			window = derived
		}
	}

	return limit, window, nil
}

func getCapacityAndRefillRate(ctx *moon.Context, options options) (float64, float64, error) {
	capacity := options.capacity
	if options.capacityFunc != nil {
		derived, err := options.capacityFunc(ctx)
		if err != nil {
			return 0, 0, err
		}
		if derived < 0 {
			ctx.GetAppLogger().Warn("derived token bucket capacity is negative, using default", "capacity", derived, "default", options.capacity)
		} else {
			capacity = derived
		}
	}

	refillRate := options.refillRate
	if options.refillRateFunc != nil {
		derived, err := options.refillRateFunc(ctx)
		if err != nil {
			return 0, 0, err
		}
		if derived < 0 {
			ctx.GetAppLogger().Warn("derived token bucket refill rate is negative, using default", "refill_rate", derived, "default", options.refillRate)
		} else {
			refillRate = derived
		}
	}

	return capacity, refillRate, nil
}
