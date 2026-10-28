package view

import (
	"time"

	"github.com/google/uuid"

	"github.com/JavohKhasanov/robot-waiter-backend/internal/calls"
)

// Call is a robot called to a table (package calls).
type Call struct {
	ID        uuid.UUID    `json:"id"`
	Status    calls.Status `json:"status"`
	Source    string       `json:"source"`
	Table     Table        `json:"table"`
	RobotID   *uuid.UUID   `json:"robot_id"`
	Robot     string       `json:"robot,omitempty"`
	Failure   string       `json:"failure,omitempty"`
	CreatedAt time.Time    `json:"created_at"`
	SentAt    *time.Time   `json:"sent_at"`
	ArrivedAt *time.Time   `json:"arrived_at"`
	LeaveAt   *time.Time   `json:"leave_at"`
}

func FromCall(c calls.Call) Call {
	return Call{
		ID: c.ID, Status: c.Status, Source: c.Source, Table: Table{ID: c.TableID, Number: c.TableNumber, Name: c.TableName},
		RobotID: c.RobotID, Robot: c.RobotName, Failure: c.Failure, CreatedAt: c.CreatedAt,
		SentAt: c.SentAt, ArrivedAt: c.ArrivedAt, LeaveAt: c.LeaveAt,
	}
}
