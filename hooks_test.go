package moon

import (
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

type hookOrderService struct {
	record func(string)
}

func (me *hookOrderService) Name() string { return "hook-order" }

func (me *hookOrderService) Start(*DependencyContainer) error {
	me.record("service start")
	return nil
}

func (me *hookOrderService) Stop(*DependencyContainer) error {
	me.record("service stop")
	return nil
}

func (me *hookOrderService) IsReady() bool { return true }

func TestHooks_RegistrationPanicsOnNil(t *testing.T) {
	app := New()

	require.PanicsWithValue(t, "hook func cannot be nil", func() {
		app.OnPreAppStart(nil)
	})
	require.PanicsWithValue(t, "hook func cannot be nil", func() {
		app.OnPostAppShutdown(nil)
	})
	require.PanicsWithValue(t, "hook func cannot be nil", func() {
		app.OnPreServerStart(nil)
	})
	require.PanicsWithValue(t, "hook func cannot be nil", func() {
		app.OnPostServerShutdown(nil)
	})
}

func TestHooks_LifecycleOrder(t *testing.T) {
	addr := freePort(t)
	app := New(WithListenAddress(addr))

	var mu sync.Mutex
	var order []string
	record := func(phase string) {
		mu.Lock()
		defer mu.Unlock()
		order = append(order, phase)
	}

	app.AddService(func(*DependencyContainer) Service {
		return &hookOrderService{record: record}
	})
	app.OnPreAppStart(func(*DependencyContainer) { record("pre app start") })
	app.OnPreServerStart(func(*DependencyContainer) { record("pre server start") })
	app.OnPostServerShutdown(func(*DependencyContainer) { record("post server shutdown") })
	app.OnPostAppShutdown(func(*DependencyContainer) { record("post app shutdown") })

	errCh := make(chan error, 1)
	go func() { errCh <- app.Start() }()
	waitServing(t, addr)

	require.NoError(t, app.Shutdown())
	select {
	case err := <-errCh:
		require.NoError(t, err)
	case <-time.After(3 * time.Second):
		t.Fatal("Start did not return after Shutdown")
	}

	mu.Lock()
	defer mu.Unlock()
	require.Equal(t, []string{
		"pre app start",
		"service start",
		"pre server start",
		"post server shutdown",
		"service stop",
		"post app shutdown",
	}, order)
}
