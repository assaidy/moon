package limiter

import (
	"bytes"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"

	"github.com/assaidy/moon"
	"github.com/stretchr/testify/require"
)

func newTestAppWithAppOptions(handler moon.Handler, appOpts ...moon.AppOption) (*moon.App, *int) {
	calls := new(int)
	app := moon.New(appOpts...)
	app.UseAll(handler)
	app.Map(http.MethodGet, "/resource", func(ctx *moon.Context) error {
		*calls = *calls + 1
		return ctx.Write(http.StatusOK, "ok")
	})
	return app, calls
}

func newTestApp(handler moon.Handler) (*moon.App, *int) {
	return newTestAppWithAppOptions(handler)
}

func doRequest(app *moon.App, remote string, headers map[string]string) *http.Response {
	request := httptest.NewRequest(http.MethodGet, "/resource", nil)
	if remote != "" {
		request.RemoteAddr = remote
	}
	for key, value := range headers {
		request.Header.Set(key, value)
	}
	return app.Test(request)
}

func resetHeader(t *testing.T, response *http.Response) int64 {
	t.Helper()

	reset, err := strconv.ParseInt(response.Header.Get("X-RateLimit-Reset"), 10, 64)
	require.NoError(t, err)
	return reset
}

func TestNewDefaults(t *testing.T) {
	storage := &stubStorage{}
	app, calls := newTestApp(New(WithStorage(storage)))

	response := doRequest(app, "192.0.2.1:1234", nil)

	require.Equal(t, http.StatusOK, response.StatusCode)
	require.Equal(t, 1, *calls)
	require.Equal(t, "5", response.Header.Get("X-RateLimit-Limit"))
	require.Equal(t, "4", response.Header.Get("X-RateLimit-Remaining"))
	require.Empty(t, response.Header.Get("Retry-After"))
	assertReset(t, resetHeader(t, response), 60)

	require.Len(t, storage.keys, 1)
	require.Contains(t, storage.keys[0], "192.0.2.1")
}

func TestHandleEnforcesLimit(t *testing.T) {
	const (
		limit  = 3
		window = 3600
	)

	storage := newTestStorage(t)
	app, calls := newTestApp(New(WithStorage(storage), WithLimit(limit), WithWindow(window)))

	for wantRemaining := limit - 1; wantRemaining >= 0; wantRemaining-- {
		response := doRequest(app, "", nil)
		require.Equal(t, http.StatusOK, response.StatusCode)
		require.Equal(t, strconv.Itoa(limit), response.Header.Get("X-RateLimit-Limit"))
		require.Equal(t, strconv.Itoa(wantRemaining), response.Header.Get("X-RateLimit-Remaining"))
		require.Empty(t, response.Header.Get("Retry-After"))
		assertReset(t, resetHeader(t, response), window)
	}
	require.Equal(t, limit, *calls)

	response := doRequest(app, "", nil)
	require.Equal(t, http.StatusTooManyRequests, response.StatusCode)
	require.Equal(t, limit, *calls)
	require.Equal(t, strconv.Itoa(limit), response.Header.Get("X-RateLimit-Limit"))
	require.Equal(t, "0", response.Header.Get("X-RateLimit-Remaining"))
	assertReset(t, resetHeader(t, response), window)

	retryAfter, err := strconv.Atoi(response.Header.Get("Retry-After"))
	require.NoError(t, err)
	require.Greater(t, retryAfter, 0)
	require.LessOrEqual(t, retryAfter, window)
}

func TestDefaultKeyGenerator(t *testing.T) {
	storage := &stubStorage{}
	app, _ := newTestApp(New(
		WithStorage(storage),
		WithAlgorithm(AlgorithmTokenBucket),
		WithCapacity(10),
	))

	doRequest(app, "192.0.2.1:1111", nil)
	doRequest(app, "192.0.2.1:2222", nil)
	doRequest(app, "192.0.2.2:1111", nil)
	doRequest(app, "203.0.113.7", nil)
	doRequest(app, "[2001:db8::1]:443", nil)

	require.Equal(t, []string{
		"limiter:token_bucket:192.0.2.1",
		"limiter:token_bucket:192.0.2.1",
		"limiter:token_bucket:192.0.2.2",
		"limiter:token_bucket:203.0.113.7",
		"limiter:token_bucket:2001:db8::1",
	}, storage.takeTokenKeys)
}

