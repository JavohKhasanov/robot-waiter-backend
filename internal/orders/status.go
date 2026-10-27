package orders

// Status is the order lifecycle (TZ 6.1).
type Status string

const (
	StatusNew         Status = "new"
	StatusAccepted    Status = "accepted"
	StatusCooking     Status = "cooking"
	StatusReady       Status = "ready"
	StatusLoaded      Status = "loaded"
	StatusDelivering  Status = "delivering"
	StatusAtTable     Status = "at_table"
	StatusDelivered   Status = "delivered"
	StatusNotReceived Status = "not_received"
	StatusClosed      Status = "closed"
	StatusCancelled   Status = "cancelled"
)

// transitions is the whole state machine. Anything not listed is refused.
// ready -> cooking exists so a cook can undo an item marked ready by mistake;
// loaded -> ready when a trip is cancelled before the robot leaves;
// delivering -> not_received when the robot cannot reach the table.
// Cancelling is allowed only before cooking finishes (TZ 6.1); cancelling
// after loading needs a manager and comes with roles.
var transitions = map[Status][]Status{
	StatusNew:         {StatusAccepted, StatusCancelled},
	StatusAccepted:    {StatusCooking, StatusCancelled},
	StatusCooking:     {StatusReady, StatusCancelled},
	StatusReady:       {StatusCooking, StatusLoaded},
	StatusLoaded:      {StatusDelivering, StatusReady},
	StatusDelivering:  {StatusAtTable, StatusNotReceived},
	StatusAtTable:     {StatusDelivered, StatusNotReceived},
	StatusDelivered:   {StatusClosed},
	StatusNotReceived: {StatusClosed},
}

// progress orders statuses along the normal path.
var progress = map[Status]int{
	StatusNew:         0,
	StatusAccepted:    1,
	StatusCooking:     2,
	StatusReady:       3,
	StatusLoaded:      4,
	StatusDelivering:  5,
	StatusAtTable:     6,
	StatusDelivered:   7,
	StatusNotReceived: 7,
	StatusClosed:      8,
}

func (s Status) Valid() bool {
	_, inPath := progress[s]
	return inPath || s == StatusCancelled
}

// CanTransition reports whether from -> to is an allowed step.
func CanTransition(from, to Status) bool {
	for _, s := range transitions[from] {
		if s == to {
			return true
		}
	}
	return false
}

// Reached reports whether an order in status s has already reached target
// along the normal path. A request for a step that already happened (two
// cooks tapping "accept") is then a no-op rather than an error.
func (s Status) Reached(target Status) bool {
	if s == StatusCancelled || target == StatusCancelled {
		return s == target
	}
	return progress[s] >= progress[target]
}

// Active reports whether the kitchen still works on the order.
func (s Status) Active() bool {
	return s != StatusClosed && s != StatusCancelled
}

// KitchenStatuses are the orders shown on the kitchen board.
var KitchenStatuses = []Status{StatusNew, StatusAccepted, StatusCooking, StatusReady}
