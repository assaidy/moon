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
//	limiter.New(limiter.WithAlgorithm(limiter.NewSlidingLogAlgorithm()))
//
// and provide a custom storage implementation with [WithStorage].
package limiter

import (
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
// [NewSlidingCounterAlgorithm], a new [InMemoryStorage] with cleanup started,
// and response headers enabled.
func New(opts ...Option) moon.Handler {
	options := options{
		limit:        5,
		window:       60,
		keyGenerator: defaultKeyGenerator,
		algorithm:    NewSlidingCounterAlgorithm(),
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

		// TODO: instead of returning internal error, fall back to limit and log WARN using app logger.
		limit := options.limit
		if options.limitFunc != nil {
			limit, err = options.limitFunc(ctx)
			if err != nil {
				return moon.ErrInternalServerError.WithDetails(err)
			}
			if limit < 0 {
				return moon.ErrInternalServerError.WithDetails("negative limit returned from limit func")
			}
		}

		window := options.window
		if options.windowFunc != nil {
			window, err = options.windowFunc(ctx)
			if err != nil {
				return moon.ErrInternalServerError.WithDetails(err)
			}
			if window <= 0 {
				return moon.ErrInternalServerError.WithDetails("non-positive window returned from window func")
			}
		}

		result, err := options.algorithm.Check(ctx, key, limit, window, options.storage)
		if err != nil {
			return moon.ErrInternalServerError.WithDetails(err)
		}

		if options.sendHeaders {
			setResponseHeaders(ctx, result)
		}

		if !result.Allowed {
			return moon.ErrTooManyRequests
		}

		return ctx.Next()
	}
}

func setResponseHeaders(ctx *moon.Context, result Result) {
	ctx.SetHeader("X-RateLimit-Limit", strconv.Itoa(result.Limit))
	ctx.SetHeader("X-RateLimit-Remaining", strconv.Itoa(result.Remaining))
	ctx.SetHeader("X-RateLimit-Reset", strconv.FormatInt(result.Reset, 10))
	if !result.Allowed {
		ctx.SetHeader("Retry-After", strconv.Itoa(result.RetryAfter))
	}
}

// options holds the configuration of the handler returned by [New]. All fields
// are private; pass [Option]s to [New] to configure it.
type options struct {
	skip         func(*moon.Context) bool
	keyGenerator func(*moon.Context) (string, error)
	limit        int
	limitFunc    func(*moon.Context) (int, error)
	window       int
	windowFunc   func(*moon.Context) (int, error)
	algorithm    Algorithm
	storage      Storage
	sendHeaders  bool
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
// [WithLimit]. An error or a negative result fails the request with
// [moon.ErrInternalServerError]. Pass it to [New].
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
// overriding [WithWindow]. An error or a non-positive result fails the request
// with [moon.ErrInternalServerError]. Pass it to [New].
//
// Default: nil (disabled; [WithWindow] is used).
func WithWindowFunc(f func(*moon.Context) (int, error)) Option {
	return func(opts *options) {
		opts.windowFunc = f
	}
}

// WithAlgorithm sets the [Algorithm] deciding whether a request is allowed. It
// panics if s is nil. Pass it to [New].
//
// Default: [NewSlidingCounterAlgorithm].
func WithAlgorithm(s Algorithm) Option {
	moon.Assert(s != nil, "algorithm cannot be nil")
	return func(opts *options) {
		opts.algorithm = s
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