func TestCustomKeyGenerator(t *testing.T) {
	storage := &stubStorage{}
	handler := New(
		WithStorage(storage),
		WithAlgorithm(AlgorithmTokenBucket),
		WithCapacity(10),
		WithKeyGenerator(func(ctx *moon.Context) (string, error) {
			return ctx.GetHeader("X-Key"), nil
		}),
	)
	app, _ := newTestApp(handler)

	doRequest(app, "", map[string]string{"X-Key": "alpha"})
	doRequest(app, "", map[string]string{"X-Key": "beta"})

	require.Equal(t, []string{
		"limiter:token_bucket:alpha",
		"limiter:token_bucket:beta",
	}, storage.takeTokenKeys)
}

func TestKeyGeneratorError(t *testing.T) {
	storage := &stubStorage{}
	handler := New(
		WithStorage(storage),
		WithKeyGenerator(func(*moon.Context) (string, error) {
			return "", errors.New("key generator failed")
		}),
	)
	app, calls := newTestApp(handler)

	response := doRequest(app, "", nil)

	require.Equal(t, http.StatusInternalServerError, response.StatusCode)
	require.Zero(t, *calls)
	require.Empty(t, response.Header.Get("X-RateLimit-Limit"))
	require.Empty(t, storage.keys)
	require.Empty(t, storage.takeTokenKeys)
}

func TestLimitAndWindowOptions(t *testing.T) {
	testCases := []struct {
		name       string
		options    []Option
		wantLimit  int
		wantWindow int
	}{
		{
			name:       "defaults",
			wantLimit:  5,
			wantWindow: 60,
		},
		{
			name:       "static options",
			options:    []Option{WithLimit(10), WithWindow(30)},
			wantLimit:  10,
			wantWindow: 30,
		},
		{
			name: "funcs override static options",
			options: []Option{
				WithLimit(99),
				WithWindow(99),
				WithLimitFunc(func(*moon.Context) (int, error) { return 7, nil }),
				WithWindowFunc(func(*moon.Context) (int, error) { return 13, nil }),
			},
			wantLimit:  7,
			wantWindow: 13,
		},
	}

	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			options := append([]Option{
				WithStorage(newTestStorage(t)),
				WithAlgorithm(AlgorithmFixedWindow),
			}, testCase.options...)

			app, calls := newTestApp(New(options...))
			response := doRequest(app, "", nil)

			require.Equal(t, http.StatusOK, response.StatusCode)
			require.Equal(t, 1, *calls)
			require.Equal(t, strconv.Itoa(testCase.wantLimit), response.Header.Get("X-RateLimit-Limit"))
			assertReset(t, resetHeader(t, response), testCase.wantWindow)
		})
	}
}

func TestLimitAndWindowFuncErrors(t *testing.T) {
	testCases := []struct {
		name    string
		options []Option
	}{
		{
			name: "limit func error",
			options: []Option{WithLimitFunc(func(*moon.Context) (int, error) {
				return 0, errors.New("limit failed")
			})},
		},
		{
			name: "window func error",
			options: []Option{WithWindowFunc(func(*moon.Context) (int, error) {
				return 0, errors.New("window failed")
			})},
		},
	}

	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			options := append([]Option{
				WithStorage(&stubStorage{}),
				WithAlgorithm(AlgorithmFixedWindow),
			}, testCase.options...)

			app, calls := newTestApp(New(options...))
			response := doRequest(app, "", nil)

			require.Equal(t, http.StatusInternalServerError, response.StatusCode)
			require.Zero(t, *calls)
			require.Empty(t, response.Header.Get("X-RateLimit-Limit"))
		})
	}
}

func TestLimitAndWindowFuncFallbacks(t *testing.T) {
	var buf bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&buf, nil))

	handler := New(
		WithStorage(newTestStorage(t)),
		WithAlgorithm(AlgorithmFixedWindow),
		WithLimitFunc(func(*moon.Context) (int, error) { return -1, nil }),
		WithWindowFunc(func(*moon.Context) (int, error) { return 0, nil }),
	)
	app, calls := newTestAppWithAppOptions(handler, moon.WithLogger(logger))

	response := doRequest(app, "", nil)

	require.Equal(t, http.StatusOK, response.StatusCode)
	require.Equal(t, 1, *calls)
	require.Equal(t, "5", response.Header.Get("X-RateLimit-Limit"))
	assertReset(t, resetHeader(t, response), 60)
	require.Contains(t, buf.String(), "derived rate limit is negative")
	require.Contains(t, buf.String(), "derived rate limit window is non-positive")
}

