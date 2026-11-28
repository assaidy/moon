package limiter

import (
	"net"
	"strconv"

	"github.com/assaidy/moon"
)

func New(opts ...Option) moon.Handler {
	options := options{
		limit:        5,
		window:       60,
		keyGenerator: defaultKeyGenerator,
		algorithm:    NewFixedWindowAlgorithm(),
		storage:      NewInMemoryStorage(),
		sendHeaders:  true,
	}

	for _, opt := range opts {
		opt(&options)
	}

	return func(ctx *moon.Context) error {
		if options.skip != nil && options.skip(ctx) {
			return ctx.Next()
		}

		key, err := options.keyGenerator(ctx)
		if err != nil {
			return moon.ErrInternalServerError.WithDetails(err)
		}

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

func setResponseHeaders(ctx *moon.Context, result *Result) {
	ctx.SetHeader("X-RateLimit-Limit", strconv.Itoa(result.Limit))
	ctx.SetHeader("X-RateLimit-Remaining", strconv.Itoa(result.Remaining))
	ctx.SetHeader("X-RateLimit-Reset", strconv.FormatInt(result.Reset, 10))
	if !result.Allowed {
		ctx.SetHeader("Retry-After", strconv.Itoa(result.RetryAfter))
	}
}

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

type Option func(opts *options)

func WithSkip(f func(*moon.Context) bool) Option {
	return func(opts *options) {
		opts.skip = f
	}
}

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

func WithLimit(i int) Option {
	moon.Assert(i >= 0)
	return func(opts *options) {
		opts.limit = i
	}
}

// negative results will panic
func WithLimitFunc(f func(*moon.Context) (int, error)) Option {
	return func(opts *options) {
		opts.limitFunc = f
	}
}

func WithWindow(i int) Option {
	moon.Assert(i > 0)
	return func(opts *options) {
		opts.window = i
	}
}

// if nill, window will be used otherwize window will be ignored and func will be used
// same window value logic applies to this also.
func WithWindowFunc(f func(*moon.Context) (int, error)) Option {
	return func(opts *options) {
		opts.windowFunc = f
	}
}

func WithAlgorithm(s Algorithm) Option {
	return func(opts *options) {
		opts.algorithm = s
	}
}

func WithStorage(s Storage) Option {
	moon.Assert(s != nil, "sotrage cannot be nil")
	return func(opts *options) {
		opts.storage = s
	}
}

func WithResponseHeaders(b bool) Option {
	return func(opts *options) {
		opts.sendHeaders = b
	}
}
