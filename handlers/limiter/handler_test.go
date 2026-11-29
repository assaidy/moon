package limiter

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
	"time"

	"github.com/assaidy/moon"
	"github.com/stretchr/testify/require"
)

type stubAlgorithm struct {
	result *Result
	err    error

	calls   int
	keys    []string
	limits  []int
	windows []int
	storage Storage
}

func (me *stubAlgorithm) Check(_ context.Context, key string, limit, window int, storage Storage) (Result, error) {
	me.calls++
	me.keys = append(me.keys, key)
	me.limits = append(me.limits, limit)
	me.windows = append(me.windows, window)
	me.storage = storage

	if me.err != nil {
		return Result{}, me.err
	}
	if me.result != nil {
		return *me.result, nil
	}

	return Result{
		Allowed:   true,
		Limit:     limit,
		Remaining: limit - 1,
		Reset:     time.Now().UnixNano() + int64(window)*int64(time.Second),
	}, nil
}

func newTestApp(handler moon.Handler) (*moon.App, *int) {
	calls := new(int)
	app := moon.New()
	app.UseAll(handler)
	app.Map(http.MethodGet, "/resource", func(ctx *moon.Context) error {
		*calls = *calls + 1
		return ctx.Write(http.StatusOK, "ok")
	})
	return app, calls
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
	now := time.Now()
	reset := (now.Unix()/60 + 1) * 60 * int64(time.Second)
	storage := &stubStorage{}
	algorithm := &stubAlgorithm{
		result: &Result{
			Allowed:   true,
			Limit:     5,
			Remaining: 4,
			Reset:     reset,
		},
	}

	app, calls := newTestApp(New(WithStorage(storage), WithAlgorithm(algorithm)))
	response := doRequest(app, "192.0.2.1:1234", nil)

	require.Equal(t, http.StatusOK, response.StatusCode)
	require.Equal(t, 1, *calls)
	require.Equal(t, 1, algorithm.calls)
	require.Equal(t, "192.0.2.1", algorithm.keys[0])
	require.Equal(t, 5, algorithm.limits[0])
	require.Equal(t, 60, algorithm.windows[0])
	require.Same(t, storage, algorithm.storage)

	require.Equal(t, "5", response.Header.Get("X-RateLimit-Limit"))
	require.Equal(t, "4", response.Header.Get("X-RateLimit-Remaining"))
	require.Equal(t, strconv.FormatInt(reset, 10), response.Header.Get("X-RateLimit-Reset"))
	require.Empty(t, response.Header.Get("Retry-After"))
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
	algorithm := &stubAlgorithm{}
	app, _ := newTestApp(New(WithStorage(&stubStorage{}), WithAlgorithm(algorithm)))

	doRequest(app, "192.0.2.1:1111", nil)
	doRequest(app, "192.0.2.1:2222", nil)
	doRequest(app, "192.0.2.2:1111", nil)
	doRequest(app, "203.0.113.7", nil)
	doRequest(app, "[2001:db8::1]:443", nil)

	require.Equal(t, []string{
		"192.0.2.1",
		"192.0.2.1",
		"192.0.2.2",
		"203.0.113.7",
		"2001:db8::1",
	}, algorithm.keys)
}

func TestCustomKeyGenerator(t *testing.T) {
	algorithm := &stubAlgorithm{}
	handler := New(
		WithStorage(&stubStorage{}),
		WithAlgorithm(algorithm),
		WithKeyGenerator(func(ctx *moon.Context) (string, error) {
			return ctx.GetHeader("X-Key"), nil
		}),
	)
	app, _ := newTestApp(handler)

	doRequest(app, "", map[string]string{"X-Key": "alpha"})
	doRequest(app, "", map[string]string{"X-Key": "beta"})

	require.Equal(t, []string{"alpha", "beta"}, algorithm.keys)
}

func TestKeyGeneratorError(t *testing.T) {
	algorithm := &stubAlgorithm{}
	handler := New(
		WithStorage(&stubStorage{}),
		WithAlgorithm(algorithm),
		WithKeyGenerator(func(*moon.Context) (string, error) {
			return "", errors.New("key generator failed")
		}),
	)
	app, calls := newTestApp(handler)

	response := doRequest(app, "", nil)

	require.Equal(t, http.StatusInternalServerError, response.StatusCode)
	require.Zero(t, *calls)
	require.Zero(t, algorithm.calls)
	require.Empty(t, response.Header.Get("X-RateLimit-Limit"))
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
			algorithm := &stubAlgorithm{}
			options := append([]Option{
				WithStorage(&stubStorage{}),
				WithAlgorithm(algorithm),
			}, testCase.options...)

			app, calls := newTestApp(New(options...))
			response := doRequest(app, "", nil)

			require.Equal(t, http.StatusOK, response.StatusCode)
			require.Equal(t, 1, *calls)
			require.Equal(t, 1, algorithm.calls)
			require.Equal(t, testCase.wantLimit, algorithm.limits[0])
			require.Equal(t, testCase.wantWindow, algorithm.windows[0])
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
			name: "negative limit",
			options: []Option{WithLimitFunc(func(*moon.Context) (int, error) {
				return -1, nil
			})},
		},
		{
			name: "window func error",
			options: []Option{WithWindowFunc(func(*moon.Context) (int, error) {
				return 0, errors.New("window failed")
			})},
		},
		{
			name: "zero window",
			options: []Option{WithWindowFunc(func(*moon.Context) (int, error) {
				return 0, nil
			})},
		},
		{
			name: "negative window",
			options: []Option{WithWindowFunc(func(*moon.Context) (int, error) {
				return -1, nil
			})},
		},
	}

	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			algorithm := &stubAlgorithm{}
			options := append([]Option{
				WithStorage(&stubStorage{}),
				WithAlgorithm(algorithm),
			}, testCase.options...)

			app, calls := newTestApp(New(options...))
			response := doRequest(app, "", nil)

			require.Equal(t, http.StatusInternalServerError, response.StatusCode)
			require.Zero(t, *calls)
			require.Zero(t, algorithm.calls)
			require.Empty(t, response.Header.Get("X-RateLimit-Limit"))
		})
	}
}

