package admin

import (
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/labstack/echo/v5"

	"github.com/JavohKhasanov/robot-waiter-backend/internal/httpapi/httpio"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/httpapi/view"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/i18n"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/orders"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/platform/apperr"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/reports"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/restaurant"
)

const dateLayout = "2006-01-02"

// --- orders -------------------------------------------------------------

// listOrders returns one business day's orders; today's when no date is
// given. ?status=a,b narrows them.
func (h *Handler) listOrders(c *echo.Context) error {
	r, err := h.restaurant(c)
	if err != nil {
		return err
	}
	day, err := dateParam(c, "date", r.BusinessDate(h.Clock.Now()))
	if err != nil {
		return err
	}
	var statuses []orders.Status
	if s := c.QueryParam("status"); s != "" {
		for _, st := range strings.Split(s, ",") {
			statuses = append(statuses, orders.Status(st))
		}
	}
	list, err := h.Orders.ListDay(c.Request().Context(), r.ID, day, statuses)
	if err != nil {
		return err
	}
	resp := struct {
		Date     string       `json:"date"`
		Today    string       `json:"today"`
		Currency currencyDTO  `json:"currency"`
		Orders   []view.Order `json:"orders"`
	}{
		Date: day.Format(dateLayout), Today: r.BusinessDate(h.Clock.Now()).Format(dateLayout),
		Currency: currencyOf(r), Orders: make([]view.Order, 0, len(list)),
	}
	for _, o := range list {
		resp.Orders = append(resp.Orders, view.FromOrder(o))
	}
	return c.JSON(http.StatusOK, resp)
}

type historyDTO struct {
	From      string    `json:"from,omitempty"`
	To        string    `json:"to"`
	ActorType string    `json:"actor_type"`
	ActorName string    `json:"actor_name,omitempty"`
	Reason    string    `json:"reason,omitempty"`
	At        time.Time `json:"at"`
}

type deliveryDTO struct {
	TripID       uuid.UUID     `json:"trip_id"`
	TripStatus   string        `json:"trip_status"`
	Failure      string        `json:"failure,omitempty"`
	Robot        string        `json:"robot"`
	Tray         int           `json:"tray"`
	StopStatus   string        `json:"stop_status"`
	Attempts     int           `json:"attempts"`
	DispatchedAt *time.Time    `json:"dispatched_at"`
	ArrivedAt    *time.Time    `json:"arrived_at"`
	DoneAt       *time.Time    `json:"done_at"`
	FinishedAt   *time.Time    `json:"finished_at"`
	Handovers    []handoverDTO `json:"handovers"`
}

type handoverDTO struct {
	Result string    `json:"result"`
	Tray   *int      `json:"tray"`
	At     time.Time `json:"at"`
}

// getOrder is one order with who did what and how the robot carried it.
func (h *Handler) getOrder(c *echo.Context) error {
	id, err := httpio.PathUUID(c, "id", "order_not_found")
	if err != nil {
		return err
	}
	r, err := h.restaurant(c)
	if err != nil {
		return err
	}
	ctx := c.Request().Context()
	o, hist, err := h.Orders.History(ctx, r.ID, id)
	if err != nil {
		return err
	}
	dels, err := h.Trips.Deliveries(ctx, r.ID, id)
	if err != nil {
		return err
	}
	resp := struct {
		Order      view.Order    `json:"order"`
		Currency   currencyDTO   `json:"currency"`
		History    []historyDTO  `json:"history"`
		Deliveries []deliveryDTO `json:"deliveries"`
	}{Order: view.FromOrder(o), Currency: currencyOf(r), History: make([]historyDTO, 0, len(hist)), Deliveries: make([]deliveryDTO, 0, len(dels))}
	for _, e := range hist {
		resp.History = append(resp.History, historyDTO{From: string(e.From), To: string(e.To), ActorType: e.ActorType, ActorName: e.ActorName, Reason: e.Reason, At: e.At})
	}
	for _, d := range dels {
		dto := deliveryDTO{
			TripID: d.TripID, TripStatus: string(d.TripStatus), Failure: d.Failure, Robot: d.Robot, Tray: d.Tray,
			StopStatus: string(d.StopStatus), Attempts: d.Attempts, DispatchedAt: d.DispatchedAt, ArrivedAt: d.ArrivedAt,
			DoneAt: d.DoneAt, FinishedAt: d.FinishedAt, Handovers: make([]handoverDTO, 0, len(d.Handovers)),
		}
		for _, ho := range d.Handovers {
			dto.Handovers = append(dto.Handovers, handoverDTO{Result: ho.Result, Tray: ho.Tray, At: ho.At})
		}
		resp.Deliveries = append(resp.Deliveries, dto)
	}
	return c.JSON(http.StatusOK, resp)
}