func TestHandleSkip(t *testing.T) {
	t.Run("skip bypasses the limiter", func(t *testing.T) {
		storage := &stubStorage{}
		handler := New(
			WithStorage(storage),
			WithAlgorithm(AlgorithmFixedWindow),
			WithSkip(func(*moon.Context) bool { return true }),
		)
		app, calls := newTestApp(handler)

		response := doRequest(app, "", nil)

		require.Equal(t, http.StatusOK, response.StatusCode)
		require.Equal(t, 1, *calls)
		require.Empty(t, storage.keys)
		require.Empty(t, response.Header.Get("X-RateLimit-Limit"))
		require.Empty(t, response.Header.Get("X-RateLimit-Remaining"))
		require.Empty(t, response.Header.Get("X-RateLimit-Reset"))
	})

	t.Run("skip false still enforces the limiter", func(t *testing.T) {
		storage := &stubStorage{}
		handler := New(
			WithStorage(storage),
			WithAlgorithm(AlgorithmFixedWindow),
			WithSkip(func(*moon.Context) bool { return false }),
		)
		app, calls := newTestApp(handler)

		response := doRequest(app, "", nil)

		require.Equal(t, http.StatusOK, response.StatusCode)
		require.Equal(t, 1, *calls)
		require.Len(t, storage.keys, 1)
		require.NotEmpty(t, response.Header.Get("X-RateLimit-Limit"))
	})
}

func TestResponseHeadersDisabled(t *testing.T) {
	storage := &stubStorage{}
	handler := New(
		WithStorage(storage),
		WithAlgorithm(AlgorithmFixedWindow),
		WithResponseHeaders(false),
	)
	app, calls := newTestApp(handler)

	response := doRequest(app, "", nil)

	require.Equal(t, http.StatusOK, response.StatusCode)
	require.Equal(t, 1, *calls)
	require.Len(t, storage.keys, 1)
	require.Empty(t, response.Header.Get("X-RateLimit-Limit"))
	require.Empty(t, response.Header.Get("X-RateLimit-Remaining"))
	require.Empty(t, response.Header.Get("X-RateLimit-Reset"))
	require.Empty(t, response.Header.Get("Retry-After"))
}

func TestDeniedResponse(t *testing.T) {
	const (
		limit  = 1
		window = 60
	)

	storage := newTestStorage(t)
	app, calls := newTestApp(New(
		WithStorage(storage),
		WithAlgorithm(AlgorithmFixedWindow),
		WithLimit(limit),
		WithWindow(window),
	))

	first := doRequest(app, "", nil)
	require.Equal(t, http.StatusOK, first.StatusCode)

	response := doRequest(app, "", nil)

	require.Equal(t, http.StatusTooManyRequests, response.StatusCode)
	require.Equal(t, limit, *calls)
	require.Equal(t, strconv.Itoa(limit), response.Header.Get("X-RateLimit-Limit"))
	require.Equal(t, "0", response.Header.Get("X-RateLimit-Remaining"))
	assertReset(t, resetHeader(t, response), window)
	require.NotEmpty(t, response.Header.Get("Retry-After"))
}

func TestStorageError(t *testing.T) {
	storage := &stubStorage{incrementErr: errors.New("storage failed")}
	app, calls := newTestApp(New(
		WithStorage(storage),
		WithAlgorithm(AlgorithmFixedWindow),
	))

	response := doRequest(app, "", nil)

	require.Equal(t, http.StatusInternalServerError, response.StatusCode)
	require.Zero(t, *calls)
	require.Empty(t, response.Header.Get("X-RateLimit-Limit"))
}

