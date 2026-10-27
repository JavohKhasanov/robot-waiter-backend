// Package reports summarises business days for the admin panel (TZ 5.3.5):
// orders and takings, cooking and delivery times, best sellers, robots.
package reports

import (
	"context"
	"fmt"
	"time"

	"github.com/google/uuid"

	"github.com/JavohKhasanov/robot-waiter-backend/internal/dbq"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/i18n"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/platform/apperr"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/platform/db"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/restaurant"
)

// MaxDays bounds one report; a quarter is plenty on one screen.
const MaxDays = 92

const topDishes = 10

type Day struct {
	Date        time.Time
	Orders      int
	Cancelled   int
	Delivered   int
	NotReceived int
	Revenue     int64 // minor units, cancelled orders excluded
	// Average order-to-ready and ready-to-handed-over times; nil when no
	// order of the day got that far.
	AvgCook     *time.Duration
	AvgDelivery *time.Duration
	cooked      int
	handedOver  int
}

type Dish struct {
	ID       uuid.UUID
	Name     i18n.Text
	Quantity int
	Revenue  int64
}

type Robot struct {
	ID        uuid.UUID
	Name      string
	Trips     int
	Completed int
	Failed    int // failed or cancelled
	Orders    int
	Busy      time.Duration
}

type Report struct {
	From, To time.Time
	Days     []Day // only days with orders
	Total    Day   // the whole range
	Dishes   []Dish
	Robots   []Robot
}

type Service struct {
	store *db.Store
}

func NewService(store *db.Store) *Service {
	return &Service{store: store}
}

// Range reports business days from..to inclusive (dates).
func (s *Service) Range(ctx context.Context, r restaurant.Restaurant, from, to time.Time) (Report, error) {
	if to.Before(from) {
		return Report{}, apperr.Validation(map[string]string{"to": "must not be before from"})
	}
	if to.Sub(from) > MaxDays*24*time.Hour {
		return Report{}, apperr.Validation(map[string]string{"to": fmt.Sprintf("at most %d days", MaxDays)})
	}
	q := s.store.Q()
	days, err := q.ReportDays(ctx, dbq.ReportDaysParams{RestaurantID: r.ID, DateFrom: from, DateTo: to})
	if err != nil {
		return Report{}, fmt.Errorf("reports: days: %w", err)
	}
	dishes, err := q.ReportTopDishes(ctx, dbq.ReportTopDishesParams{RestaurantID: r.ID, DateFrom: from, DateTo: to, MaxRows: topDishes})
	if err != nil {
		return Report{}, fmt.Errorf("reports: dishes: %w", err)
	}
	robots, err := q.ReportRobots(ctx, dbq.ReportRobotsParams{RestaurantID: r.ID, Since: r.DayStart(from), Until: r.DayStart(to.AddDate(0, 0, 1))})
	if err != nil {
		return Report{}, fmt.Errorf("reports: robots: %w", err)
	}

	out := Report{From: from, To: to, Days: make([]Day, 0, len(days)), Dishes: make([]Dish, 0, len(dishes)), Robots: make([]Robot, 0, len(robots))}
	var cookSum, deliverySum float64
	for _, d := range days {
		day := Day{
			Date: d.BusinessDate, Orders: int(d.Orders), Cancelled: int(d.Cancelled), Delivered: int(d.Delivered),
			NotReceived: int(d.NotReceived), Revenue: d.Revenue, cooked: int(d.Cooked), handedOver: int(d.HandedOver),
			AvgCook: avg(d.AvgCookSeconds, int(d.Cooked)), AvgDelivery: avg(d.AvgDeliverySeconds, int(d.HandedOver)),
		}
		out.Days = append(out.Days, day)
		t := &out.Total
		t.Orders += day.Orders
		t.Cancelled += day.Cancelled
		t.Delivered += day.Delivered
		t.NotReceived += day.NotReceived
		t.Revenue += day.Revenue
		t.cooked += day.cooked
		t.handedOver += day.handedOver
		// Weighted by how many orders each day timed.
		cookSum += d.AvgCookSeconds * float64(d.Cooked)
		deliverySum += d.AvgDeliverySeconds * float64(d.HandedOver)
	}
	if out.Total.cooked > 0 {
		out.Total.AvgCook = avg(cookSum/float64(out.Total.cooked), out.Total.cooked)
	}
	if out.Total.handedOver > 0 {
		out.Total.AvgDelivery = avg(deliverySum/float64(out.Total.handedOver), out.Total.handedOver)
	}
	for _, d := range dishes {
		out.Dishes = append(out.Dishes, Dish{ID: d.ID, Name: d.Name, Quantity: int(d.Quantity), Revenue: d.Revenue})
	}
	for _, rb := range robots {
		out.Robots = append(out.Robots, Robot{
			ID: rb.ID, Name: rb.Name, Trips: int(rb.Trips), Completed: int(rb.Completed), Failed: int(rb.Failed),
			Orders: int(rb.Orders), Busy: time.Duration(rb.BusySeconds * float64(time.Second)),
		})
	}
	return out, nil
}

func avg(seconds float64, n int) *time.Duration {
	if n == 0 {
		return nil
	}
	d := time.Duration(seconds * float64(time.Second)).Round(time.Second)
	return &d
}
