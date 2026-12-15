package realtime

import (
	"context"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"testing"
	"time"
	"weak"

	"github.com/Fabric-Labs/polyester-sdk-go/internal/wsconn"
)

func trackedSubscriptions(c *Client) int {
	c.subsMu.Lock()
	defer c.subsMu.Unlock()
	return len(c.subs)
}

// centrifugoAckServer completes every connect and subscribe, then holds the
// connection open.
func centrifugoAckServer(t *testing.T) *httptest.Server {
	t.Helper()
	upgrader := wsconn.Upgrader{Subprotocols: []string{centrifugoProtobufSubprotocol}}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer func() { _ = conn.Close() }()
		for _, ack := range [][]byte{{2, 8, 1}, {2, 8, 2}} {
			if _, _, err := conn.ReadMessage(); err != nil {
				return
			}
			if err := conn.WriteMessage(wsconn.BinaryMessage, ack); err != nil {
				return
			}
		}
		for {
			if _, _, err := conn.ReadMessage(); err != nil {
				return
			}
		}
	}))
	t.Cleanup(server.Close)
	return server
}

// untracked waits until the client tracks want subscriptions and the garbage
// collector has reclaimed every one of refs.
func untracked[T any](c *Client, want int, refs ...weak.Pointer[Subscription[T]]) bool {
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		runtime.GC()
		gone := trackedSubscriptions(c) == want
		for _, ref := range refs {
			gone = gone && ref.Value() == nil
		}
		if gone {
			return true
		}
		time.Sleep(10 * time.Millisecond)
	}
	return false
}

// A closed subscription leaves the client: a long-lived client that opens
// and closes subscriptions keeps only the open ones for Close.
func TestClosedSubscriptionsLeaveTheClient(t *testing.T) {
	server := centrifugoAckServer(t)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	client := NewClient("ws"+strings.TrimPrefix(server.URL, "http"), "", nil, nil, 10)
	defer client.Close()
	decode := func(b []byte) (string, error) { return string(b), nil }

	open, err := SubscribeProto(ctx, client, "public:open:proto", decode)
	if err != nil {
		t.Fatal(err)
	}
	for i := range 3 {
		sub, err := SubscribeProto(ctx, client, "public:test:proto", decode)
		if err != nil {
			t.Fatal(err)
		}
		if got := trackedSubscriptions(client); got != 2 {
			t.Fatalf("round %d: %d tracked with two open, want 2", i, got)
		}
		sub.Close()
		if got := trackedSubscriptions(client); got != 1 {
			t.Fatalf("round %d: %d tracked after a close, want only the open one", i, got)
		}
	}
	client.Close()
	select {
	case <-open.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("Close left the open subscription running")
	}
	if got := trackedSubscriptions(client); got != 0 {
		t.Fatalf("%d tracked after Close", got)
	}
}

// An order stream subscription leaves the client once closed, as the other
// subscriptions do.
func TestClosedOrderSubscriptionsLeaveTheClient(t *testing.T) {
	f := newFakePrivateServer(t)
	c := newTestOrderClient(t, f, testTiming())
	for i := range 3 {
		sub, err := c.SubscribeOrders(context.Background(), "acc_42")
		if err != nil {
			t.Fatal(err)
		}
		if got := trackedSubscriptions(c); got != 1 {
			t.Fatalf("round %d: %d tracked with one open, want 1", i, got)
		}
		sub.Close()
		if got := trackedSubscriptions(c); got != 0 {
			t.Fatalf("round %d: %d tracked after its close, want 0", i, got)
		}
	}
}

// A subscription stopped by cancelling the context it was made with has
// ended: the client lets go of it without a Close.
func TestACancelledSubscriptionLeavesTheClient(t *testing.T) {
	server := centrifugoAckServer(t)
	client := NewClient("ws"+strings.TrimPrefix(server.URL, "http"), "", nil, nil, 10)
	defer client.Close()
	ctx, stop := context.WithCancel(context.Background())
	sub, err := SubscribeProto(ctx, client, "public:test:proto", func(b []byte) (string, error) { return string(b), nil })
	if err != nil {
		t.Fatal(err)
	}
	ref := weak.Make(sub)
	done := sub.Done()
	sub = nil
	stop()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("cancelling its context did not stop the subscription")
	}
	if !untracked(client, 0, ref) {
		t.Fatalf("%d tracked, the cancelled subscription still reachable", trackedSubscriptions(client))
	}
}

// A subscription whose first handshake fails returns no handle, and the
// client keeps nothing of it.
func TestAFailedHandshakeLeavesNothingTracked(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer server.Close()
	client := NewClient("ws"+strings.TrimPrefix(server.URL, "http"), "", nil, nil, 10)
	defer client.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	for i := range 3 {
		sub, err := SubscribeProto(ctx, client, "public:test:proto", func(b []byte) (string, error) { return string(b), nil })
		if err == nil || sub != nil {
			t.Fatalf("round %d: a refused upgrade gave %v, %v", i, sub, err)
		}
		if got := trackedSubscriptions(client); got != 0 {
			t.Fatalf("round %d: %d tracked after a failed handshake, want 0", i, got)
		}
	}
}

// An order stream subscription made with a context already cancelled can
// finish before SubscribeOrders registers it; the client keeps nothing of it.
func TestAnOrderSubscriptionFinishedDuringRegistrationLeavesTheClient(t *testing.T) {
	f := newFakePrivateServer(t)
	c := newTestOrderClient(t, f, testTiming())
	// Registration waits until the subscription has finished: the order the
	// race can take.
	testHookSubscribeOrdersSubscribed = func(done <-chan struct{}) {
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Error("a cancelled order subscription did not finish before registration")
		}
	}
	t.Cleanup(func() { testHookSubscribeOrdersSubscribed = nil })
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	for i := range 3 {
		sub, err := c.SubscribeOrders(ctx, "acc_42")
		if err != nil {
			t.Fatal(err)
		}
		select {
		case <-sub.Done():
		case <-time.After(5 * time.Second):
			t.Fatalf("round %d: a cancelled order subscription did not finish", i)
		}
		if !untracked[OrderStreamEvent](c, 0) {
			t.Fatalf("round %d: %d tracked after the cancelled subscription finished", i, trackedSubscriptions(c))
		}
	}
}
