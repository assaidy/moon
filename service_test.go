package moon

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/require"
)

type stubServiceAAPI interface {
	AValue() string
}

type stubServiceBAPI interface {
	BValue() string
}

type stubBase struct {
	name       string
	ready      bool
	stopOrder  *[]string
	startErr   error
	stopErr    error
	startCalls atomic.Int32
	stopCalls  atomic.Int32
}

func (s *stubBase) Name() string { return s.name }

func (s *stubBase) IsReady() bool { return s.ready }

func (s *stubBase) Start(*DependencyContainer) error {
	s.startCalls.Add(1)
	return s.startErr
}

func (s *stubBase) Stop(*DependencyContainer) error {
	s.stopCalls.Add(1)
	if s.stopOrder != nil {
		*s.stopOrder = append(*s.stopOrder, s.name)
	}
	return s.stopErr
}

type stubServiceA struct{ *stubBase }
type stubServiceB struct{ *stubBase }

func (s *stubServiceA) AValue() string { return s.name }
func (s *stubServiceB) BValue() string { return s.name }

func (s *stubServiceA) Start(dependencies *DependencyContainer) error {
	if err := s.stubBase.Start(dependencies); err != nil {
		return err
	}
	dependencies.Set(stubServiceAAPI(s))
	return nil
}

func (s *stubServiceA) Stop(dependencies *DependencyContainer) error {
	err := s.stubBase.Stop(dependencies)
	dependencies.Delete[stubServiceAAPI]()
	return err
}

func (s *stubServiceB) Start(dependencies *DependencyContainer) error {
	if err := s.stubBase.Start(dependencies); err != nil {
		return err
	}
	dependencies.Set(stubServiceBAPI(s))
	return nil
}

func (s *stubServiceB) Stop(dependencies *DependencyContainer) error {
	err := s.stubBase.Stop(dependencies)
	dependencies.Delete[stubServiceBAPI]()
	return err
}

func newStubA() *stubServiceA { return &stubServiceA{&stubBase{name: "a", ready: true}} }
func newStubB() *stubServiceB { return &stubServiceB{&stubBase{name: "b", ready: true}} }

func staticService(service Service) ServiceConstructor {
	return func(*DependencyContainer) Service { return service }
}

func TestService_AddService(t *testing.T) {
	t.Run("nil constructor panics", func(t *testing.T) {
		app := New()
		require.PanicsWithValue(t, "service constructor cannot be nil", func() {
			app.AddService(ServiceConstructor(nil))
		})
	})

	t.Run("factory constructor is registered", func(t *testing.T) {
		type constructor func(*DependencyContainer) Service

		app := New()
		svc := newStubA()
		newService := func() constructor {
			return func(*DependencyContainer) Service { return svc }
		}

		app.AddService(newService())
		require.NoError(t, app.StartServices())
		t.Cleanup(app.StopServices)

		app.Map(http.MethodGet, "/", func(ctx *Context) error {
			require.Same(t, svc, ctx.GetDependency[stubServiceAAPI]())
			return nil
		})
		app.Test(httptest.NewRequest(http.MethodGet, "/", nil))
	})
}

func TestService_DependencyLifecycle(t *testing.T) {
	app := New()
	svc := newStubA()
	app.AddService(staticService(svc))

	app.Map(http.MethodGet, "/before", func(ctx *Context) error {
		require.PanicsWithValue(t, "dependency not found: moon.stubServiceAAPI", func() {
			ctx.GetDependency[stubServiceAAPI]()
		})
		return nil
	})
	app.Test(httptest.NewRequest(http.MethodGet, "/before", nil))

	require.NoError(t, app.StartServices())

	app.Map(http.MethodGet, "/started", func(ctx *Context) error {
		require.Same(t, svc, ctx.GetDependency[stubServiceAAPI]())
		return nil
	})
	app.Test(httptest.NewRequest(http.MethodGet, "/started", nil))

	app.StopServices()

	app.Map(http.MethodGet, "/stopped", func(ctx *Context) error {
		require.PanicsWithValue(t, "dependency not found: moon.stubServiceAAPI", func() {
			ctx.GetDependency[stubServiceAAPI]()
		})
		return nil
	})
	app.Test(httptest.NewRequest(http.MethodGet, "/stopped", nil))
}

