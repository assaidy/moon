package moon

// OnPreAppStart registers f to run in [App.Start] before any service starts.
// Hooks run synchronously in registration order and receive the app's
// [DependencyContainer], so they can read dependencies registered with
// [App.AddDependency] and add dependencies for services and handlers.
//
// Use it for work that must happen before services are constructed. It panics
// when f is nil.
func (me *App) OnPreAppStart(f func(*DependencyContainer)) {
	Assert(f != nil, "hook func cannot be nil")
	me.preAppStartHooks = append(me.preAppStartHooks, f)
}

// OnPostAppShutdown registers f to run in [App.Shutdown] after the HTTP server
// has shut down and all started services have stopped. Hooks run synchronously
// in registration order and receive the app's [DependencyContainer]. A hook
// that needs service dependencies should register with [App.OnPostServerShutdown]
// instead, because services have already removed their dependencies here.
//
// It panics when f is nil.
func (me *App) OnPostAppShutdown(f func(*DependencyContainer)) {
	Assert(f != nil, "hook func cannot be nil")
	me.postAppShutdownHooks = append(me.postAppShutdownHooks, f)
}

// OnPreServerStart registers f to run in [App.Start] after all services have
// started and the listener is bound, but before the HTTP server accepts
// requests. Hooks run synchronously in registration order and receive the
// app's [DependencyContainer], so they can read dependencies registered by
// services that have already started.
//
// It is the usual place to wire resources created before the app was
// configured, such as giving a limiter storage its Redis client. It panics
// when f is nil.
func (me *App) OnPreServerStart(f func(*DependencyContainer)) {
	Assert(f != nil, "hook func cannot be nil")
	me.preServerStartHooks = append(me.preServerStartHooks, f)
}

// OnPostServerShutdown registers f to run in [App.Shutdown] after the HTTP
// server has shut down and before services are stopped. Hooks run
// synchronously in registration order and receive the app's
// [DependencyContainer], so service dependencies are still available.
//
// It is the usual place to stop background work started in
// [App.OnPreServerStart], such as storage cleanup. It panics when f is nil.
func (me *App) OnPostServerShutdown(f func(*DependencyContainer)) {
	Assert(f != nil, "hook func cannot be nil")
	me.postServerShutdownHooks = append(me.postServerShutdownHooks, f)
}

// OnPreTest registers f to run in [App.Test] before the request is dispatched.
// It runs on every Test call and receives the app's [DependencyContainer], so
// resources normally started by [App.Start] can be prepared without starting
// the app.
//
// It panics when f is nil.
func (me *App) OnPreTest(f func(*DependencyContainer)) {
	Assert(f != nil, "hook func cannot be nil")
	me.preTestHooks = append(me.preTestHooks, f)
}

// OnPostTest registers f to run in [App.Test] after the request is dispatched.
// It runs on every Test call and receives the app's [DependencyContainer], so
// resources prepared by [App.OnPreTest] can be cleaned up.
//
// It panics when f is nil.
func (me *App) OnPostTest(f func(*DependencyContainer)) {
	Assert(f != nil, "hook func cannot be nil")
	me.postTestHooks = append(me.postTestHooks, f)
}

// runHooks calls hooks in registration order, with the app's dependency
// container, logging the start and end of the phase.
func (me *App) runHooks(phase string, hooks []func(*DependencyContainer)) {
	if len(hooks) == 0 {
		return
	}
	me.options.logger.Info("running hooks", "phase", phase, "count", len(hooks))
	for _, hook := range hooks {
		hook(me.dependencies)
	}
	me.options.logger.Info("hooks completed", "phase", phase, "count", len(hooks))
}
