package realtime

import (
	"errors"
	"reflect"
	"testing"

	sdkerrors "github.com/Fabric-Labs/polyester-sdk-go/errors"
	orderv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/orders/v1"
	privatewsv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/privatews/v1"
)

// orderWithoutID is a working order the server sent without its order ID.
func orderWithoutID(clientOrderID string) *orderv1.Order {
	order := testOrder(0, 1)
	order.ClientOrderId = clientOrderID
	return order
}

// orderWithoutLineageID is order id with a lineage that has no ID.
func orderWithoutLineageID(id uint64) *orderv1.Order {
	order := testOrder(id, 1)
	order.Lineage = &orderv1.OrderLineage{Generation: 1}
	return order
}

// expectContractRefusal reads the typed error a frame that breaks the
// contract gives the subscribers, then the resubscribe from cursor.
func expectContractRefusal(t *testing.T, sub *Subscription[OrderStreamEvent], ws *fakeWS, cursor string) *privatewsv1.Subscribe {
	t.Helper()
	failure := expectEvent[OrderStreamError](t, sub)
	var realtimeErr *sdkerrors.RealtimeError
	var contract *sdkerrors.ResponseContractError
	if !errors.As(failure.Err, &realtimeErr) || !errors.As(failure.Err, &contract) {
		t.Fatalf("err = %v, want a *RealtimeError wrapping a *ResponseContractError", failure.Err)
	}
	if got := ws.expectUnsubscribe(t).GetSub(); got != "s1" {
		t.Fatalf("unsubscribed %q", got)
	}
	request := ws.expectSubscribe(t)
	if request.GetCursor() != cursor {
		t.Fatalf("resubscribe cursor %q, want %q", request.GetCursor(), cursor)
	}
	expectEvent[OrderStreamDisconnected](t, sub)
	return request
}

// A snapshot whose orders lack their order ID, or carry a lineage without its
// ID, breaks the contract: nothing of it is delivered or kept, its cursor is
// not taken, and the stream takes a fresh snapshot.
func TestPrivateOrdersSnapshotWithoutOrderIDsIsRefused(t *testing.T) {
	for name, orders := range map[string][]*orderv1.Order{
		"two orders without an order ID": {orderWithoutID("one"), orderWithoutID("two")},
		"a lineage without its ID":       {testOrder(1, 1), orderWithoutLineageID(2)},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFakePrivateServer(t)
			c := newTestOrderClient(t, f, testTiming())
			sub, ws := connectOrders(t, f, c)
			ws.snapshot(t, "s1", 1, "bad", orders...)
			request := expectContractRefusal(t, sub, ws, "")

			ws.confirm(t, "s2", request)
			expectEvent[OrderStreamConnected](t, sub)
			ws.snapshot(t, "s2", 1, "c1", testOrder(1, 1))
			if snapshot := expectEvent[OrderSnapshot](t, sub); !reflect.DeepEqual(orderIDs(snapshot.Orders), ids(1)) {
				t.Fatalf("snapshot after the refusal %v", orderIDs(snapshot.Orders))
			}
			late := subscribeOrders(t, c, testAccount)
			expectEvent[OrderStreamConnected](t, late)
			if snapshot := expectEvent[OrderSnapshot](t, late); !reflect.DeepEqual(orderIDs(snapshot.Orders), ids(1)) {
				t.Fatalf("late snapshot %v", orderIDs(snapshot.Orders))
			}
		})
	}
}

// A unit that names an order without its ID (a changed order, a lineage, a
// removal or an order event) breaks the contract: nothing of it is
// delivered, the cached view keeps the snapshot, and the stream subscribes
// again from the last cursor.
func TestPrivateOrdersUnitWithoutOrderIDsIsRefused(t *testing.T) {
	for name, unit := range map[string]*privatewsv1.ServerMessage{
		"two orders without an order ID": unitFrame("c2", []*orderv1.Order{orderWithoutID("one"), orderWithoutID("two")}, nil),
		"a lineage without its ID":       unitFrame("c2", []*orderv1.Order{orderWithoutLineageID(1)}, nil),
		"a removal of order 0":           unitFrame("c2", nil, []uint64{0}),
		"an order event without its order ID": unitFrame("c2", nil, nil,
			&privatewsv1.UnitEvent{Kind: &privatewsv1.UnitEvent_Order{Order: &privatewsv1.OrderEvent{Version: 2, Kind: privatewsv1.OrderEvent_CANCELED}}}),
	} {
		t.Run(name, func(t *testing.T) {
			f := newFakePrivateServer(t)
			c := newTestOrderClient(t, f, testTiming())
			sub, ws := connectOrders(t, f, c)
			seq := ws.snapshot(t, "s1", 1, "c1", testOrder(1, 1), testOrder(2, 1))
			expectEvent[OrderSnapshot](t, sub)

			ws.send(t, "s1", seq+1, unit)
			request := expectContractRefusal(t, sub, ws, "c1")

			ws.confirm(t, "s2", request)
			expectEvent[OrderStreamConnected](t, sub)
			late := subscribeOrders(t, c, testAccount)
			expectEvent[OrderStreamConnected](t, late)
			if snapshot := expectEvent[OrderSnapshot](t, late); !reflect.DeepEqual(orderIDs(snapshot.Orders), ids(1, 2)) {
				t.Fatalf("late snapshot %v, want the cached snapshot", orderIDs(snapshot.Orders))
			}
		})
	}
}

// An ORDER_UNAVAILABLE that names order 0 breaks the contract: no stale view
// with an empty order ID is delivered, and the stream subscribes again from
// the last cursor.
func TestPrivateOrdersOrderUnavailableWithoutOrderIDsIsRefused(t *testing.T) {
	f := newFakePrivateServer(t)
	c := newTestOrderClient(t, f, testTiming())
	sub, ws := connectOrders(t, f, c)
	seq := ws.snapshot(t, "s1", 1, "c1", testOrder(1, 1))
	expectEvent[OrderSnapshot](t, sub)

	ws.send(t, "s1", seq+1, &privatewsv1.ServerMessage{Frame: &privatewsv1.ServerMessage_Unavailable{
		Unavailable: &privatewsv1.Unavailable{Reason: privatewsv1.UnavailableReason_ORDER_UNAVAILABLE, OrderIds: []uint64{1, 0}},
	}})
	expectContractRefusal(t, sub, ws, "c1")
}
