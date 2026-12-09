package polyester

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
	"github.com/Fabric-Labs/polyester-sdk-go/marketstream"
)

func marketStreamServer(t *testing.T) *httptest.Server {
	t.Helper()
	upgrader := wsconn.Upgrader{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ws, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer func() { _ = ws.Close() }()
		for {
			if _, _, err := ws.ReadMessage(); err != nil {
				return
			}
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

func trackedMarketStreams(c *Client) int {
	c.marketStreamsMu.Lock()
	defer c.marketStreamsMu.Unlock()
	return len(c.marketStreams)
}

// released waits until the client no longer tracks a stream and the
// garbage collector has reclaimed every one of refs.
func released(c *Client, tracked int, refs ...weak.Pointer[marketstream.Client]) bool {
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		runtime.GC()
		gone := trackedMarketStreams(c) == tracked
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

// A market stream closed while the client stays open is not kept by the
// client: a long-lived client that opens and closes streams holds only the
// open ones, which Close still closes.
func TestClosedMarketStreamsAreNotKeptByTheClient(t *testing.T) {
	srv := marketStreamServer(t)
	client, err := New(Config{APIURL: srv.URL, WSURL: "ws" + strings.TrimPrefix(srv.URL, "http"), SkipCatalogHydration: true})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = client.Close() }()
	open, err := client.MarketStream(context.Background(), marketstream.Config{})
	if err != nil {
		t.Fatal(err)
	}
	var refs []weak.Pointer[marketstream.Client]
	for i := range 3 {
		stream, err := client.MarketStream(context.Background(), marketstream.Config{})
		if err != nil {
			t.Fatal(err)
		}
		if got := trackedMarketStreams(client); got != 2 {
			t.Fatalf("round %d: %d tracked with two open, want 2", i, got)
		}
		refs = append(refs, weak.Make(stream))
		stream.Close()
		stream = nil
		if !released(client, 1, refs...) {
			t.Fatalf("round %d: %d streams tracked, closed ones still reachable", i, trackedMarketStreams(client))
		}
	}
	_ = client.Close()
	select {
	case <-open.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("Close left the open market stream running")
	}
}

// A stream that stopped on its own, here at the first lost connection
// without AutoReconnect, has nothing left for Close and is not kept either.
func TestAStoppedMarketStreamIsNotKeptByTheClient(t *testing.T) {
	drop := make(chan struct{})
	upgrader := wsconn.Upgrader{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ws, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		<-drop
		_ = ws.Close()
	}))
	defer srv.Close()
	client, err := New(Config{APIURL: srv.URL, WSURL: "ws" + strings.TrimPrefix(srv.URL, "http"), SkipCatalogHydration: true})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = client.Close() }()
	reconnect := false
	stream, err := client.MarketStream(context.Background(), marketstream.Config{AutoReconnect: &reconnect})
	if err != nil {
		t.Fatal(err)
	}
	ref := weak.Make(stream)
	close(drop)
	select {
	case <-stream.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("the stream did not stop when its connection was lost")
	}
	stream = nil
	if !released(client, 0, ref) {
		t.Fatalf("%d streams tracked, the stopped one still reachable", trackedMarketStreams(client))
	}
}
