package realtime

import (
	"reflect"
	"testing"

	orderv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/orders/v1"
	privatewsv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/privatews/v1"
	"github.com/Fabric-Labs/polyester-sdk-go/models"
)

func testOrderWithLineage(id uint64, generation uint32) *orderv1.Order {
	order := testOrder(id, 1)
	order.Lineage = &orderv1.OrderLineage{Id: id + 100, Generation: generation}
	return order
}

func lineageGenerations(orders []models.Order) []uint32 {
	out := make([]uint32, 0, len(orders))
	for _, order := range orders {
		if order.Lineage == nil {
			out = append(out, 0)
			continue
		}
		out = append(out, order.Lineage.Generation)
	}
	return out
}

// A consumer that changes the events it received, against the advice to treat
// them as read-only, changes nothing a consumer joining later is sent: the
// catch-up snapshot and stale state come from the stream's own copy, not from
// values a consumer was handed. The stale order IDs were the stream's own
// slice, and the cached orders shared their pointer fields (Lineage,
// AttachedRisk, ...) with the delivered ones.
func TestPrivateOrdersCatchUpIsUnchangedByAConsumersEdits(t *testing.T) {
	f := newFakePrivateServer(t)
	c := newTestOrderClient(t, f, testTiming())
	first, ws := connectOrders(t, f, c)

	seq := ws.snapshot(t, "s1", 1, "c1", testOrderWithLineage(1, 1))
	snapshot := expectEvent[OrderSnapshot](t, first)
	snapshot.Orders[0].Lineage.Generation = 99

	seq++
	ws.send(t, "s1", seq, unitFrame("c2", []*orderv1.Order{testOrderWithLineage(2, 1)}, nil))
	unit := expectEvent[OrderUnit](t, first)
	unit.Orders[0].Lineage.Generation = 99

	seq++
	ws.send(t, "s1", seq, &privatewsv1.ServerMessage{Frame: &privatewsv1.ServerMessage_Unavailable{
		Unavailable: &privatewsv1.Unavailable{Reason: privatewsv1.UnavailableReason_ORDER_UNAVAILABLE, OrderIds: []uint64{5, 6}},
	}})
	stale := expectEvent[OrderStale](t, first)
	stale.OrderIDs[0] = "edited"

	late := subscribeOrders(t, c, testAccount)
	expectEvent[OrderStreamConnected](t, late)
	cached := expectEvent[OrderSnapshot](t, late)
	if got, want := orderIDs(cached.Orders), ids(1, 2); !reflect.DeepEqual(got, want) {
		t.Fatalf("catch-up order IDs %v; want %v", got, want)
	}
	if got := lineageGenerations(cached.Orders); !reflect.DeepEqual(got, []uint32{1, 1}) {
		t.Fatalf("catch-up lineage generations %v; want [1 1], as the server sent them", got)
	}
	cachedStale := expectEvent[OrderStale](t, late)
	if got, want := cachedStale.OrderIDs, ids(5, 6); !reflect.DeepEqual(got, want) {
		t.Fatalf("catch-up stale order IDs %v; want %v, as the server sent them", got, want)
	}

	// A third consumer is equally unaffected by the second one's edits.
	cached.Orders[1].Lineage.Generation = 42
	cachedStale.OrderIDs[1] = "edited"
	third := subscribeOrders(t, c, testAccount)
	expectEvent[OrderStreamConnected](t, third)
	if got := lineageGenerations(expectEvent[OrderSnapshot](t, third).Orders); !reflect.DeepEqual(got, []uint32{1, 1}) {
		t.Fatalf("third consumer's lineage generations %v; want [1 1]", got)
	}
	if got, want := expectEvent[OrderStale](t, third).OrderIDs, ids(5, 6); !reflect.DeepEqual(got, want) {
		t.Fatalf("third consumer's stale order IDs %v; want %v", got, want)
	}
}
