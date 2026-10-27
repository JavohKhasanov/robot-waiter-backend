package sim

import (
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"time"
)

// Handler serves the parts of the robot's LAN API the server uses, plus
// /_sim/* to inspect the simulation and inject faults.
func (s *Sim) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /device/info", s.deviceInfo)
	mux.HandleFunc("GET /device/info/brief", s.deviceInfo)
	mux.HandleFunc("GET /chassis/current-map", s.currentMap)
	mux.HandleFunc("GET /chassis/pose", s.currentPose)
	mux.HandleFunc("GET /maps/{id}", s.mapDetail)
	mux.HandleFunc("GET /chassis/moves", s.listMoves)
	mux.HandleFunc("GET /chassis/moves/{id}", s.getMove)
	mux.HandleFunc("POST /chassis/moves", s.createMove)
	mux.HandleFunc("PATCH /chassis/moves/{id}", s.cancelMove) // "current" or the current move's id
	mux.HandleFunc("GET /ws/v2/topics", s.serveTopics)

	mux.HandleFunc("GET /_sim", s.inspect)
	mux.HandleFunc("POST /_sim/state", s.setOverride)
	mux.HandleFunc("POST /_sim/fail", s.failMove)
	return mux
}

func (s *Sim) deviceInfo(w http.ResponseWriter, _ *http.Request) {
	// Model and versions of the demo robot; the serial is not its.
	writeJSON(w, http.StatusOK, map[string]any{
		"rosversion": "1.16.0", "rosdistro": "noetic", "axbot_version": "2.14.8-opi64",
		"device": map[string]any{"model": "caracal_v2", "sn": "simulator", "name": "caracal_sim"},
	})
}

func (s *Sim) currentMap(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{"id": MapID, "uid": MapUID, "map_name": MapName, "map_version": 1, "overlays_version": 1})
}

func (s *Sim) currentPose(w http.ResponseWriter, _ *http.Request) {
	s.mu.Lock()
	s.advanceLocked(s.clock.Now())
	p := s.pose
	s.mu.Unlock()
	writeJSON(w, http.StatusOK, map[string]any{"pos": []float64{p.X, p.Y}, "ori": p.Ori})
}

func (s *Sim) mapDetail(w http.ResponseWriter, r *http.Request) {
	if r.PathValue("id") != strconv.Itoa(MapID) {
		writeError(w, http.StatusNotFound, "map not found")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"id": MapID, "uid": MapUID, "map_name": MapName, "overlays": overlays(s.points)})
}

// listMoves is newest first and, like the robot's, without targets.
func (s *Sim) listMoves(w http.ResponseWriter, _ *http.Request) {
	s.mu.Lock()
	s.advanceLocked(s.clock.Now())
	out := make([]map[string]any, 0, len(s.moves))
	for i := len(s.moves) - 1; i >= 0; i-- {
		m := s.moves[i]
		out = append(out, map[string]any{
			"id": m.ID, "creator": m.Creator, "state": m.State, "type": m.Type,
			"fail_reason": m.Fail, "fail_reason_str": failName(m.Fail) + " - " + failText(m.Fail), "fail_message": "",
			"create_time": m.Created.Unix(), "last_modified_time": m.Modified.Unix(),
		})
	}
	s.mu.Unlock()
	writeJSON(w, http.StatusOK, out)
}

func (s *Sim) getMove(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.Atoi(r.PathValue("id"))
	if err != nil {
		writeError(w, http.StatusNotFound, "move not found")
		return
	}
	s.mu.Lock()
	s.advanceLocked(s.clock.Now())
	m := s.findLocked(id)
	var body map[string]any
	if m != nil {
		body = moveDetail(m)
	}
	s.mu.Unlock()
	if m == nil {
		writeError(w, http.StatusNotFound, "move not found")
		return
	}
	writeJSON(w, http.StatusOK, body)
}

// moveDetail has the fields of move 1180 in the field test.
func moveDetail(m *move) map[string]any {
	return map[string]any{
		"id":                 m.ID,
		"creator":            m.Creator,
		"state":              m.State,
		"type":               m.Type,
		"target_x":           m.Target.X,
		"target_y":           m.Target.Y,
		"target_z":           0.0,
		"target_ori":         m.Ori,
		"target_accuracy":    m.Accuracy,
		"use_target_zone":    nil,
		"is_charging":        nil,
		"charge_retry_count": m.Retries,
		"fail_reason":        m.Fail,
		"fail_reason_str":    failName(m.Fail) + " - " + failText(m.Fail),
		"fail_message":       "none",
		"create_time":        m.Created.Unix(),
		"last_modified_time": m.Modified.Unix(),
		"route_coordinates":  nil,
		"properties":         map[string]any{},
	}
}

