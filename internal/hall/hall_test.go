package hall

import (
	"testing"
	"time"
)

func TestMostUrgentWins(t *testing.T) {
	t0 := time.Date(2026, 10, 28, 12, 0, 0, 0, time.UTC)
	tb := Table{Status: Free}
	tb.raise(Served, t0)
	tb.raise(Ordered, t0.Add(time.Minute))
	tb.raise(Served, t0.Add(2*time.Minute)) // less urgent: no change
	if tb.Status != Ordered || !tb.Since.Equal(t0.Add(time.Minute)) {
		t.Fatalf("ordered beats served: %+v", tb)
	}
	tb.raise(Ordered, t0.Add(3*time.Minute)) // same status: the latest time
	if !tb.Since.Equal(t0.Add(3 * time.Minute)) {
		t.Fatalf("since follows the latest order: %v", tb.Since)
	}
	tb.raise(Problem, t0)
	if tb.Status != Problem {
		t.Fatalf("a missed delivery is the most urgent: %+v", tb)
	}
}

func TestOrderStatuses(t *testing.T) {
	for order, want := range map[string]Status{
		"new": Ordered, "accepted": Ordered, "cooking": Ordered, "ready": Ready,
		"loaded": Delivering, "delivering": Delivering, "at_table": Delivering,
		"delivered": Served, "closed": Served, "not_received": Problem,
	} {
		if got := statusOf(order); got != want {
			t.Errorf("%s: %s, want %s", order, got, want)
		}
	}
}
