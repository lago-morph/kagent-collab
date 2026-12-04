package a2a

import "time"

// Clock is the forwarder's time source for its timers: the queue's retry
// timer (a2a.queue.retryInterval) and the task watcher's poll
// (a2a.watch.pollInterval). Tests use a fake clock (internal/testkit/fakeclock)
// so retries and polls happen exactly when the test moves time on. The
// per-attempt a2a.sendTimeout is a context deadline and always uses real time.
type Clock interface {
	Now() time.Time
	// AfterFunc calls f in its own goroutine once d has passed. stop cancels
	// the call if it has not happened yet and reports whether it did.
	AfterFunc(d time.Duration, f func()) (stop func() bool)
}

// realClock is the wall clock.
type realClock struct{}

func (realClock) Now() time.Time { return time.Now() }

func (realClock) AfterFunc(d time.Duration, f func()) func() bool {
	return time.AfterFunc(d, f).Stop
}