func TestTokenBucketStorageError(t *testing.T) {
	storage := &stubStorage{takeTokenErr: errors.New("storage failed")}
	app, calls := newTestApp(New(
		WithStorage(storage),
		WithAlgorithm(AlgorithmTokenBucket),
	))

	response := doRequest(app, "", nil)

	require.Equal(t, http.StatusInternalServerError, response.StatusCode)
	require.Zero(t, *calls)
	require.Empty(t, response.Header.Get("X-RateLimit-Limit"))
}

func TestDownstreamError(t *testing.T) {
	handler := New(WithStorage(&stubStorage{}), WithAlgorithm(AlgorithmFixedWindow))
	app := moon.New()
	app.UseAll(handler)
	app.Map(http.MethodGet, "/resource", func(*moon.Context) error {
		return moon.ErrTeapot
	})

	response := doRequest(app, "", nil)

	require.Equal(t, http.StatusTeapot, response.StatusCode)
	require.NotEmpty(t, response.Header.Get("X-RateLimit-Limit"))
}

func TestTokenBucketOptions(t *testing.T) {
	storage := newTestStorage(t)
	app, calls := newTestApp(New(
		WithStorage(storage),
		WithAlgorithm(AlgorithmTokenBucket),
		WithCapacity(2),
		WithRefillRate(0),
	))

	for wantRemaining := 1; wantRemaining >= 0; wantRemaining-- {
		response := doRequest(app, "", nil)
		require.Equal(t, http.StatusOK, response.StatusCode)
		require.Equal(t, "2", response.Header.Get("X-RateLimit-Limit"))
		require.Equal(t, strconv.Itoa(wantRemaining), response.Header.Get("X-RateLimit-Remaining"))
	}
	require.Equal(t, 2, *calls)

	response := doRequest(app, "", nil)
	require.Equal(t, http.StatusTooManyRequests, response.StatusCode)
	require.Equal(t, 2, *calls)
	require.Equal(t, "0", response.Header.Get("X-RateLimit-Remaining"))
	require.Equal(t, "0", response.Header.Get("X-RateLimit-Reset"))
	require.Equal(t, "0", response.Header.Get("Retry-After"))
}

func TestTokenBucketDefaults(t *testing.T) {
	app, calls := newTestApp(New(
		WithStorage(newTestStorage(t)),
		WithAlgorithm(AlgorithmTokenBucket),
	))

	for range 60 {
		response := doRequest(app, "", nil)
		require.Equal(t, http.StatusOK, response.StatusCode)
	}
	require.Equal(t, 60, *calls)

	response := doRequest(app, "", nil)
	require.Equal(t, http.StatusTooManyRequests, response.StatusCode)
	require.Equal(t, 60, *calls)
	require.Equal(t, "60", response.Header.Get("X-RateLimit-Limit"))
	require.Equal(t, "0", response.Header.Get("X-RateLimit-Remaining"))
	require.NotEmpty(t, response.Header.Get("Retry-After"))
}

