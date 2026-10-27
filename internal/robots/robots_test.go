package robots

import (
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/JavohKhasanov/robot-waiter-backend/internal/robot"
)

func TestStatusChangeJournalsLossAndNewFaults(t *testing.T) {
	r := Robot{ID: uuid.New(), Name: "Mars"}
	at := time.Now()
	ok := robot.Status{Online: true, CheckedAt: at}
	estop := robot.Status{Online: true, CheckedAt: at, Faults: []robot.Fault{{Code: robot.FaultEmergencyStop}}}
	gone := robot.Status{Online: false, Detail: "connection refused", CheckedAt: at}

	for name, c := range map[string]struct {
		before, now robot.Status
		code        string
	}{
		"goes offline":           {ok, gone, "robot_offline"},
		"offline at the start":   {robot.Status{}, gone, "robot_offline"},
		"stays offline":          {gone, gone, ""},
		"comes back":             {gone, ok, ""},
		"emergency stop pressed": {ok, estop, "robot_fault"},
		"emergency stop held":    {estop, estop, ""},
		"fault clears":           {estop, ok, ""},
	} {
		e, logged := statusChange(r, c.before, c.now)
		if got := map[bool]string{true: e.Code, false: ""}[logged]; got != c.code {
			t.Errorf("%s: logged %q, want %q", name, got, c.code)
		}
	}
}
