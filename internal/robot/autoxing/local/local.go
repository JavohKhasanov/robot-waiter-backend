// Package local talks to the AutoXing REST and WebSocket API served by the
// robot itself on the LAN (port 8090). It needs no internet. It covers what
// the chassis layer offers: device info, the map and its points, pose and
// battery, and single-target moves. Deliveries with trays, lights and the
// pickup gate run through the cloud task API instead (see package cloud).
package local

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/JavohKhasanov/robot-waiter-backend/internal/robot"
)

const (
	defaultPort    = "8090"
	requestTimeout = 10 * time.Second
	// Shown in the robot's move history to tell our moves from others.
	creator = "robot-waiter"
)

type Client struct {
	t    Transport
	base string // where the API is reached, for display
}

// New accepts "192.168.100.192", "192.168.100.192:8090" or a full URL.
func New(addr string) (*Client, error) {
	addr = strings.TrimSpace(addr)
	if addr == "" {
		return nil, errors.New("local: robot address is empty")
	}
	if !strings.Contains(addr, "://") {
		addr = "http://" + addr
	}
	u, err := url.Parse(addr)
	if err != nil || u.Host == "" {
		return nil, fmt.Errorf("local: bad robot address %q", addr)
	}
	if u.Port() == "" {
		u.Host += ":" + defaultPort
	}
	base := u.Scheme + "://" + u.Host
	return &Client{t: &lan{base: base, http: &http.Client{Timeout: requestTimeout}}, base: base}, nil
}

// Via talks to the robot's API over another transport, such as the
// robot's own app relaying it to a server outside the LAN. label is what
// Base reports.
func Via(t Transport, label string) *Client { return &Client{t: t, base: label} }

func (c *Client) Base() string { return c.base }

type DeviceInfo struct {
	AxbotVersion string `json:"axbot_version"`
	Device       struct {
		Model string `json:"model"`
	} `json:"device"`
}

func (c *Client) DeviceInfo(ctx context.Context) (DeviceInfo, error) {
	var d DeviceInfo
	return d, c.do(ctx, http.MethodGet, "/device/info/brief", nil, &d)
}

type Map struct {
	ID              int    `json:"id"`
	UID             string `json:"uid"`
	Name            string `json:"map_name"`
	OverlaysVersion int    `json:"overlays_version"`
}

func (c *Client) CurrentMap(ctx context.Context) (Map, error) {
	var m Map
	return m, c.do(ctx, http.MethodGet, "/chassis/current-map", nil, &m)
}

// Points reads the named points of a map from its GeoJSON overlays.
func (c *Client) Points(ctx context.Context, mapID int) ([]robot.Point, error) {
	var m struct {
		Overlays json.RawMessage `json:"overlays"`
	}
	if err := c.do(ctx, http.MethodGet, fmt.Sprintf("/maps/%d", mapID), nil, &m); err != nil {
		return nil, err
	}
	return parseOverlayPoints(m.Overlays, fmt.Sprint(mapID))
}

// Vendor point type codes seen on AutoXing maps.
const (
	typeCharger  = 9
	typeDelivery = 11
	typeRack     = 34
	typeDock     = 36
)

func parseOverlayPoints(raw json.RawMessage, mapID string) ([]robot.Point, error) {
	// The robot sends overlays either as an object or as a JSON string.
	var s string
	if err := json.Unmarshal(raw, &s); err == nil {
		raw = json.RawMessage(s)
	}
	var fc struct {
		Features []struct {
			ID       string `json:"id"`
			Geometry struct {
				Type string `json:"type"`
				// Nested arrays for lines and polygons; read only for points.
				Coordinates json.RawMessage `json:"coordinates"`
			} `json:"geometry"`
			Properties struct {
				Name string    `json:"name"`
				Type flexInt   `json:"type"`
				Yaw  flexFloat `json:"yaw"` // degrees
			} `json:"properties"`
		} `json:"features"`
	}
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &fc); err != nil {
			return nil, fmt.Errorf("local: parse overlays: %w", err)
		}
	}
	var out []robot.Point
	for _, f := range fc.Features {
		if f.Geometry.Type != "Point" {
			continue
		}
		var xy []float64
		if err := json.Unmarshal(f.Geometry.Coordinates, &xy); err != nil || len(xy) < 2 {
			continue
		}
		out = append(out, robot.Point{
			ID:         f.ID,
			Name:       f.Properties.Name,
			Kind:       pointKind(int(f.Properties.Type)),
			VendorType: int(f.Properties.Type),
			MapID:      mapID,
			Pose: robot.Pose{
				X:   xy[0],
				Y:   xy[1],
				Yaw: float64(f.Properties.Yaw) * math.Pi / 180,
			},
		})
	}
	return out, nil
}

