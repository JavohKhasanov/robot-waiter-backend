// Package clock lets services read time through an interface so tests can
// control business dates, timers and timeouts.
package clock

import "time"

type Clock interface {
	Now() time.Time
}

type System struct{}

func (System) Now() time.Time { return time.Now() }

// Fixed always returns T. For tests.
type Fixed struct{ T time.Time }

func (f Fixed) Now() time.Time { return f.T }
