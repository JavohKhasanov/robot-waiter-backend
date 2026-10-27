package sim

import (
	"encoding/json"
	"math"
	"time"
)

// Topics the simulator writes itself; the trace's own copies are only the
// starting point.
const (
	topicPose = "/tracked_pose"
	topicPlan = "/planning_state"
)

// healthyWheel stands in when a trace was recorded without /wheel_state:
// the robot always sends it, the recorder just did not ask.
var healthyWheel = json.RawMessage(`{"topic": "/wheel_state", "control_mode": "auto", "emergency_stop_pressed": false, "error_msg": ""}`)

// idlePlan is the robot's /planning_state with no move, as recorded on
// 26.10.2026; it shapes the simulator's own messages when a trace has none.
var idlePlan = json.RawMessage(`{"topic": "/planning_state", "action_id": 0, "action_type": "none", "creator": "", "move_state": "idle", "fail_reason": 0, "fail_reason_str": "none", "remaining_distance": 0.0, "target_poses": [], "move_intent": "none", "intent_target_pose": {"pos": [0.0, 0.0], "ori": 0.0}, "stuck_state": "none", "expected_cargo_action": "none", "going_back_to_charger": false, "charger_pose": {"pos": [0.0, 0.0], "ori": 0.0}, "map_uid": "6a6c7b24cab4f82b7b255d77"}`)

// messageLocked returns the robot's current message on topic, or nil.
func (s *Sim) messageLocked(now time.Time, topic string) json.RawMessage {
	switch topic {
	case topicPose:
		return s.poseMessageLocked()
	case topicPlan:
		return s.planMessageLocked()
	}
	raw := s.trace.latest(s.trace.pos(s.elapsed(now)))[topic]
	if topic == "/wheel_state" && raw == nil {
		raw = healthyWheel
	}
	if raw == nil {
		return nil
	}
	return s.adjustLocked(topic, raw)
}

// adjustLocked rewrites a replayed message where the simulation has moved
// on from the recording: overrides, and a battery that is not charging
// once the robot has left its charger.
func (s *Sim) adjustLocked(topic string, raw json.RawMessage) json.RawMessage {
	switch topic {
	case "/wheel_state":
		o := s.override
		if o.EmergencyStop == nil && o.ControlMode == nil && o.WheelError == nil {
			return raw
		}
		return patch(raw, func(m map[string]any) {
			if o.EmergencyStop != nil {
				m["emergency_stop_pressed"] = *o.EmergencyStop
			}
			if o.ControlMode != nil {
				m["control_mode"] = *o.ControlMode
			}
			if o.WheelError != nil {
				m["error_msg"] = *o.WheelError
			}
		})
	case "/slam/state":
		if s.override.PositionLost == nil || !*s.override.PositionLost {
			return raw
		}
		return patch(raw, func(m map[string]any) {
			m["reliable"], m["lidar_reliable"], m["position_quality"] = false, false, 1
		})
	case "/battery_state":
		if s.onChargerLocked() {
			return raw
		}
		return patch(raw, func(m map[string]any) {
			m["power_supply_status"], m["current"] = "discharging", 1.6
		})
	}
	return raw
}

func patch(raw json.RawMessage, fn func(map[string]any)) json.RawMessage {
	var m map[string]any
	if json.Unmarshal(raw, &m) != nil {
		return raw
	}
	fn(m)
	b, err := json.Marshal(m)
	if err != nil {
		return raw
	}
	return b
}

// wheelFaultsLocked lists what keeps the wheels from driving now.
func (s *Sim) wheelFaultsLocked(now time.Time) []string {
	var w struct {
		ControlMode   string `json:"control_mode"`
		EmergencyStop bool   `json:"emergency_stop_pressed"`
		ErrorMsg      string `json:"error_msg"`
	}
	_ = json.Unmarshal(s.messageLocked(now, "/wheel_state"), &w) // our own JSON
	var out []string
	if w.EmergencyStop {
		out = append(out, "emergency stop")
	}
	if w.ControlMode != "auto" {
		out = append(out, "control mode "+w.ControlMode)
	}
	if w.ErrorMsg != "" {
		out = append(out, w.ErrorMsg)
	}
	if s.override.PositionLost != nil && *s.override.PositionLost {
		out = append(out, "position lost")
	}
	return out
}

func (s *Sim) poseMessageLocked() json.RawMessage {
	b, _ := json.Marshal(map[string]any{
		"topic": topicPose,
		"pos":   []float64{round(s.pose.X, 4), round(s.pose.Y, 4)},
		"ori":   round(s.pose.Ori, 2),
	})
	return b
}

// planMessageLocked is /planning_state in the shape the robot sent in the
// recording, filled from the current move.
func (s *Sim) planMessageLocked() json.RawMessage {
	if !s.commands {
		if raw, ok := s.trace.first(topicPlan); ok {
			return raw
		}
	}
	m := map[string]any{}
	for k, v := range s.plan {
		m[k] = v
	}
	m["topic"] = topicPlan
	mv := s.cur
	if mv == nil {
		m["action_id"], m["action_type"], m["creator"], m["move_state"] = 0, "none", "", "idle"
		m["remaining_distance"], m["target_poses"] = 0.0, []any{}
	} else {
		m["action_id"], m["action_type"], m["creator"], m["move_state"] = mv.ID, mv.Type, mv.Creator, mv.State
		m["remaining_distance"] = round(mv.Dist-mv.Done, 3)
		m["target_poses"] = []any{map[string]any{"pos": []float64{mv.Target.X, mv.Target.Y}, "ori": mv.Target.Ori}}
		m["going_back_to_charger"] = mv.Type == "charge" && !mv.terminal()
	}
	m["fail_reason"], m["fail_reason_str"] = 0, "none"
	if mv != nil && mv.State == "failed" {
		m["fail_reason"], m["fail_reason_str"] = mv.Fail, failName(mv.Fail)
	}
	b, _ := json.Marshal(m)
	return b
}

func round(v float64, places int) float64 {
	p := math.Pow(10, float64(places))
	return math.Round(v*p) / p
}
