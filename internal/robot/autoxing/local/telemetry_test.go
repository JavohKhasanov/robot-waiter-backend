package local

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/JavohKhasanov/robot-waiter-backend/internal/robot"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/robot/autoxing/sim"
)

// TestTelemetryFromFieldTraces reads the messages recorded on the demo
// robot on 26.10.2026 in order, as Status would see them at each point.
func TestTelemetryFromFieldTraces(t *testing.T) {
	cases := []struct {
		trace string
		// faults after each /wheel_state message of the trace
		want [][]robot.FaultCode
	}{
		{"charger-ok", [][]robot.FaultCode{nil}},
		{"charger-motor-fault", [][]robot.FaultCode{
			{robot.FaultDrive},
			{robot.FaultManualControl, robot.FaultDrive},
		}},
	}
	for _, c := range cases {
		t.Run(c.trace, func(t *testing.T) {
			tr, err := sim.LoadTrace(c.trace)
			if err != nil {
				t.Fatal(err)
			}
			latest := map[string]json.RawMessage{}
			var seen int
			for _, f := range tr.Frames {
				latest[f.Topic] = f.Raw
				if f.Topic != "/wheel_state" {
					continue
				}
				tel := readTelemetry(latest)
				var got []robot.FaultCode
				for _, fl := range tel.faults() {
					got = append(got, fl.Code)
				}
				if seen >= len(c.want) || !equal(got, c.want[seen]) {
					t.Fatalf("wheel_state #%d %s: faults %v", seen+1, f.Raw, got)
				}
				seen++
				if tel.battery != 100 || !tel.charging || tel.pose == nil || tel.slam == nil {
					t.Fatalf("docked robot: %+v", tel)
				}
			}
			if seen != len(c.want) {
				t.Fatalf("saw %d wheel states, want %d", seen, len(c.want))
			}
		})
	}
}

func TestFaultRules(t *testing.T) {
	tel := readTelemetry(map[string]json.RawMessage{
		"/battery_state": json.RawMessage(`{"percentage": 0.64, "power_supply_status": "discharging"}`),
	})
	if f := tel.faults(); len(f) != 1 || f[0].Code != robot.FaultUnknownState {
		t.Fatalf("no wheel state must not pass as healthy: %v", f)
	}
	if tel.battery != 64 || tel.charging {
		t.Fatalf("battery: %+v", tel)
	}

	tel = readTelemetry(map[string]json.RawMessage{
		"/wheel_state": json.RawMessage(`{"control_mode": "auto", "emergency_stop_pressed": true, "error_msg": ""}`),
		"/slam/state":  json.RawMessage(`{"state": "positioning", "reliable": false}`),
	})
	var got []string
	for _, f := range tel.faults() {
		got = append(got, f.String())
	}
	if strings.Join(got, "; ") != "emergency_stop; position_lost: slam positioning" {
		t.Fatalf("faults: %v", got)
	}
}

func equal(a, b []robot.FaultCode) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}
