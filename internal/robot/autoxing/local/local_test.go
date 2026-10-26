package local

import (
	"math"
	"testing"

	"github.com/JavohKhasanov/robot-waiter-backend/internal/robot"
)

// Shapes seen on the demo robot (axbot 2.14.8): overlays as a JSON string,
// point type as a number or as a string, non-point features mixed in.
func TestParseOverlayPoints(t *testing.T) {
	raw := `"{\"type\":\"FeatureCollection\",\"features\":[` +
		`{\"id\":\"p-a\",\"geometry\":{\"type\":\"Point\",\"coordinates\":[-7.9,1.65]},\"properties\":{\"name\":\"A\",\"type\":11,\"yaw\":90}},` +
		`{\"id\":\"p-c\",\"geometry\":{\"type\":\"Point\",\"coordinates\":[1.41,3.42]},\"properties\":{\"name\":\"Charging pile\",\"type\":\"9\",\"yaw\":\"179.9\"}},` +
		`{\"id\":\"wall\",\"geometry\":{\"type\":\"LineString\",\"coordinates\":[[0,0],[1,1]]},\"properties\":{\"type\":2}}]}"`
	ps, err := parseOverlayPoints([]byte(raw), "26")
	if err != nil {
		t.Fatal(err)
	}
	if len(ps) != 2 {
		t.Fatalf("got %d points, want 2", len(ps))
	}
	if ps[0].Kind != robot.PointDelivery || ps[0].Name != "A" || math.Abs(ps[0].Pose.Yaw-math.Pi/2) > 1e-9 {
		t.Errorf("point A: %+v", ps[0])
	}
	if ps[1].Kind != robot.PointCharger || ps[1].VendorType != 9 {
		t.Errorf("charger with string type: %+v", ps[1])
	}
}
