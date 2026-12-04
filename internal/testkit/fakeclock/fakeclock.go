// Package fakeclock is a manual clock for tests: time moves only when the
// test calls Advance, and timers fire then, in time order. It satisfies
// a2a.Clock, and its Now fits fakecontroller.WithClock, so one clock can
// drive the forwarder's timers and the fake controller's scripted tasks.
package fakeclock

import (
	"sort"
	"sync"
	"testing"
	"time"
)

// Clock is a manual clock. Safe for concurrent use.
type Clock struct {
	mu     sync.Mutex
	now    time.Time
	seq    int
	timers []*timer
}

type timer struct {
	at  time.Time
	seq int
	f   func()
}

// New starts a clock at start.
func New(start time.Time) *Clock { return &Clock{now: start} }

// Now is the clock's current time.
func (c *Clock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

// AfterFunc schedules f for d from now. f runs in its own goroutine when
// Advance passes its time. stop removes it if it hasn't fired.
func (c *Clock) AfterFunc(d time.Duration, f func()) (stop func() bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.seq++
	t := &timer{at: c.now.Add(d), seq: c.seq, f: f}
	c.timers = append(c.timers, t)
	return func() bool {
		c.mu.Lock()
		defer c.mu.Unlock()
		for i, x := range c.timers {
			if x == t {
				c.timers = append(c.timers[:i], c.timers[i+1:]...)
				return true
			}
		}
		return false
	}
}

// Advance moves time on by d and fires every timer that is due, oldest
// first, each in its own goroutine.
func (c *Clock) Advance(d time.Duration) {
	c.mu.Lock()
	c.now = c.now.Add(d)
	var due, rest []*timer
	for _, t := range c.timers {
		if !t.at.After(c.now) {
			due = append(due, t)
		} else {
			rest = append(rest, t)
		}
	}
	c.timers = rest
	c.mu.Unlock()
	sort.Slice(due, func(i, j int) bool {
		if due[i].at.Equal(due[j].at) {
			return due[i].seq < due[j].seq
		}
		return due[i].at.Before(due[j].at)
	})
	for _, t := range due {
		go t.f()
	}
}

// Timers is the number of timers waiting.
func (c *Clock) Timers() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.timers)
}

// WaitTimers waits (in real time, up to 10 s) until at least n timers are
// waiting, so a test advances only once the code under test has armed them.
func (c *Clock) WaitTimers(t testing.TB, n int) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if c.Timers() >= n {
			return
		}
		time.Sleep(2 * time.Millisecond)
	}
	t.Fatalf("fakeclock: %d timers waiting after 10 s, want %d", c.Timers(), n)
}
