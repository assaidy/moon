package moon

import (
	"fmt"
	"slices"
)

// ServiceConstructor builds the [Service] managed by the [App] when the
// service starts. It receives the app's [DependencyContainer], which exposes
// dependencies registered by the app and by services that started earlier.
//
// A service package can return one from its New function, so registration
// stays short: app.AddService(postgres.New(url)).
type ServiceConstructor func(dependencies *DependencyContainer) Service

// Service is a managed background resource owned by the [App].
// Services are started automatically by [App.Start] (see [App.StartServices])
// and stopped automatically by [App.Shutdown] (see [App.StopServices]).
//
// A service is not exposed to handlers directly. Register the interface users
// should depend on in Start and remove it in Stop:
//
//	func (me *database) Start(dependencies *moon.DependencyContainer) error {
//		dependencies.Set(Database(me))
//		return nil
//	}
//
//	func (me *database) Stop(dependencies *moon.DependencyContainer) error {
//		dependencies.Delete[Database]()
//		return nil
//	}
//
// Handlers and later service constructors then retrieve it through
// [Context.GetDependency] or [DependencyContainer.Get].
type Service interface {
	// Name returns a human-readable service name used in logs.
	Name() string

	// Start initializes the service. It can register dependencies, such as the
	// service's public interface, on the container.
	Start(dependencies *DependencyContainer) error

	// Stop shuts the service down. It can remove dependencies the service
	// registered in Start.
	Stop(dependencies *DependencyContainer) error

	// IsReady reports whether the service is ready for use.
	IsReady() bool
}

// CheckServicesReadiness reports whether every registered service has started
// and is ready (see [Service.IsReady]). It returns true when no services are
// registered.
func (me *App) CheckServicesReadiness() bool {
	for _, s := range me.services {
		if !s.started || !s.value.IsReady() {
			return false
		}
	}
	return true
}

type serviceInfo struct {
	build   func(*DependencyContainer) Service
	value   Service
	started bool
}

// AddService registers a [ServiceConstructor]. The constructor runs when the
// service is started (see [App.StartServices]), in registration order, and
// receives the app's [DependencyContainer]. It can read dependencies registered
// by the app or by services that have already started, and register its own
// dependencies for handlers and later services.
//
// build can be a [ServiceConstructor] or any function type with the same
// signature, so a service's New function can return its constructor directly:
//
//	app.AddService(postgres.New(os.Getenv("POSTGRES_URL")))
//
// It panics if build is nil.
func (me *App) AddService[F ~func(*DependencyContainer) Service](build F) {
	Assert(build != nil, "service constructor cannot be nil")
	me.services = append(me.services, serviceInfo{build: build})
}

// StartServices constructs and starts all registered services in registration
// order. Constructors and Start methods receive the app's
// [DependencyContainer], so they can read dependencies registered by the app or
// by services that have already started, and register their own. Services that
// are already started are left untouched, so their constructors do not run
// again.
//
// If any service fails to start, already-started services are stopped and
// discarded; the start error is returned. The failing service itself is not
// stopped. Stop methods receive the container so services that did start can
// remove the dependencies they registered.
//
// It is called automatically by [App.Start]. It is exported so tests can
// start services without listening, e.g. TestMain or TestXxx setups that
// exercise handlers via [App.Test] without binding a port.
func (me *App) StartServices() error {
	me.options.logger.Info("starting all services")

	for i, s := range me.services {
		if s.started {
			continue
		}
		service := s.build(me.dependencies)
		Assert(!IsNilValue(service), fmt.Sprintf("service constructor returned nil at index: %d", i))
		if err := service.Start(me.dependencies); err != nil {
			me.options.logger.Error("failed to start service", "name", service.Name(), "error", err)
			me.StopServices()
			return fmt.Errorf("failed to start %q service: %w", service.Name(), err)
		}
		me.services[i].value = service
		me.services[i].started = true
		me.options.logger.Info("service started", "name", service.Name())
	}

	me.options.logger.Info("all services started")
	return nil
}

// StopServices stops all started services in reverse registration order, so
// services that depend on earlier services are stopped before their
// dependencies. Each Stop method receives the app's [DependencyContainer], so a
// service can remove the dependencies it registered in Start. A failed stop is
// logged and leaves the service marked as started.
//
// It is called automatically by [App.Shutdown]. It is exported so tests that
// started services via [App.StartServices] can stop them without ever
// listening.
func (me *App) StopServices() {
	me.options.logger.Info("stopping all services")

	// stop in reverse registration order so services that depend on earlier
	// services are stopped before their dependencies.
	for i, s := range slices.Backward(me.services) {
		if !s.started {
			continue
		}
		service := s.value
		if err := service.Stop(me.dependencies); err != nil {
			me.options.logger.Error("failed to stop service", "name", service.Name(), "error", err)
			continue
		}
		me.services[i].started = false
		me.options.logger.Info("service stopped", "name", service.Name())
	}

	me.options.logger.Info("all services stopped")
}
