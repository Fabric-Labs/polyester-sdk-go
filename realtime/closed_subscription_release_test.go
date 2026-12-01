package realtime

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

func trackedSubscriptions(c *Client) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.subs)
}

// A closed subscription leaves the client: a long-lived client that opens
// and closes subscriptions keeps only the open ones for Close.
func TestClosedSubscriptionsLeaveTheClient(t *testing.T) {
	upgrader := websocket.Upgrader{Subprotocols: []string{centrifugoProtobufSubprotocol}}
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
			if err := conn.WriteMessage(websocket.BinaryMessage, ack); err != nil {
				return
			}
		}
		for {
			if _, _, err := conn.ReadMessage(); err != nil {
				return
			}
		}
	}))
	defer server.Close()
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
		sub, err := c.SubscribeOrders(context.Background(), "42")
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