// --- reports ------------------------------------------------------------

type dayDTO struct {
	Date               string   `json:"date,omitempty"`
	Orders             int      `json:"orders"`
	Cancelled          int      `json:"cancelled"`
	Delivered          int      `json:"delivered"`
	NotReceived        int      `json:"not_received"`
	Revenue            int64    `json:"revenue"`
	AvgCookSeconds     *float64 `json:"avg_cook_seconds"`
	AvgDeliverySeconds *float64 `json:"avg_delivery_seconds"`
}

type currencyDTO struct {
	Code     string `json:"code"`
	Exponent int    `json:"exponent"`
}

// getReport covers ?from..to (business dates, inclusive); the last seven
// days by default.
func (h *Handler) getReport(c *echo.Context) error {
	r, err := h.restaurant(c)
	if err != nil {
		return err
	}
	today := r.BusinessDate(h.Clock.Now())
	to, err := dateParam(c, "to", today)
	if err != nil {
		return err
	}
	from, err := dateParam(c, "from", to.AddDate(0, 0, -6))
	if err != nil {
		return err
	}
	rep, err := h.Reports.Range(c.Request().Context(), r, from, to)
	if err != nil {
		return err
	}
	resp := struct {
		From     string      `json:"from"`
		To       string      `json:"to"`
		Today    string      `json:"today"`
		Currency currencyDTO `json:"currency"`
		Total    dayDTO      `json:"total"`
		Days     []dayDTO    `json:"days"`
		Dishes   []dishStat  `json:"dishes"`
		Robots   []robotStat `json:"robots"`
	}{
		From: from.Format(dateLayout), To: to.Format(dateLayout), Today: today.Format(dateLayout), Currency: currencyOf(r),
		Total: toDay(rep.Total, false), Days: make([]dayDTO, 0, len(rep.Days)),
		Dishes: make([]dishStat, 0, len(rep.Dishes)), Robots: make([]robotStat, 0, len(rep.Robots)),
	}
	for _, d := range rep.Days {
		resp.Days = append(resp.Days, toDay(d, true))
	}
	for _, d := range rep.Dishes {
		resp.Dishes = append(resp.Dishes, dishStat{ID: d.ID, Name: d.Name, Quantity: d.Quantity, Revenue: d.Revenue})
	}
	for _, rb := range rep.Robots {
		resp.Robots = append(resp.Robots, robotStat{
			ID: rb.ID, Name: rb.Name, Trips: rb.Trips, Completed: rb.Completed, Failed: rb.Failed,
			Orders: rb.Orders, BusySeconds: rb.Busy.Seconds(),
		})
	}
	return c.JSON(http.StatusOK, resp)
}

type dishStat struct {
	ID       uuid.UUID `json:"id"`
	Name     i18n.Text `json:"name"`
	Quantity int       `json:"quantity"`
	Revenue  int64     `json:"revenue"`
}

type robotStat struct {
	ID          uuid.UUID `json:"id"`
	Name        string    `json:"name"`
	Trips       int       `json:"trips"`
	Completed   int       `json:"completed"`
	Failed      int       `json:"failed"`
	Orders      int       `json:"orders"`
	BusySeconds float64   `json:"busy_seconds"`
}

func toDay(d reports.Day, withDate bool) dayDTO {
	out := dayDTO{Orders: d.Orders, Cancelled: d.Cancelled, Delivered: d.Delivered, NotReceived: d.NotReceived, Revenue: d.Revenue}
	if withDate {
		out.Date = d.Date.Format(dateLayout)
	}
	if d.AvgCook != nil {
		v := d.AvgCook.Seconds()
		out.AvgCookSeconds = &v
	}
	if d.AvgDelivery != nil {
		v := d.AvgDelivery.Seconds()
		out.AvgDeliverySeconds = &v
	}
	return out
}

func currencyOf(r restaurant.Restaurant) currencyDTO {
	return currencyDTO{Code: r.Currency, Exponent: r.CurrencyExponent}
}

// dateParam reads a YYYY-MM-DD query parameter, or def when it is absent.
func dateParam(c *echo.Context, name string, def time.Time) (time.Time, error) {
	v := c.QueryParam(name)
	if v == "" {
		return def, nil
	}
	d, err := time.Parse(dateLayout, v)
	if err != nil {
		return time.Time{}, apperr.Validation(map[string]string{name: "YYYY-MM-DD"})
	}
	return d, nil
}