func TestCapacityAndRefillRateFuncs(t *testing.T) {
	t.Run("funcs override static options", func(t *testing.T) {
		app, _ := newTestApp(New(
			WithStorage(newTestStorage(t)),
			WithAlgorithm(AlgorithmTokenBucket),
			WithCapacity(99),
			WithRefillRate(99),
			WithCapacityFunc(func(*moon.Context) (float64, error) { return 1, nil }),
			WithRefillRateFunc(func(*moon.Context) (float64, error) { return 0, nil }),
		))

		first := doRequest(app, "", nil)
		require.Equal(t, http.StatusOK, first.StatusCode)
		require.Equal(t, "1", first.Header.Get("X-RateLimit-Limit"))
		require.Equal(t, "0", first.Header.Get("X-RateLimit-Remaining"))

		second := doRequest(app, "", nil)
		require.Equal(t, http.StatusTooManyRequests, second.StatusCode)
		require.Equal(t, "1", second.Header.Get("X-RateLimit-Limit"))
		require.Equal(t, "0", second.Header.Get("X-RateLimit-Remaining"))
	})

	t.Run("errors return internal error", func(t *testing.T) {
		testCases := []struct {
			name    string
			options []Option
		}{
			{
				name: "capacity func error",
				options: []Option{WithCapacityFunc(func(*moon.Context) (float64, error) {
					return 0, errors.New("capacity failed")
				})},
			},
			{
				name: "refill rate func error",
				options: []Option{WithRefillRateFunc(func(*moon.Context) (float64, error) {
					return 0, errors.New("refill failed")
				})},
			},
		}

		for _, testCase := range testCases {
			t.Run(testCase.name, func(t *testing.T) {
				options := append([]Option{
					WithStorage(&stubStorage{}),
					WithAlgorithm(AlgorithmTokenBucket),
				}, testCase.options...)

				app, calls := newTestApp(New(options...))
				response := doRequest(app, "", nil)

				require.Equal(t, http.StatusInternalServerError, response.StatusCode)
				require.Zero(t, *calls)
				require.Empty(t, response.Header.Get("X-RateLimit-Limit"))
			})
		}
	})

	t.Run("negative values fall back with warnings", func(t *testing.T) {
		var buf bytes.Buffer
		logger := slog.New(slog.NewTextHandler(&buf, nil))

		handler := New(
			WithStorage(newTestStorage(t)),
			WithAlgorithm(AlgorithmTokenBucket),
			WithCapacity(2),
			WithRefillRate(0),
			WithCapacityFunc(func(*moon.Context) (float64, error) { return -1, nil }),
			WithRefillRateFunc(func(*moon.Context) (float64, error) { return -1, nil }),
		)
		app, _ := newTestAppWithAppOptions(handler, moon.WithLogger(logger))

		for wantRemaining := 1; wantRemaining >= 0; wantRemaining-- {
			response := doRequest(app, "", nil)
			require.Equal(t, http.StatusOK, response.StatusCode)
			require.Equal(t, "2", response.Header.Get("X-RateLimit-Limit"))
			require.Equal(t, strconv.Itoa(wantRemaining), response.Header.Get("X-RateLimit-Remaining"))
		}

		response := doRequest(app, "", nil)
		require.Equal(t, http.StatusTooManyRequests, response.StatusCode)
		require.Contains(t, buf.String(), "derived token bucket capacity is negative")
		require.Contains(t, buf.String(), "derived token bucket refill rate is negative")
	})
}

func TestAlgorithmUsesOnlyItsParams(t *testing.T) {
	t.Run("token bucket ignores limit and window funcs", func(t *testing.T) {
		app, _ := newTestApp(New(
			WithStorage(newTestStorage(t)),
			WithAlgorithm(AlgorithmTokenBucket),
			WithCapacity(1),
			WithRefillRate(0),
			WithLimitFunc(func(*moon.Context) (int, error) { panic("limit func called") }),
			WithWindowFunc(func(*moon.Context) (int, error) { panic("window func called") }),
		))

		response := doRequest(app, "", nil)
		require.Equal(t, http.StatusOK, response.StatusCode)
	})

	t.Run("window algorithms ignore bucket funcs", func(t *testing.T) {
		app, _ := newTestApp(New(
			WithStorage(newTestStorage(t)),
			WithAlgorithm(AlgorithmFixedWindow),
			WithCapacityFunc(func(*moon.Context) (float64, error) { panic("capacity func called") }),
			WithRefillRateFunc(func(*moon.Context) (float64, error) { panic("refill func called") }),
		))

		response := doRequest(app, "", nil)
		require.Equal(t, http.StatusOK, response.StatusCode)
	})
}

func TestOptionValidation(t *testing.T) {
	require.Panics(t, func() { WithKeyGenerator(nil) })
	require.Panics(t, func() { WithLimit(-1) })
	require.Panics(t, func() { WithWindow(0) })
	require.Panics(t, func() { WithWindow(-1) })
	require.Panics(t, func() { WithStorage(nil) })
	require.Panics(t, func() { WithCapacity(-1) })
	require.Panics(t, func() { WithRefillRate(-1) })
	require.Panics(t, func() { WithAlgorithm(Algorithm(99)) })

	require.NotPanics(t, func() { WithSkip(nil) })
	require.NotPanics(t, func() { WithLimit(0) })
	require.NotPanics(t, func() { WithLimitFunc(nil) })
	require.NotPanics(t, func() { WithWindowFunc(nil) })
	require.NotPanics(t, func() { WithCapacity(0) })
	require.NotPanics(t, func() { WithRefillRate(0) })
	require.NotPanics(t, func() { WithAlgorithm(AlgorithmTokenBucket) })
	require.NotPanics(t, func() { WithResponseHeaders(false) })
}
