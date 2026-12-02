package realtime

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"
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
