package services

import (
	"context"
	"errors"
	"testing"
	"time"

	sdkerrors "github.com/Fabric-Labs/polyester-sdk-go/errors"
	"github.com/Fabric-Labs/polyester-sdk-go/models"
)

// A call whose context ends while it waits for the catalogs, before it is
// sent, returns the *errors.TransportError a call ended in flight returns:
// errors.Is reaches context.Canceled or context.DeadlineExceeded through it.
func TestAContextEndedBeforeSendingIsATransportError(t *testing.T) {
	symbol := "BTC-USDT"
	calls := map[string]func(context.Context, *OrdersService, *TriggersService) error{
		// Waits for the catalogs to read the order's scales.
		"Orders.Get": func(ctx context.Context, o *OrdersService, _ *TriggersService) error {
			_, err := o.Get(ctx, nil, models.OrderKeyByClientID("qa-1"), nil, false, false)
			return err
		},
		// Waits for the catalogs to resolve the market's name.
		"Orders.CancelAllWith": func(ctx context.Context, o *OrdersService, _ *TriggersService) error {
			_, err := o.CancelAllWith(ctx, nil, CancelAllParams{Symbol: &symbol})
			return err
		},
		"Triggers.List": func(ctx context.Context, _ *OrdersService, tr *TriggersService) error {
			_, err := tr.List(ctx, nil, nil, &symbol, nil, 0, nil)
			return err
		},
	}
	ends := map[string]struct {
		ctx  func() (context.Context, context.CancelFunc)
		want error
	}{
		"canceled": {func() (context.Context, context.CancelFunc) {
			ctx, cancel := context.WithCancel(context.Background())
			cancel()
			return ctx, cancel
		}, context.Canceled},
		"expired": {func() (context.Context, context.CancelFunc) {
			return context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
		}, context.DeadlineExceeded},
	}
	for name, call := range calls {
		for endName, end := range ends {
			t.Run(name+"/"+endName, func(t *testing.T) {
				orders, sent := newCatalogStateOrders(t, "pending")
				triggers := NewTriggersService(orders.transport, orders.catalogs, nil, nil, nil, make(chan struct{}), func() error { return nil })
				ctx, cancel := end.ctx()
				defer cancel()
				err := call(ctx, orders, triggers)
				var transportErr *sdkerrors.TransportError
				if !errors.As(err, &transportErr) {
					t.Fatalf("err = %T %v, want *errors.TransportError", err, err)
				}
				if !errors.Is(err, end.want) {
					t.Fatalf("errors.Is(%v, %v) = false", err, end.want)
				}
				if n := sent.Load(); n != 0 {
					t.Fatalf("sent %d requests", n)
				}
			})
		}
	}
}