func TestHandleSkip(t *testing.T) {
	t.Run("skip bypasses the limiter", func(t *testing.T) {
		algorithm := &stubAlgorithm{}
		handler := New(
			WithStorage(&stubStorage{}),
			WithAlgorithm(algorithm),
			WithSkip(func(*moon.Context) bool { return true }),
		)
		app, calls := newTestApp(handler)

		response := doRequest(app, "", nil)

		require.Equal(t, http.StatusOK, response.StatusCode)
		require.Equal(t, 1, *calls)
		require.Zero(t, algorithm.calls)
		require.Empty(t, response.Header.Get("X-RateLimit-Limit"))
		require.Empty(t, response.Header.Get("X-RateLimit-Remaining"))
		require.Empty(t, response.Header.Get("X-RateLimit-Reset"))
	})

	t.Run("skip false still enforces the limiter", func(t *testing.T) {
		algorithm := &stubAlgorithm{}
		handler := New(
			WithStorage(&stubStorage{}),
			WithAlgorithm(algorithm),
			WithSkip(func(*moon.Context) bool { return false }),
		)
		app, calls := newTestApp(handler)

		response := doRequest(app, "", nil)

		require.Equal(t, http.StatusOK, response.StatusCode)
		require.Equal(t, 1, *calls)
		require.Equal(t, 1, algorithm.calls)
		require.NotEmpty(t, response.Header.Get("X-RateLimit-Limit"))
	})
}

func TestResponseHeadersDisabled(t *testing.T) {
	algorithm := &stubAlgorithm{}
	handler := New(
		WithStorage(&stubStorage{}),
		WithAlgorithm(algorithm),
		WithResponseHeaders(false),
	)
	app, calls := newTestApp(handler)

	response := doRequest(app, "", nil)

	require.Equal(t, http.StatusOK, response.StatusCode)
	require.Equal(t, 1, *calls)
	require.Equal(t, 1, algorithm.calls)
	require.Empty(t, response.Header.Get("X-RateLimit-Limit"))
	require.Empty(t, response.Header.Get("X-RateLimit-Remaining"))
	require.Empty(t, response.Header.Get("X-RateLimit-Reset"))
	require.Empty(t, response.Header.Get("Retry-After"))
}

func TestDeniedResponse(t *testing.T) {
	const reset = int64(1_800_000_000_000_000_000)
	algorithm := &stubAlgorithm{
		result: &Result{
			Allowed:    false,
			Limit:      2,
			Remaining:  0,
			Reset:      reset,
			RetryAfter: 30,
		},
	}
	app, calls := newTestApp(New(WithStorage(&stubStorage{}), WithAlgorithm(algorithm)))

	response := doRequest(app, "", nil)

	require.Equal(t, http.StatusTooManyRequests, response.StatusCode)
	require.Zero(t, *calls)
	require.Equal(t, "2", response.Header.Get("X-RateLimit-Limit"))
	require.Equal(t, "0", response.Header.Get("X-RateLimit-Remaining"))
	require.Equal(t, strconv.FormatInt(reset, 10), response.Header.Get("X-RateLimit-Reset"))
	require.Equal(t, "30", response.Header.Get("Retry-After"))
}

func TestAlgorithmError(t *testing.T) {
	algorithm := &stubAlgorithm{err: errors.New("algorithm failed")}
	app, calls := newTestApp(New(WithStorage(&stubStorage{}), WithAlgorithm(algorithm)))

	response := doRequest(app, "", nil)

	require.Equal(t, http.StatusInternalServerError, response.StatusCode)
	require.Zero(t, *calls)
	require.Empty(t, response.Header.Get("X-RateLimit-Limit"))
}

func TestStorageError(t *testing.T) {
	storage := &stubStorage{incrementErr: errors.New("storage failed")}
	app, calls := newTestApp(New(WithStorage(storage)))

	response := doRequest(app, "", nil)

	require.Equal(t, http.StatusInternalServerError, response.StatusCode)
	require.Zero(t, *calls)
	require.Empty(t, response.Header.Get("X-RateLimit-Limit"))
}

func TestDownstreamError(t *testing.T) {
	handler := New(WithStorage(&stubStorage{}), WithAlgorithm(&stubAlgorithm{}))
	app := moon.New()
	app.UseAll(handler)
	app.Map(http.MethodGet, "/resource", func(*moon.Context) error {
		return moon.ErrTeapot
	})

	response := doRequest(app, "", nil)

	require.Equal(t, http.StatusTeapot, response.StatusCode)
	require.NotEmpty(t, response.Header.Get("X-RateLimit-Limit"))
}

func TestOptionValidation(t *testing.T) {
	require.Panics(t, func() { WithKeyGenerator(nil) })
	require.Panics(t, func() { WithLimit(-1) })
	require.Panics(t, func() { WithWindow(0) })
	require.Panics(t, func() { WithWindow(-1) })
	require.Panics(t, func() { WithStorage(nil) })

	require.NotPanics(t, func() { WithSkip(nil) })
	require.NotPanics(t, func() { WithLimit(0) })
	require.NotPanics(t, func() { WithLimitFunc(nil) })
	require.NotPanics(t, func() { WithWindowFunc(nil) })
	require.NotPanics(t, func() { WithResponseHeaders(false) })
}
