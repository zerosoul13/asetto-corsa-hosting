package lifecycle

import "context"

// Adapter launches the server process.
type Adapter interface {
	// Launch starts the process and returns once it is observed alive.
	// ctx is cancelled to abandon a launch in progress and again once Launch
	// returns, so it must not bound the lifetime of the returned process.
	Launch(ctx context.Context) (Handle, error)
}

// Handle is a live process returned by Launch.
type Handle interface {
	// Wait blocks until the process ends. The supervisor calls it once.
	Wait() ExitInfo
	// Ready is closed once the process reports it is ready to serve. It is
	// never closed if the process ends first. A handle with no readiness probe
	// returns a closed channel.
	Ready() <-chan struct{}
	// Terminate asks the process to stop. It must not wait for the exit;
	// Wait reports it.
	Terminate() error
}
