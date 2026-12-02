package realtime

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

// Closing the client stops a snapshot-then-stream coordinator on it: it does
// not resubscribe to a closed client, and reports nothing for the close.
func TestClientCloseStopsASnapshotThenStream(t *testing.T) {
	server := centrifugoAckServer(t)
	client := NewClient("ws"+strings.TrimPrefix(server.URL, "http"), "", nil, nil, 10)
	var mu sync.Mutex
	var reported []error
	stream := NewSnapshotThenStream[string, string](SnapshotThenStreamConfig[string, string]{
		Client:                client,
		Channel:               "public:test:proto",
		Decode:                func(b []byte) (string, error) { return string(b), nil },
		FetchSnapshot:         func(context.Context) (string, error) { return "snapshot", nil },
		ReadPublication:       func(p string) []string { return []string{p} },
		ApplySnapshot:         func(string, []string) {},
		ApplyLivePublications: func([]string) {},
		OnError: func(err error) {
			mu.Lock()
			reported = append(reported, err)
			mu.Unlock()
		},
	})
	// The run outlives any deadline of its own: only a close stops it.
	if err := stream.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	client.Close()
	select {
	case <-stream.Done():
	case <-time.After(5 * time.Second):
		mu.Lock()
		defer mu.Unlock()
		t.Fatalf("still resubscribing after the client closed; reported %v", reported)
	}
	mu.Lock()
	got := append([]error(nil), reported...)
	mu.Unlock()
	if len(got) != 0 {
		t.Fatalf("reported %v for the client's own close", got)
	}
	if err := stream.Err(); err != nil {
		t.Fatalf("Err() = %v after the client's close", err)
	}
	// Closing the stream afterwards is still fine.
	stream.Close()
}

// reconnectServer acks the first connection, which the test then drops; the
// second connection is handled as the test sets it up.
type reconnectServer struct {
	srv *httptest.Server
	// first is the first connection, to drop.
	first chan *websocket.Conn
	// connecting is signalled once the second connection sent its connect
	// command; ack releases its handshake replies.
	connecting chan struct{}
	ack        chan struct{}
}

func newReconnectServer(t *testing.T, holdSecondAck bool) *reconnectServer {
	t.Helper()
	rs := &reconnectServer{
		first:      make(chan *websocket.Conn, 1),
		connecting: make(chan struct{}),
		ack:        make(chan struct{}),
	}
	var conns atomic.Int32
	upgrader := websocket.Upgrader{Subprotocols: []string{centrifugoProtobufSubprotocol}}
	rs.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer func() { _ = conn.Close() }()
		n := conns.Add(1)
		for i, ack := range [][]byte{{2, 8, 1}, {2, 8, 2}} {
			if _, _, err := conn.ReadMessage(); err != nil {
				return
			}
			if n == 2 && i == 0 {
				close(rs.connecting)
				if holdSecondAck {
					select {
					case <-rs.ack:
					case <-r.Context().Done():
						return
					}
				}
			}
			if err := conn.WriteMessage(websocket.BinaryMessage, ack); err != nil {
				return
			}
		}
		if n == 1 {
			rs.first <- conn
		}
		for {
			if _, _, err := conn.ReadMessage(); err != nil {
				return
			}
		}
	}))
	t.Cleanup(rs.srv.Close)
	return rs
}

type closeErrorLog struct {
	mu   sync.Mutex
	errs []error
}

func (l *closeErrorLog) add(err error) {
	l.mu.Lock()
	l.errs = append(l.errs, err)
	l.mu.Unlock()
}

func (l *closeErrorLog) since(n int) []error {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]error(nil), l.errs[n:]...)
}

func (l *closeErrorLog) len() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.errs)
}

func startReconnecting(t *testing.T, rs *reconnectServer, fetch func(context.Context) (string, error), log *closeErrorLog) (*Client, *SnapshotThenStream[string, string]) {
	t.Helper()
	client := NewClient("ws"+strings.TrimPrefix(rs.srv.URL, "http"), "", nil, nil, 10)
	stream := NewSnapshotThenStream[string, string](SnapshotThenStreamConfig[string, string]{
		Client:                client,
		Channel:               "public:test:proto",
		Decode:                func(b []byte) (string, error) { return string(b), nil },
		FetchSnapshot:         fetch,
		ReadPublication:       func(p string) []string { return []string{p} },
		ApplySnapshot:         func(string, []string) {},
		ApplyLivePublications: func([]string) {},
		OnError:               log.add,
	})
	if err := stream.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	// Drop the first connection: the coordinator reconnects.
	select {
	case conn := <-rs.first:
		_ = conn.Close()
	case <-time.After(5 * time.Second):
		t.Fatal("first connection never set up")
	}
	return client, stream
}

func expectStoppedQuietly(t *testing.T, stream *SnapshotThenStream[string, string], log *closeErrorLog, before int) {
	t.Helper()
	select {
	case <-stream.Done():
	case <-time.After(5 * time.Second):
		t.Fatalf("still running after the client closed; reported since %v", log.since(before))
	}
	if got := log.since(before); len(got) != 0 {
		t.Fatalf("reported %v for the client's own close", got)
	}
	stream.Close()
}

// A close while the reconnect's handshake is in flight stops the coordinator
// without reporting the interrupted handshake.
func TestClientCloseDuringTheReconnectHandshakeStopsQuietly(t *testing.T) {
	rs := newReconnectServer(t, true)
	log := &closeErrorLog{}
	client, stream := startReconnecting(t, rs, func(context.Context) (string, error) { return "snapshot", nil }, log)
	select {
	case <-rs.connecting:
	case <-time.After(5 * time.Second):
		t.Fatal("the coordinator never reconnected")
	}
	before := log.len()
	client.Close()
	expectStoppedQuietly(t, stream, log, before)
}

// A close while the reconnect's snapshot refresh waits on its context
// cancels it: the coordinator stops, reporting nothing.
func TestClientCloseDuringTheReconnectRefreshStopsQuietly(t *testing.T) {
	rs := newReconnectServer(t, false)
	log := &closeErrorLog{}
	var fetches atomic.Int32
	refreshing := make(chan struct{})
	fetch := func(ctx context.Context) (string, error) {
		if fetches.Add(1) == 1 {
			return "snapshot", nil
		}
		close(refreshing)
		<-ctx.Done()
		return "", ctx.Err()
	}
	client, stream := startReconnecting(t, rs, fetch, log)
	select {
	case <-refreshing:
	case <-time.After(5 * time.Second):
		t.Fatal("the reconnect never refreshed its snapshot")
	}
	before := log.len()
	client.Close()
	expectStoppedQuietly(t, stream, log, before)
}