type moveRequest struct {
	Creator          string   `json:"creator"`
	Type             string   `json:"type"`
	TargetX          *float64 `json:"target_x"`
	TargetY          *float64 `json:"target_y"`
	TargetOri        *float64 `json:"target_ori"`
	Accuracy         *float64 `json:"target_accuracy"`
	ChargeRetryCount int      `json:"charge_retry_count"`
}

// errBadRequest is a move the robot would refuse.
func errBadRequest(msg string) error { return errors.New(msg) }

func (s *Sim) createMove(w http.ResponseWriter, r *http.Request) {
	var req moveRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "bad JSON: "+err.Error())
		return
	}
	s.mu.Lock()
	m, err := s.startLocked(s.clock.Now(), req)
	s.mu.Unlock()
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"id": m.ID})
}

func (s *Sim) cancelMove(w http.ResponseWriter, r *http.Request) {
	var body struct {
		State string `json:"state"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.State != "cancelled" {
		writeError(w, http.StatusBadRequest, `only {"state": "cancelled"} is supported`)
		return
	}
	now := s.clock.Now()
	s.mu.Lock()
	s.advanceLocked(now)
	m := s.cur
	ok := m != nil && (r.PathValue("id") == "current" || r.PathValue("id") == strconv.Itoa(m.ID))
	if ok && !m.terminal() {
		m.State, m.Modified = "cancelled", now
	}
	s.mu.Unlock()
	if !ok {
		writeError(w, http.StatusNotFound, "no current move")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"state": "cancelled"})
}

func (s *Sim) inspect(w http.ResponseWriter, _ *http.Request) {
	now := s.clock.Now()
	s.mu.Lock()
	s.advanceLocked(now)
	body := map[string]any{
		"trace":        s.trace.Name,
		"trace_at":     s.trace.pos(s.elapsed(now)).Round(time.Millisecond).String(),
		"pose":         map[string]float64{"x": s.pose.X, "y": s.pose.Y, "ori": s.pose.Ori},
		"on_charger":   s.onChargerLocked(),
		"wheel_faults": s.wheelFaultsLocked(now),
		"override":     s.override,
	}
	if s.cur != nil {
		body["current_move"] = moveDetail(s.cur)
	}
	s.mu.Unlock()
	writeJSON(w, http.StatusOK, body)
}

// setOverride merges the given fields; {"reset": true} drops them all.
func (s *Sim) setOverride(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Override
		Reset bool `json:"reset"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeError(w, http.StatusBadRequest, "bad JSON: "+err.Error())
		return
	}
	s.mu.Lock()
	s.advanceLocked(s.clock.Now()) // time so far ran under the old state
	if body.Reset {
		s.override = Override{}
	}
	o := &s.override
	if body.EmergencyStop != nil {
		o.EmergencyStop = body.EmergencyStop
	}
	if body.ControlMode != nil {
		o.ControlMode = body.ControlMode
	}
	if body.WheelError != nil {
		o.WheelError = body.WheelError
	}
	if body.PositionLost != nil {
		o.PositionLost = body.PositionLost
	}
	out := s.override
	s.mu.Unlock()
	writeJSON(w, http.StatusOK, out)
}

// failMove ends the current move as failed with a vendor code, e.g.
// {"code": 15} for MoveTimeout.
func (s *Sim) failMove(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Code int `json:"code"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.Code <= 0 {
		writeError(w, http.StatusBadRequest, `send {"code": <MoveFailReason>}`)
		return
	}
	now := s.clock.Now()
	s.mu.Lock()
	s.advanceLocked(now)
	m := s.cur
	ok := m != nil && !m.terminal()
	if ok {
		m.State, m.Fail, m.Modified = "failed", body.Code, now
	}
	s.mu.Unlock()
	if !ok {
		writeError(w, http.StatusConflict, "no move is running")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"id": m.ID, "state": "failed", "fail_reason": body.Code})
}

// Move failure codes from the REST book (MoveFailReason), the ones a
// delivery robot meets.
var failReasons = map[int][2]string{
	0:   {"none", "None"},
	1:   {"unknown", "Unknown reason"},
	9:   {"CalculationFailed", "Roads are not connected"},
	11:  {"NoGlobalPath", "No global path available"},
	14:  {"PlanningTimeout", "Path planning unsuccessful for a long time"},
	15:  {"MoveTimeout", "Path planning successful, move timeout"},
	17:  {"PowerCableConnected", "Currently charging with cable"},
	100: {"ChargeRetryCountExceeded", "Charge retry count exceeded"},
	104: {"AlreadyInCharging", "Currently already charging"},
}

func failName(code int) string {
	if r, ok := failReasons[code]; ok {
		return r[0]
	}
	return failReasons[1][0]
}

func failText(code int) string {
	if r, ok := failReasons[code]; ok {
		return r[1]
	}
	return failReasons[1][1]
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v) // the client hung up; nothing to do
}

func writeError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"detail": msg})
}
