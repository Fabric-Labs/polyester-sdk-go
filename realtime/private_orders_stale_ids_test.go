package realtime

import (
	"reflect"
	"slices"
	"testing"
	"time"

	privatewsv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/privatews/v1"
)

// Only ORDER_UNAVAILABLE names orders; every other reason covers the whole
// view, so order IDs sent with it are not kept.
func TestDecodeUnavailableKeepsOrderIDsOnlyForOrderUnavailable(t *testing.T) {
	reasons := []privatewsv1.UnavailableReason{privatewsv1.UnavailableReason(99)}
	for value := range privatewsv1.UnavailableReason_name {
		reasons = append(reasons, privatewsv1.UnavailableReason(value))
	}
	slices.Sort(reasons)
	for _, reason := range reasons {
		t.Run(reason.String(), func(t *testing.T) {
			gotReason, gotIDs, err := decodeUnavailable(&privatewsv1.Unavailable{Reason: reason, OrderIds: []uint64{1, 2}})
			if err != nil {
				t.Fatal(err)
			}
			if gotReason != unavailableReason(reason) {
				t.Fatalf("reason %q, want %q", gotReason, unavailableReason(reason))
			}
			if reason == privatewsv1.UnavailableReason_ORDER_UNAVAILABLE {
				if !reflect.DeepEqual(gotIDs, ids(1, 2)) {
					t.Fatalf("order IDs %v, want %v", gotIDs, ids(1, 2))
				}
				return
			}
			if len(gotIDs) != 0 {
				t.Fatalf("order IDs %v for whole-view reason %q, want none", gotIDs, gotReason)
			}
		})
	}
}

func TestPrivateOrdersWholeViewUnavailableDropsOrderIDs(t *testing.T) {
	f := newFakePrivateServer(t)
	c := newTestOrderClient(t, f, testTiming())
	sub, ws := connectOrders(t, f, c)
	seq := ws.snapshot(t, "s1", 1, "c1", testOrder(1, 1), testOrder(2, 1))
	expectEvent[OrderSnapshot](t, sub)

	seq++
	ws.send(t, "s1", seq, &privatewsv1.ServerMessage{Frame: &privatewsv1.ServerMessage_Unavailable{
		Unavailable: &privatewsv1.Unavailable{Reason: privatewsv1.UnavailableReason_VIEW_BEHIND, OrderIds: []uint64{1}},
	}})
	if stale := expectEvent[OrderStale](t, sub); !stale.Stale || stale.Reason != "view_behind" || len(stale.OrderIDs) != 0 {
		t.Fatalf("stale %#v, want view_behind without order IDs", stale)
	}

	// Other IDs with the same whole-view reason change nothing.
	seq++
	ws.send(t, "s1", seq, &privatewsv1.ServerMessage{Frame: &privatewsv1.ServerMessage_Unavailable{
		Unavailable: &privatewsv1.Unavailable{Reason: privatewsv1.UnavailableReason_VIEW_BEHIND, OrderIds: []uint64{2}},
	}})
	expectNoEvent(t, sub, 50*time.Millisecond)

	// A consumer joining now gets the whole-view state without IDs either.
	late := subscribeOrders(t, c, testAccount)
	expectEvent[OrderStreamConnected](t, late)
	expectEvent[OrderSnapshot](t, late)
	if stale := expectEvent[OrderStale](t, late); !stale.Stale || stale.Reason != "view_behind" || len(stale.OrderIDs) != 0 {
		t.Fatalf("late stale %#v, want view_behind without order IDs", stale)
	}
}
