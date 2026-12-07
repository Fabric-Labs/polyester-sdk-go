package realtime

import (
	"reflect"
	"testing"
	"time"

	privatewsv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/privatews/v1"
)

func orderUnavailableFrame(orderIDs ...uint64) *privatewsv1.ServerMessage {
	return &privatewsv1.ServerMessage{Frame: &privatewsv1.ServerMessage_Unavailable{
		Unavailable: &privatewsv1.Unavailable{Reason: privatewsv1.UnavailableReason_ORDER_UNAVAILABLE, OrderIds: orderIDs},
	}}
}

func availableFrame() *privatewsv1.ServerMessage {
	return &privatewsv1.ServerMessage{Frame: &privatewsv1.ServerMessage_Available{Available: &privatewsv1.Available{}}}
}

func expectStaleOrders(t *testing.T, sub *Subscription[OrderStreamEvent], want []string) {
	t.Helper()
	stale := expectEvent[OrderStale](t, sub)
	if !stale.Stale || stale.Reason != "order_unavailable" || !reflect.DeepEqual(stale.OrderIDs, want) {
		t.Fatalf("stale %#v, want order_unavailable %v", stale, want)
	}
}

func expectCurrent(t *testing.T, sub *Subscription[OrderStreamEvent]) {
	t.Helper()
	if stale := expectEvent[OrderStale](t, sub); stale.Stale || stale.Reason != "" || len(stale.OrderIDs) != 0 {
		t.Fatalf("stale %#v, want current", stale)
	}
}

// staleThenResume streams a snapshot of orders 1 and 2, marks staleIDs
// unavailable, reaches ready, then has the server close with 1001 and confirms
// the reconnect, resumed from the cursor, as server subscription "s2".
func staleThenResume(t *testing.T, staleIDs ...uint64) (*Client, *Subscription[OrderStreamEvent], *fakeWS) {
	t.Helper()
	f := newFakePrivateServer(t)
	c := newTestOrderClient(t, f, testTiming())
	sub, first := connectOrders(t, f, c)
	seq := first.snapshot(t, "s1", 1, "c1", testOrder(1, 1), testOrder(2, 1))
	first.send(t, "s1", seq+1, orderUnavailableFrame(staleIDs...))
	first.send(t, "s1", seq+2, readyFrame())
	expectEvent[OrderSnapshot](t, sub)
	expectStaleOrders(t, sub, ids(staleIDs...))
	expectEvent[OrderReady](t, sub)

	first.closeWith(1001)
	expectEvent[OrderStreamDisconnected](t, sub)
	second := resumeOrders(t, f, "s2", "c1")
	expectEvent[OrderStreamConnected](t, sub)
	return c, sub, second
}

// A resumed subscription has not yet said whether the orders it named are
// current again, so the stale state outlives the Subscribed that confirms it.
func TestPrivateOrdersResumeKeepsOrdersStaleUntilAvailable(t *testing.T) {
	c, sub, second := staleThenResume(t, 1)
	expectNoEvent(t, sub, 50*time.Millisecond)

	// A consumer joining now reads the cached rows still marked stale.
	late := subscribeOrders(t, c, testAccount)
	expectEvent[OrderStreamConnected](t, late)
	if snapshot := expectEvent[OrderSnapshot](t, late); !reflect.DeepEqual(orderIDs(snapshot.Orders), ids(1, 2)) {
		t.Fatalf("late snapshot %v", orderIDs(snapshot.Orders))
	}
	expectStaleOrders(t, late, ids(1))
	expectNoEvent(t, late, 50*time.Millisecond)

	// The same order named again changes nothing, so nothing is delivered.
	second.send(t, "s2", 1, orderUnavailableFrame(1))
	expectNoEvent(t, sub, 50*time.Millisecond)
	expectNoEvent(t, late, 0)

	second.send(t, "s2", 2, availableFrame())
	for _, s := range []*Subscription[OrderStreamEvent]{sub, late} {
		expectCurrent(t, s)
		expectNoEvent(t, s, 50*time.Millisecond)
	}
}

// A quiet resume sends Subscribed then Ready: the view is current at Ready.
func TestPrivateOrdersQuietResumeIsCurrentAtReady(t *testing.T) {
	_, sub, second := staleThenResume(t, 1)
	expectNoEvent(t, sub, 50*time.Millisecond)

	second.send(t, "s2", 1, readyFrame())
	expectEvent[OrderReady](t, sub)
	expectCurrent(t, sub)
	expectNoEvent(t, sub, 50*time.Millisecond)
}

// An Unavailable on the resumed subscription before its Ready keeps its
// orders stale past the Ready, until Available.
func TestPrivateOrdersResumeUnavailableBeforeReadyStaysStale(t *testing.T) {
	_, sub, second := staleThenResume(t, 1)

	second.send(t, "s2", 1, orderUnavailableFrame(2))
	expectStaleOrders(t, sub, ids(2))
	second.send(t, "s2", 2, readyFrame())
	expectEvent[OrderReady](t, sub)
	expectNoEvent(t, sub, 50*time.Millisecond)

	second.send(t, "s2", 3, availableFrame())
	expectCurrent(t, sub)
}

// Each Unavailable carries the full list and replaces the previous one.
func TestPrivateOrdersUnavailableReplacesTheStaleOrders(t *testing.T) {
	c, sub, second := staleThenResume(t, 1, 2)

	second.send(t, "s2", 1, orderUnavailableFrame(2))
	expectStaleOrders(t, sub, ids(2))
	second.send(t, "s2", 2, readyFrame())
	expectEvent[OrderReady](t, sub)
	expectNoEvent(t, sub, 50*time.Millisecond)

	late := subscribeOrders(t, c, testAccount)
	expectEvent[OrderStreamConnected](t, late)
	expectEvent[OrderSnapshot](t, late)
	expectEvent[OrderReady](t, late)
	expectStaleOrders(t, late, ids(2))
	expectNoEvent(t, late, 50*time.Millisecond)
}

// A temporary failure before Ready shows as Unavailable then Available: the
// Available ends the outage, so the Ready after it finds the view current and
// nothing turns it stale again.
func TestPrivateOrdersAvailableBeforeReadyIsCurrentAtReady(t *testing.T) {
	_, sub, second := staleThenResume(t, 1)

	second.send(t, "s2", 1, orderUnavailableFrame(2))
	expectStaleOrders(t, sub, ids(2))
	second.send(t, "s2", 2, availableFrame())
	expectCurrent(t, sub)
	second.send(t, "s2", 3, readyFrame())
	expectEvent[OrderReady](t, sub)
	expectNoEvent(t, sub, 50*time.Millisecond)
}