func TestServiceConstructor_GetsEarlierService(t *testing.T) {
	app := New()
	a, b := newStubA(), newStubB()
	app.AddService(staticService(a))
	app.AddService(func(dependencies *DependencyContainer) Service {
		require.Same(t, a, dependencies.Get[stubServiceAAPI]())
		return b
	})

	require.NoError(t, app.StartServices())
	t.Cleanup(app.StopServices)

	app.Map(http.MethodGet, "/", func(ctx *Context) error {
		require.Same(t, a, ctx.GetDependency[stubServiceAAPI]())
		require.Same(t, b, ctx.GetDependency[stubServiceBAPI]())
		return nil
	})
	app.Test(httptest.NewRequest(http.MethodGet, "/", nil))
}

func TestServiceConstructor_CannotGetLaterService(t *testing.T) {
	app := New()
	app.AddService(func(dependencies *DependencyContainer) Service {
		require.PanicsWithValue(t, "dependency not found: moon.stubServiceBAPI", func() {
			dependencies.Get[stubServiceBAPI]()
		})
		return newStubA()
	})
	app.AddService(staticService(newStubB()))

	require.NoError(t, app.StartServices())
	t.Cleanup(app.StopServices)
}

func TestApp_CheckServicesReadiness(t *testing.T) {
	t.Run("no services", func(t *testing.T) {
		require.True(t, New().CheckServicesReadiness())
	})

	t.Run("all started and ready", func(t *testing.T) {
		app := New()
		app.AddService(staticService(newStubA()))
		app.AddService(staticService(newStubB()))
		require.NoError(t, app.StartServices())
		t.Cleanup(app.StopServices)

		require.True(t, app.CheckServicesReadiness())
	})

	t.Run("registered but not started", func(t *testing.T) {
		app := New()
		app.AddService(staticService(newStubA()))

		require.False(t, app.CheckServicesReadiness())
	})

	t.Run("one not ready", func(t *testing.T) {
		app := New()
		a, b := newStubA(), newStubB()
		app.AddService(staticService(a))
		app.AddService(staticService(b))
		require.NoError(t, app.StartServices())
		t.Cleanup(app.StopServices)
		b.ready = false

		require.False(t, app.CheckServicesReadiness())
	})
}

func TestService_StopOrder(t *testing.T) {
	app := New()
	var order []string
	a, b := newStubA(), newStubB()
	a.stopOrder = &order
	b.stopOrder = &order
	app.AddService(staticService(a))
	app.AddService(staticService(b))
	require.NoError(t, app.StartServices())

	app.StopServices()

	require.Equal(t, []string{"b", "a"}, order)
}

