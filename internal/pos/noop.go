package pos

import "context"

// Noop is standalone mode: the menu lives in our database and bills are
// closed inside the system.
type Noop struct{}

var _ Connector = Noop{}

func (Noop) Name() string { return "noop" }

// PushOrder has nowhere to push; the order's own id serves as the reference.
func (Noop) PushOrder(_ context.Context, o Order) (ExternalRef, error) {
	return ExternalRef(o.ID.String()), nil
}

func (Noop) PullMenu(context.Context) (Menu, error) {
	return Menu{}, ErrNotSupported
}

// Run never produces bill-closed events; it blocks until ctx ends.
func (Noop) Run(ctx context.Context, _ BillClosedSink) error {
	<-ctx.Done()
	return nil
}
