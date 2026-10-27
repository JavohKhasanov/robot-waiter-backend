package admin

import (
	"encoding/json"
	"net/http"
	"strconv"
	"time"

	"github.com/google/uuid"
	"github.com/labstack/echo/v5"

	"github.com/JavohKhasanov/robot-waiter-backend/internal/httpapi/authmw"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/journal"
)

// Journals (TZ 5.3.6), newest first, a page at a time: ?before=<id> asks
// for the page after the one that ended at that id; "next" is the cursor
// for the following page, 0 when there is none.

type page[T any] struct {
	Entries []T   `json:"entries"`
	Next    int64 `json:"next"`
}

func newPage[T any](entries []T, lastID int64) page[T] {
	p := page[T]{Entries: entries}
	if len(entries) == journal.PageSize {
		p.Next = lastID
	}
	return p
}

type errorDTO struct {
	ID      int64      `json:"id"`
	Source  string     `json:"source"`
	Code    string     `json:"code"`
	Message string     `json:"message"`
	Robot   string     `json:"robot,omitempty"`
	TripID  *uuid.UUID `json:"trip_id,omitempty"`
	OrderID *uuid.UUID `json:"order_id,omitempty"`
	At      time.Time  `json:"at"`
}

func (h *Handler) listErrors(c *echo.Context) error {
	list, err := h.Journal.Errors(c.Request().Context(), authmw.MustStaff(c).RestaurantID, before(c))
	if err != nil {
		return err
	}
	out := make([]errorDTO, 0, len(list))
	var last int64
	for _, e := range list {
		out = append(out, errorDTO{ID: e.ID, Source: e.Source, Code: e.Code, Message: e.Message, Robot: e.RobotName, TripID: e.TripID, OrderID: e.OrderID, At: e.At})
		last = e.ID
	}
	return c.JSON(http.StatusOK, newPage(out, last))
}

type actionDTO struct {
	ID         int64           `json:"id"`
	Actor      string          `json:"actor,omitempty"`
	Action     string          `json:"action"`
	ObjectType string          `json:"object_type,omitempty"`
	ObjectID   string          `json:"object_id,omitempty"`
	Old        json.RawMessage `json:"old,omitempty"`
	New        json.RawMessage `json:"new,omitempty"`
	IP         string          `json:"ip,omitempty"`
	At         time.Time       `json:"at"`
}

func (h *Handler) listActions(c *echo.Context) error {
	list, err := h.Journal.Actions(c.Request().Context(), authmw.MustStaff(c).RestaurantID, before(c))
	if err != nil {
		return err
	}
	out := make([]actionDTO, 0, len(list))
	var last int64
	for _, a := range list {
		out = append(out, actionDTO{
			ID: a.ID, Actor: a.ActorName, Action: a.Action, ObjectType: a.ObjectType, ObjectID: a.ObjectID,
			Old: nonEmpty(a.Old), New: nonEmpty(a.New), IP: a.IP, At: a.At,
		})
		last = a.ID
	}
	return c.JSON(http.StatusOK, newPage(out, last))
}

type handoverEntryDTO struct {
	ID          int64      `json:"id"`
	Result      string     `json:"result"`
	Tray        *int       `json:"tray"`
	TableNumber int        `json:"table_number"`
	OrderID     *uuid.UUID `json:"order_id"`
	OrderNumber *int       `json:"order_number"`
	Robot       string     `json:"robot"`
	Screen      string     `json:"screen,omitempty"`
	At          time.Time  `json:"at"`
}

func (h *Handler) listHandovers(c *echo.Context) error {
	list, err := h.Journal.Handovers(c.Request().Context(), authmw.MustStaff(c).RestaurantID, before(c))
	if err != nil {
		return err
	}
	out := make([]handoverEntryDTO, 0, len(list))
	var last int64
	for _, e := range list {
		out = append(out, handoverEntryDTO{
			ID: e.ID, Result: e.Result, Tray: e.Tray, TableNumber: e.TableNumber, OrderID: e.OrderID,
			OrderNumber: e.OrderNumber, Robot: e.Robot, Screen: e.Screen, At: e.At,
		})
		last = e.ID
	}
	return c.JSON(http.StatusOK, newPage(out, last))
}

// before reads the page cursor; anything unreadable starts from the top.
func before(c *echo.Context) int64 {
	n, _ := strconv.ParseInt(c.QueryParam("before"), 10, 64)
	return n
}

func nonEmpty(b []byte) json.RawMessage {
	if len(b) == 0 {
		return nil
	}
	return b
}