func TestService_StartStop(t *testing.T) {
	t.Run("happy path", func(t *testing.T) {
		app := New()
		a, b := newStubA(), newStubB()
		app.AddService(staticService(a))
		app.AddService(staticService(b))
		require.NoError(t, app.StartServices())
		t.Cleanup(app.StopServices)

		require.Equal(t, int32(1), a.startCalls.Load())
		require.Equal(t, int32(1), b.startCalls.Load())
		require.Equal(t, int32(0), a.stopCalls.Load())
		require.Equal(t, int32(0), b.stopCalls.Load())

		app.Map(http.MethodGet, "/", func(ctx *Context) error {
			require.Same(t, a, ctx.GetDependency[stubServiceAAPI]())
			require.Same(t, b, ctx.GetDependency[stubServiceBAPI]())
			return nil
		})
		app.Test(httptest.NewRequest(http.MethodGet, "/", nil))
	})

	t.Run("constructors run lazily and only once while started", func(t *testing.T) {
		app := New()
		a := newStubA()
		buildCalls := 0
		app.AddService(func(*DependencyContainer) Service {
			buildCalls++
			return a
		})

		require.Zero(t, buildCalls)

		require.NoError(t, app.StartServices())
		t.Cleanup(app.StopServices)
		require.Equal(t, 1, buildCalls)
		require.Equal(t, int32(1), a.startCalls.Load())

		require.NoError(t, app.StartServices())
		require.Equal(t, 1, buildCalls)
		require.Equal(t, int32(1), a.startCalls.Load())
	})

	t.Run("stopped services are constructed and started again", func(t *testing.T) {
		app := New()
		var built []*stubServiceA
		app.AddService(func(*DependencyContainer) Service {
			svc := newStubA()
			built = append(built, svc)
			return svc
		})

		require.NoError(t, app.StartServices())
		app.StopServices()
		require.NoError(t, app.StartServices())
		t.Cleanup(app.StopServices)

		require.Len(t, built, 2)
		require.NotSame(t, built[0], built[1])
		require.Equal(t, int32(1), built[0].startCalls.Load())
		require.Equal(t, int32(1), built[1].startCalls.Load())
		require.Equal(t, int32(1), built[0].stopCalls.Load())
	})

	t.Run("nil service from constructor panics", func(t *testing.T) {
		app := New()
		app.AddService(func(*DependencyContainer) Service { return nil })

		require.PanicsWithValue(t, "service constructor returned nil at index: 0", func() {
			_ = app.StartServices()
		})
	})

	t.Run("start failure aborts and discards", func(t *testing.T) {
		startBoom := errors.New("start boom")
		app := New()
		a, b := newStubA(), newStubB()
		b.startErr = startBoom
		app.AddService(staticService(a))
		app.AddService(staticService(b))

		err := app.StartServices()
		require.ErrorIs(t, err, startBoom)
		require.ErrorContains(t, err, `failed to start "b" service`)

		// failed service never started, never stopped, never registered
		require.Equal(t, int32(1), b.startCalls.Load())
		require.Equal(t, int32(0), b.stopCalls.Load())

		// the other service was started then stopped and cleaned up along the abort
		require.Equal(t, int32(1), a.startCalls.Load())
		require.Equal(t, int32(1), a.stopCalls.Load())
		require.PanicsWithValue(t, "dependency not found: moon.stubServiceAAPI", func() {
			app.dependencies.Get[stubServiceAAPI]()
		})
		require.PanicsWithValue(t, "dependency not found: moon.stubServiceBAPI", func() {
			app.dependencies.Get[stubServiceBAPI]()
		})
	})

	t.Run("stop failure swallowed", func(t *testing.T) {
		app := New()
		a := newStubA()
		a.stopErr = errors.New("stop boom")
		app.AddService(staticService(a))
		require.NoError(t, app.StartServices())

		app.StopServices()
		require.Equal(t, int32(1), a.stopCalls.Load())
		require.True(t, app.CheckServicesReadiness())
	})

	t.Run("stop without start is clean", func(t *testing.T) {
		app := New()
		a := newStubA()
		buildCalls := 0
		app.AddService(func(*DependencyContainer) Service {
			buildCalls++
			return a
		})

		app.StopServices()
		require.Zero(t, buildCalls)
		require.Equal(t, int32(0), a.stopCalls.Load())
	})

	t.Run("shutdown tolerates stop error", func(t *testing.T) {
		app := New()
		a := newStubA()
		a.stopErr = errors.New("stop boom")
		app.AddService(staticService(a))
		require.NoError(t, app.StartServices())

		require.NoError(t, app.Shutdown())
		require.Equal(t, int32(1), a.stopCalls.Load())
	})

	t.Run("shutdown clean", func(t *testing.T) {
		app := New()
		a := newStubA()
		app.AddService(staticService(a))
		require.NoError(t, app.StartServices())

		require.NoError(t, app.Shutdown())
		require.Equal(t, int32(1), a.stopCalls.Load())
	})
}
