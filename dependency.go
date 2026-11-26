package moon

import (
	"fmt"
	"reflect"
	"sync"
)

// DependencyContainer stores typed dependencies shared by the app and its
// services. It is safe for concurrent use.
//
// Dependencies are keyed by type. Register a value with
// [DependencyContainer.Set] and retrieve it with [DependencyContainer.Get].
// A service can register its public interface while it starts:
//
//	func (me *database) Start(dependencies *moon.DependencyContainer) error {
//		dependencies.Set(Database(me))
//		return nil
//	}
//
// and remove it when it stops:
//
//	func (me *database) Stop(dependencies *moon.DependencyContainer) error {
//		dependencies.Delete[Database]()
//		return nil
//	}
type DependencyContainer struct {
	values sync.Map
}

// Set registers value under T. T is usually inferred from value. Convert the
// value to an interface type, or pass T explicitly, to register it under that
// interface:
//
//	dependencies.Set(Database(database))
//	dependencies.Set[Database](database)
//
// It panics if value is nil or if T is already registered.
func (me *DependencyContainer) Set[T any](value T) {
	Assert(!IsNilValue(value), "dependency cannot be nil")
	t := reflect.TypeFor[T]()
	_, ok := me.values.LoadOrStore(t, value)
	Assert(!ok, fmt.Sprintf("dependency of type: %s is already registered", t.String()))
}

// Get returns the dependency registered under T. It panics when no dependency
// of that type is registered.
func (me *DependencyContainer) Get[T any]() T {
	t := reflect.TypeFor[T]()
	value, ok := me.values.Load(t)
	Assert(ok, "dependency not found: "+t.String())
	return value.(T)
}

// Delete removes the dependency registered under T. It is a no-op when no
// dependency of that type is registered.
func (me *DependencyContainer) Delete[T any]() {
	me.values.Delete(reflect.TypeFor[T]())
}

// AddDependency registers a dependency that can be retrieved through
// [Context.GetDependency]. T is usually inferred from value. Convert the value
// to an interface type, or pass T explicitly, to register it under that
// interface. The dependency must not be nil.
// It panics if a dependency of the same type is already registered.
func (me *App) AddDependency[T any](value T) {
	me.dependencies.Set(value)
}

// GetDependency returns the dependency registered for T through
// [App.AddDependency] or by a started service. It panics when no dependency of
// that type is registered.
func (me *Context) GetDependency[T any]() T {
	return me.app.dependencies.Get[T]()
}
