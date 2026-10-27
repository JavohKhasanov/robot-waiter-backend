package view

import (
	"time"

	"github.com/google/uuid"

	"github.com/JavohKhasanov/robot-waiter-backend/internal/robot"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/robots"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/trips"
)

// Trip is the kitchen's full view of a delivery run.
type Trip struct {
	ID           uuid.UUID  `json:"id"`
	RobotID      uuid.UUID  `json:"robot_id"`
	RobotName    string     `json:"robot_name"`
	Status       string     `json:"status"`
	Version      int        `json:"version"`
	CurrentStop  *int       `json:"current_stop"`
	Failure      string     `json:"failure,omitempty"`
	LoadedAt     *time.Time `json:"loaded_at"`
	DispatchedAt *time.Time `json:"dispatched_at"`
	FinishedAt   *time.Time `json:"finished_at"`
	CreatedAt    time.Time  `json:"created_at"`
	Stops        []TripStop `json:"stops"`
	Slots        []TripSlot `json:"slots"`
}

type TripStop struct {
	ID        uuid.UUID  `json:"id"`
	Position  int        `json:"position"`
	Table     Table      `json:"table"`
	Status    string     `json:"status"`
	ArrivedAt *time.Time `json:"arrived_at"`
	DoneAt    *time.Time `json:"done_at"`
}

type TripSlot struct {
	Tray        int       `json:"tray"`
	OrderID     uuid.UUID `json:"order_id"`
	OrderNumber int       `json:"order_number"`
	OrderStatus string    `json:"order_status"`
	StopID      uuid.UUID `json:"stop_id"`
}

func FromTrip(t trips.Trip) Trip {
	v := Trip{
		ID: t.ID, RobotID: t.RobotID, RobotName: t.RobotName, Status: string(t.Status), Version: t.Version,
		CurrentStop: t.CurrentStop, Failure: t.Failure, LoadedAt: t.LoadedAt, DispatchedAt: t.DispatchedAt,
		FinishedAt: t.FinishedAt, CreatedAt: t.CreatedAt,
		Stops: make([]TripStop, 0, len(t.Stops)),
		Slots: make([]TripSlot, 0, len(t.Slots)),
	}
	for _, st := range t.Stops {
		v.Stops = append(v.Stops, TripStop{
			ID: st.ID, Position: st.Position, Table: Table{ID: st.TableID, Number: st.TableNumber, Name: st.TableName},
			Status: string(st.Status), ArrivedAt: st.ArrivedAt, DoneAt: st.DoneAt,
		})
	}
	for _, sl := range t.Slots {
		v.Slots = append(v.Slots, TripSlot{Tray: sl.Tray, OrderID: sl.OrderID, OrderNumber: sl.OrderNumber, OrderStatus: sl.OrderStatus, StopID: sl.StopID})
	}
	return v
}

// RobotTrip is what the screen on the robot shows: where it is going and,
// at a table, which trays belong there. Other tables' orders stay hidden.
type RobotTrip struct {
	ID      uuid.UUID   `json:"id"`
	Status  string      `json:"status"`
	Version int         `json:"version"`
	Stop    *RobotStop  `json:"stop"`
	Stops   int         `json:"stops"`
	Trays   []RobotTray `json:"trays"`
}

type RobotStop struct {
	ID        uuid.UUID  `json:"id"`
	Position  int        `json:"position"`
	Table     Table      `json:"table"`
	Status    string     `json:"status"`
	ArrivedAt *time.Time `json:"arrived_at"`
}

type RobotTray struct {
	Tray     int  `json:"tray"`
	Occupied bool `json:"occupied"`
	// Here marks the trays of the current table; OrderNumber is set only
	// for those.
	Here        bool `json:"here"`
	OrderNumber int  `json:"order_number,omitempty"`
}

func FromRobotTrip(t trips.Trip, trays int) RobotTrip {
	v := RobotTrip{ID: t.ID, Status: string(t.Status), Version: t.Version, Stops: len(t.Stops), Trays: make([]RobotTray, 0, trays)}
	var here uuid.UUID
	if t.CurrentStop != nil && *t.CurrentStop < len(t.Stops) {
		st := t.Stops[*t.CurrentStop]
		here = st.ID
		v.Stop = &RobotStop{
			ID: st.ID, Position: st.Position, Table: Table{ID: st.TableID, Number: st.TableNumber, Name: st.TableName},
			Status: string(st.Status), ArrivedAt: st.ArrivedAt,
		}
	}
	byTray := map[int]trips.Slot{}
	for _, sl := range t.Slots {
		byTray[sl.Tray] = sl
	}
	for n := 1; n <= trays; n++ {
		tr := RobotTray{Tray: n}
		if sl, ok := byTray[n]; ok {
			tr.Occupied = true
			if sl.StopID == here && sl.OrderStatus != "delivered" && sl.OrderStatus != "not_received" {
				tr.Here, tr.OrderNumber = true, sl.OrderNumber
			}
		}
		v.Trays = append(v.Trays, tr)
	}
	return v
}

type Robot struct {
	ID         uuid.UUID `json:"id"`
	Name       string    `json:"name"`
	Trays      int       `json:"trays"`
	Online     bool      `json:"online"`
	BatteryPct *int      `json:"battery_pct"`
	Charging   bool      `json:"charging"`
	Detail     string    `json:"detail,omitempty"`
	// Faults keep the robot from being sent anywhere until they clear.
	Faults    []RobotFault `json:"faults"`
	Simulated bool         `json:"simulated"`
	// Ready means kitchen and home points are set, so trips can be made.
	Ready     bool      `json:"ready"`
	CheckedAt time.Time `json:"checked_at"`
}

type RobotFault struct {
	Code   string `json:"code"`
	Detail string `json:"detail,omitempty"`
}

func FromRobot(r robots.Robot, st robot.Status) Robot {
	v := Robot{
		ID: r.ID, Name: r.Name, Trays: r.Trays, Online: st.Online, Charging: st.Charging, Detail: st.Detail,
		Simulated: r.Driver == robots.DriverFake,
		Ready:     r.KitchenPointID != "" && r.HomePointID != "", CheckedAt: st.CheckedAt,
		Faults: make([]RobotFault, 0, len(st.Faults)),
	}
	for _, f := range st.Faults {
		v.Faults = append(v.Faults, RobotFault{Code: string(f.Code), Detail: f.Detail})
	}
	if st.BatteryPct >= 0 {
		b := st.BatteryPct
		v.BatteryPct = &b
	}
	return v
}
