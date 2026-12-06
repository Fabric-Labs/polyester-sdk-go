// Package clock is the wall clock the SDK reads to turn a time an answer
// names, such as the HTTP date of a Retry-After header, into a delay.
// Production reads the wall clock; a test replaces it so the delay does not
// depend on when the test runs.
package clock

import (
	"sync/atomic"
	"time"
)

var now atomic.Pointer[func() time.Time]

// Now returns the current time: the wall clock's, or the replacement's while
// a test has one set.
func Now() time.Time {
	if f := now.Load(); f != nil {
		return (*f)()
	}
	return time.Now()
}

// Set makes Now read f until the returned restore is called. Tests that set
// it must not run in parallel with tests that read it.
func Set(f func() time.Time) (restore func()) {
	saved := now.Swap(&f)
	return func() { now.Store(saved) }
}
