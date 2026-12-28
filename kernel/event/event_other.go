//go:build !linux || hosttest

package event

import (
	"sync/atomic"
	"time"
)

// Waiter on a host that tests the kernel's packages: there are no events
// (on Linux the tests are built with the tag hosttest, see the Makefile).
type Waiter struct{ word *uint32 }

func New(word *uint32) *Waiter { return &Waiter{word} }

func (w *Waiter) Wait(seen uint32, timeout time.Duration) Result {
	for start := time.Now(); atomic.LoadUint32(w.word) == seen; time.Sleep(time.Millisecond) {
		if timeout > 0 && time.Since(start) >= timeout {
			return TimedOut
		}
	}
	return Woken
}