func pointKind(t int) robot.PointKind {
	switch t {
	case typeDelivery:
		return robot.PointDelivery
	case typeCharger:
		return robot.PointCharger
	case typeDock:
		return robot.PointDock
	case typeRack:
		return robot.PointRack
	default:
		return robot.PointOther
	}
}

// Move is a move record. CarPad's own deliveries show creator
// "control_unit" and type "none"; ours carry creator "robot-waiter".
type Move struct {
	ID      int    `json:"id"`
	Creator string `json:"creator"`
	Type    string `json:"type"`
	State   string `json:"state"` // idle | moving | succeeded | failed | cancelled
	// Targets are only in the detail (/chassis/moves/{id}), not the list.
	TargetX       float64  `json:"target_x"`
	TargetY       float64  `json:"target_y"`
	TargetOri     *float64 `json:"target_ori"`
	FailReason    int      `json:"fail_reason"`
	FailReasonStr string   `json:"fail_reason_str"`
	CreateTime    int64    `json:"create_time"`
	ModifiedTime  int64    `json:"last_modified_time"`
}

func (m Move) Terminal() bool {
	return m.State == "succeeded" || m.State == "failed" || m.State == "cancelled"
}

// Moves returns the robot's move history, newest first.
func (c *Client) Moves(ctx context.Context) ([]Move, error) {
	var ms []Move
	return ms, c.do(ctx, http.MethodGet, "/chassis/moves", nil, &ms)
}

func (c *Client) Move(ctx context.Context, id int) (Move, error) {
	var m Move
	return m, c.do(ctx, http.MethodGet, fmt.Sprintf("/chassis/moves/%d", id), nil, &m)
}

// MoveTo sends the robot to one pose on the current map and returns the
// move id. accuracy is the arrival radius in metres.
func (c *Client) MoveTo(ctx context.Context, p robot.Pose, accuracy float64) (int, error) {
	body := map[string]any{
		"creator":         creator,
		"type":            "standard",
		"target_x":        p.X,
		"target_y":        p.Y,
		"target_ori":      p.Yaw,
		"target_accuracy": accuracy,
	}
	var res struct {
		ID int `json:"id"`
	}
	if err := c.do(ctx, http.MethodPost, "/chassis/moves", body, &res); err != nil {
		return 0, err
	}
	return res.ID, nil
}

// Dock sends the robot to its charger and docks (move type "charge").
func (c *Client) Dock(ctx context.Context) (int, error) {
	var res struct {
		ID int `json:"id"`
	}
	body := map[string]any{"creator": creator, "type": "charge", "charge_retry_count": 3}
	if err := c.do(ctx, http.MethodPost, "/chassis/moves", body, &res); err != nil {
		return 0, err
	}
	return res.ID, nil
}

// CancelCurrentMove stops whatever move the robot is executing.
func (c *Client) CancelCurrentMove(ctx context.Context) error {
	return c.do(ctx, http.MethodPatch, "/chassis/moves/current", map[string]string{"state": "cancelled"}, nil)
}

// Topics returns the first message of each topic that arrives within
// wait. Missing topics are simply absent.
func (c *Client) Topics(ctx context.Context, topics []string, wait time.Duration) (map[string]json.RawMessage, error) {
	return c.t.Topics(ctx, topics, wait)
}

func (c *Client) do(ctx context.Context, method, path string, body, out any) error {
	var b []byte
	if body != nil {
		var err error
		if b, err = json.Marshal(body); err != nil {
			return fmt.Errorf("local: encode %s: %w", path, err)
		}
	}
	status, data, err := c.t.Do(ctx, method, path, b)
	if err != nil {
		return fmt.Errorf("local: %s %s: %w", method, path, err)
	}
	if status >= 300 {
		return fmt.Errorf("local: %s %s: HTTP %d: %s", method, path, status, snippet(data))
	}
	if out == nil || len(data) == 0 {
		return nil
	}
	if err := json.Unmarshal(data, out); err != nil {
		return fmt.Errorf("local: decode %s: %w (%s)", path, err, snippet(data))
	}
	return nil
}

// flexInt and flexFloat accept a number or a numeric string: map overlays
// edited in different tools store point types both ways.
type flexInt int

func (f *flexInt) UnmarshalJSON(b []byte) error {
	var v flexFloat
	if err := v.UnmarshalJSON(b); err != nil {
		return err
	}
	*f = flexInt(v)
	return nil
}

type flexFloat float64

func (f *flexFloat) UnmarshalJSON(b []byte) error {
	s := strings.Trim(strings.TrimSpace(string(b)), `"`)
	if s == "" || s == "null" {
		*f = 0
		return nil
	}
	var v float64
	if _, err := fmt.Sscan(s, &v); err != nil {
		return fmt.Errorf("not a number: %s", b)
	}
	*f = flexFloat(v)
	return nil
}

func snippet(b []byte) string {
	s := strings.TrimSpace(string(b))
	if len(s) > 300 {
		s = s[:300] + "…"
	}
	return s
}
