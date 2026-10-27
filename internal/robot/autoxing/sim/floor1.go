package sim

import (
	"encoding/json"
	"strconv"
	"strings"
)

// Vendor point types on AutoXing maps.
const (
	TypeCharger  = 9
	TypeDelivery = 11
	TypeRack     = 34
)

// Point is a named point of the simulated map.
type Point struct {
	ID   string
	Name string
	Type int
	X, Y float64
	Yaw  float64 // degrees, as map overlays store it
}

// Map of the demo robot at the client's office.
const (
	MapID   = 26
	MapUID  = "6a6c7b24cab4f82b7b255d77"
	MapName = "Floor1"
)

// Floor1Points are the points read from the demo robot on 26.10.2026
// (docs/03, "Xaritadagi nuqtalar"). Their real overlay ids were not
// captured, so the ids are made up; yaws are unknown except the charger
// the robot docks on (179.9°, from CarPad's return point).
func Floor1Points() []Point {
	ps := []Point{
		{Name: "A", Type: TypeDelivery, X: -7.904, Y: 1.646},
		{Name: "B", Type: TypeDelivery, X: -12.420, Y: 12.620}, // the kitchen
		{Name: "C", Type: TypeDelivery, X: -0.080, Y: 10.206},
		{Name: "D", Type: TypeDelivery, X: -2.103, Y: 3.360},
		{Name: "S", Type: TypeDelivery, X: 0.596, Y: 5.670},
		{Name: "Shelve 1", Type: TypeRack, X: -0.005, Y: 7.714},
		{Name: "Shelve 2", Type: TypeRack, X: -8.890, Y: 7.460},
		{Name: "Shel3", Type: TypeRack, X: -9.776, Y: 10.154},
		{Name: "Charging pile 1046I", Type: TypeCharger, X: 1.415, Y: 3.419, Yaw: 179.9},
		{Name: "Charging pile 0475N", Type: TypeCharger, X: -0.028, Y: -0.499},
		{Name: "Charging pile 2709o", Type: TypeCharger, X: -1.215, Y: -0.435},
	}
	for i := range ps {
		ps[i].ID = "sim-" + strings.ToLower(strings.ReplaceAll(ps[i].Name, " ", "-"))
	}
	return ps
}

// overlays encodes points as the GeoJSON string /maps/{id} returns.
func overlays(points []Point) string {
	type feature struct {
		Type     string `json:"type"`
		ID       string `json:"id"`
		Geometry struct {
			Type        string    `json:"type"`
			Coordinates []float64 `json:"coordinates"`
		} `json:"geometry"`
		Properties struct {
			Name string  `json:"name"`
			Type string  `json:"type"` // the robot stores it as a string
			Yaw  float64 `json:"yaw"`
		} `json:"properties"`
	}
	fs := make([]feature, 0, len(points))
	for _, p := range points {
		f := feature{Type: "Feature", ID: p.ID}
		f.Geometry.Type = "Point"
		f.Geometry.Coordinates = []float64{p.X, p.Y}
		f.Properties.Name = p.Name
		f.Properties.Type = strconv.Itoa(p.Type)
		f.Properties.Yaw = p.Yaw
		fs = append(fs, f)
	}
	b, _ := json.Marshal(map[string]any{"type": "FeatureCollection", "map_uid": MapUID, "features": fs}) // plain structs
	return string(b)
}
