package moon

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestDependency(t *testing.T) {
	type testDB struct{ dsn string }

	t.Run("hit distinct types coexist", func(t *testing.T) {
		app := New()
		app.AddDependency("hello")
		app.AddDependency(42)
		app.AddDependency(&testDB{dsn: "postgres://localhost"})

		app.Map(http.MethodGet, "/", func(ctx *Context) error {
			require.Equal(t, "hello", ctx.GetDependency[string]())
			require.Equal(t, 42, ctx.GetDependency[int]())
			require.Equal(t, &testDB{dsn: "postgres://localhost"}, ctx.GetDependency[*testDB]())
			return nil
		})

		app.Test(httptest.NewRequest(http.MethodGet, "/", nil))
	})

	t.Run("shared across requests", func(t *testing.T) {
		app := New()
		app.AddDependency("shared")

		var seen []string
		app.Map(http.MethodGet, "/", func(ctx *Context) error {
			seen = append(seen, ctx.GetDependency[string]())
			return nil
		})

		app.Test(httptest.NewRequest(http.MethodGet, "/", nil))
		app.Test(httptest.NewRequest(http.MethodGet, "/", nil))
		require.Equal(t, []string{"shared", "shared"}, seen)
	})

	t.Run("duplicate type panics", func(t *testing.T) {
		app := New()
		app.AddDependency("a")
		require.PanicsWithValue(t, "dependency of type: string is already registered", func() {
			app.AddDependency("b")
		})

		app.Map(http.MethodGet, "/", func(ctx *Context) error {
			require.Equal(t, "a", ctx.GetDependency[string]())
			return nil
		})

		app.Test(httptest.NewRequest(http.MethodGet, "/", nil))
	})

	t.Run("pointer identity", func(t *testing.T) {
		app := New()
		db := &testDB{dsn: "postgres://localhost"}
		app.AddDependency(db)

		app.Map(http.MethodGet, "/", func(ctx *Context) error {
			require.Same(t, db, ctx.GetDependency[*testDB]())
			return nil
		})

		app.Test(httptest.NewRequest(http.MethodGet, "/", nil))
	})

	t.Run("missing panics", func(t *testing.T) {
		app := New()
		app.Map(http.MethodGet, "/", func(ctx *Context) error {
			require.Panics(t, func() { ctx.GetDependency[string]() })
			return nil
		})

		app.Test(httptest.NewRequest(http.MethodGet, "/", nil))
	})

	t.Run("wrong type panics", func(t *testing.T) {
		app := New()
		app.AddDependency(42)

		app.Map(http.MethodGet, "/", func(ctx *Context) error {
			require.Panics(t, func() { ctx.GetDependency[string]() })
			return nil
		})

		app.Test(httptest.NewRequest(http.MethodGet, "/", nil))
	})

	t.Run("nil panics", func(t *testing.T) {
		app := New()
		require.Panics(t, func() { app.AddDependency((*testDB)(nil)) })
	})
}

func TestDependencyContainer(t *testing.T) {
	type database struct{ dsn string }

	t.Run("set registers concrete type", func(t *testing.T) {
		var dependencies DependencyContainer
		db := &database{dsn: "postgres://localhost"}

		dependencies.Set(db)

		require.Same(t, db, dependencies.Get[*database]())
	})

	t.Run("set under interface type", func(t *testing.T) {
		var dependencies DependencyContainer
		svc := newStubA()

		dependencies.Set(stubServiceAAPI(svc))

		require.Same(t, svc, dependencies.Get[stubServiceAAPI]())
		require.PanicsWithValue(t, "dependency not found: *moon.stubServiceA", func() {
			dependencies.Get[*stubServiceA]()
		})
	})

	t.Run("duplicate type panics", func(t *testing.T) {
		var dependencies DependencyContainer
		dependencies.Set("a")

		require.PanicsWithValue(t, "dependency of type: string is already registered", func() {
			dependencies.Set("b")
		})
	})

	t.Run("delete removes dependency", func(t *testing.T) {
		var dependencies DependencyContainer
		dependencies.Set("a")

		dependencies.Delete[string]()

		require.PanicsWithValue(t, "dependency not found: string", func() {
			dependencies.Get[string]()
		})
	})

	t.Run("delete missing is a no-op", func(t *testing.T) {
		var dependencies DependencyContainer
		require.NotPanics(t, func() { dependencies.Delete[string]() })
	})

	t.Run("nil panics", func(t *testing.T) {
		var dependencies DependencyContainer
		require.PanicsWithValue(t, "dependency cannot be nil", func() {
			dependencies.Set((*database)(nil))
		})
		require.PanicsWithValue(t, "dependency cannot be nil", func() {
			dependencies.Set[any](nil)
		})
	})
}

func TestServiceConstructor_Dependencies(t *testing.T) {
	type config struct{ dsn string }

	t.Run("constructor gets registered dependency", func(t *testing.T) {
		app := New()
		cfg := config{dsn: "postgres://localhost"}
		app.AddDependency(cfg)

		app.AddService(func(dependencies *DependencyContainer) Service {
			require.Equal(t, cfg, dependencies.Get[config]())
			return newStubA()
		})

		require.NoError(t, app.StartServices())
		t.Cleanup(app.StopServices)
	})

	t.Run("missing dependency panics", func(t *testing.T) {
		app := New()
		app.AddService(func(dependencies *DependencyContainer) Service {
			require.PanicsWithValue(t, "dependency not found: string", func() {
				dependencies.Get[string]()
			})
			return newStubA()
		})

		require.NoError(t, app.StartServices())
		t.Cleanup(app.StopServices)
	})
}
