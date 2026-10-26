package cloud

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
)

// The cloud organises robots as business → building → area (map/floor) → POI.

type Business struct {
	ID         string `json:"id"`
	Name       string `json:"name"`
	BuildingID string `json:"buildingId"`
}

type Robot struct {
	RobotID    string  `json:"robotId"`
	IsOnLine   bool    `json:"isOnLine"`
	IsTask     bool    `json:"isTask"`
	BusinessID string  `json:"businessId"`
	AreaID     string  `json:"areaId"`
	X          float64 `json:"x"`
	Y          float64 `json:"y"`
	Yaw        float64 `json:"yaw"`
	Battery    float64 `json:"battery"`
}

type Area struct {
	ID         string `json:"id"`
	Name       string `json:"name"`
	BuildingID string `json:"buildingId"`
	Floor      int    `json:"floor"`
}

type POI struct {
	ID         string    `json:"id"`
	Name       string    `json:"name"`
	Type       int       `json:"type"`
	AreaID     string    `json:"areaId"`
	Coordinate []float64 `json:"coordinate"` // [x, y]
	Yaw        float64   `json:"yaw"`        // degrees
}

type listData[T any] struct {
	List []T `json:"list"`
}

func (c *Client) Businesses(ctx context.Context) ([]Business, error) {
	var d listData[Business]
	return d.List, c.Do(ctx, http.MethodPost, "/business/v1.1/list", map[string]any{}, &d)
}

func (c *Client) Robots(ctx context.Context) ([]Robot, error) {
	var d listData[Robot]
	return d.List, c.Do(ctx, http.MethodPost, "/robot/v1.1/list", map[string]any{"pageSize": 100, "pageNum": 1}, &d)
}

// Areas lists the maps a robot can work on.
func (c *Client) Areas(ctx context.Context, robotID string) ([]Area, error) {
	var d listData[Area]
	return d.List, c.Do(ctx, http.MethodPost, "/map/v1.1/area/list", map[string]any{"robotId": robotID}, &d)
}

// POIs lists every named point of an area (pageSize 0 = all).
func (c *Client) POIs(ctx context.Context, areaID string) ([]POI, error) {
	var d listData[POI]
	return d.List, c.Do(ctx, http.MethodPost, "/map/v1.1/poi/list", map[string]any{"pageSize": 0, "pageNum": 1, "areaId": areaID}, &d)
}

// RobotState returns the robot's live state as the cloud sees it. The shape
// is not documented in full, so it stays raw until we pin it down on the robot.
func (c *Client) RobotState(ctx context.Context, robotID string) (json.RawMessage, error) {
	var raw json.RawMessage
	return raw, c.Do(ctx, http.MethodGet, "/robot/v1.1/"+url.PathEscape(robotID)+"/state", nil, &raw)
}
