package local

import (
	"encoding/json"
	"math"

	"github.com/JavohKhasanov/robot-waiter-backend/internal/robot"
)

// statusTopics are the WebSocket topics Status reads. The robot sends the
// current value of /wheel_state and /slam/state as soon as they are
// enabled, then again on every change.
var statusTopics = []string{"/tracked_pose", "/battery_state", "/wheel_state", "/slam/state"}

// telemetry is the robot's state as its topics report it.
type telemetry struct {
	pose     *robot.Pose
	battery  int // percent, -1 when unknown
	charging bool
	wheel    *wheelState
	slam     *slamState
}

type wheelState struct {
	ControlMode   string `json:"control_mode"` // auto | remote | manual
	EmergencyStop bool   `json:"emergency_stop_pressed"`
	// ErrorMsg is set while the motors report a fault, e.g.
	// "Amps left: BIT[15](DISCONNECT_ERROR)…" seen on the demo robot.
	ErrorMsg string `json:"error_msg"`
}

type slamState struct {
	State    string `json:"state"`
	Reliable *bool  `json:"reliable"` // false: the robot lost its position
}

// readTelemetry decodes the latest message of each topic; a missing or
// unreadable topic leaves its part unknown.
func readTelemetry(msgs map[string]json.RawMessage) telemetry {
	t := telemetry{battery: -1}
	var pose struct {
		Pos []float64 `json:"pos"`
		Ori float64   `json:"ori"`
	}
	if json.Unmarshal(msgs["/tracked_pose"], &pose) == nil && len(pose.Pos) == 2 {
		t.pose = &robot.Pose{X: pose.Pos[0], Y: pose.Pos[1], Yaw: pose.Ori}
	}
	var bat struct {
		Percentage *float64 `json:"percentage"`
		Status     string   `json:"power_supply_status"` // charging | discharging | full
	}
	if json.Unmarshal(msgs["/battery_state"], &bat) == nil && bat.Percentage != nil {
		t.battery = int(math.Round(*bat.Percentage * 100))
		t.charging = bat.Status == "charging" || bat.Status == "full"
	}
	var w wheelState
	if json.Unmarshal(msgs["/wheel_state"], &w) == nil && w.ControlMode != "" {
		t.wheel = &w
	}
	var s slamState
	if json.Unmarshal(msgs["/slam/state"], &s) == nil && s.State != "" {
		t.slam = &s
	}
	return t
}

// faults applies the rule from the field test (docs/03): no trip for a
// robot whose wheels report an error or that is not in auto mode.
func (t telemetry) faults() []robot.Fault {
	var out []robot.Fault
	if t.wheel == nil {
		return append(out, robot.Fault{Code: robot.FaultUnknownState, Detail: "no /wheel_state from the robot"})
	}
	if t.wheel.EmergencyStop {
		out = append(out, robot.Fault{Code: robot.FaultEmergencyStop})
	}
	if t.wheel.ControlMode != "auto" {
		out = append(out, robot.Fault{Code: robot.FaultManualControl, Detail: "control mode " + t.wheel.ControlMode})
	}
	if t.wheel.ErrorMsg != "" {
		out = append(out, robot.Fault{Code: robot.FaultDrive, Detail: t.wheel.ErrorMsg})
	}
	if t.slam != nil && t.slam.Reliable != nil && !*t.slam.Reliable {
		out = append(out, robot.Fault{Code: robot.FaultPositionLost, Detail: "slam " + t.slam.State})
	}
	return out
}
