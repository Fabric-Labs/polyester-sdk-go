package realtime

import (
	"context"
	"errors"
	"net/http"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	sdkerrors "github.com/Fabric-Labs/polyester-sdk-go/errors"
)

// startRefreshWorkerStream starts a stream on a loopback Centrifugo server
// whose first fetch succeeds; later fetches, the requested refreshes', call
// fetch and applies call apply.
func startRefreshWorkerStream(t *testing.T, fetch func(context.Context) (string, error), apply func(), onError func(error)) (*Client, *SnapshotThenStream[string, string]) {
	t.Helper()
	server := centrifugoAckServer(t)
	client := NewClient("ws"+strings.TrimPrefix(server.URL, "http"), "", nil, nil, 10)
	t.Cleanup(client.Close)
	var fetches, applies atomic.Int32
	stream := NewSnapshotThenStream[string, string](SnapshotThenStreamConfig[string, string]{
		Client:  client,
		Channel: "public:test:proto",
		Decode:  func(b []byte) (string, error) { return string(b), nil },
		FetchSnapshot: func(ctx context.Context) (string, error) {
			if fetches.Add(1) == 1 || fetch == nil {
				return "snapshot", nil
			}
			return fetch(ctx)
		},
		ReadPublication: func(p string) []string { return []string{p} },
		ApplySnapshot: func(string, []string) {
			if applies.Add(1) > 1 && apply != nil {
				apply()
			}
		},
		ApplyLivePublications: func([]string) {},
		OnError:               onError,
	})
	if err := stream.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(stream.Close)
	return client, stream
}

// Close waits for a callback of the refresh RequestSnapshotRefresh started.
func TestCloseWaitsForARequestedRefreshCallback(t *testing.T) {
	entered := make(chan struct{})
	release := make(chan struct{})
	var returned atomic.Bool
	_, stream := startRefreshWorkerStream(t, nil, func() {
		close(entered)
		<-release
		returned.Store(true)
	}, nil)
	stream.RequestSnapshotRefresh(context.Background())
	waitFor(t, entered, "the requested refresh's ApplySnapshot")

	closeDone := make(chan struct{})
	go func() {
		stream.Close()
		close(closeDone)
	}()
	select {
	case <-closeDone:
		t.Fatal("Close returned while a requested refresh's callback was running")
	case <-time.After(50 * time.Millisecond):
	}
	close(release)
	waitFor(t, closeDone, "Close")
	if !returned.Load() {
		t.Fatal("Close returned before the callback did")
	}
}

// A requested refresh that fails the stream closed: its OnError has returned
// by the time Done closes, and so by the time Close returns.
func TestRequestedRefreshFailureCallbackEndsBeforeDone(t *testing.T) {
	defer runtime.GOMAXPROCS(runtime.GOMAXPROCS(1))
	var closed, sawClosed atomic.Bool
	var started, returned atomic.Int32
	_, stream := startRefreshWorkerStream(t, func(context.Context) (string, error) {
		// Past the longest retry wait: the stream fails closed at once.
		return "", rateLimited(60)
	}, nil, func(error) {
		started.Add(1)
		time.Sleep(10 * time.Millisecond)
		if closed.Load() {
			sawClosed.Store(true)
		}
		returned.Add(1)
	})
	stream.RequestSnapshotRefresh(context.Background())
	waitFor(t, stream.Done(), "Done")
	stream.Close()
	closed.Store(true)
	if got := returned.Load(); got != 1 {
		t.Fatalf("OnError calls returned before Close did: %d, want 1", got)
	}
	time.Sleep(50 * time.Millisecond)
	if sawClosed.Load() || started.Load() != 1 {
		t.Fatalf("OnError ran after Close returned (started %d)", started.Load())
	}
}

// Close called from a requested refresh's callback signals shutdown and
// returns; the stream then stops.
func TestCloseFromARequestedRefreshCallbackDoesNotDeadlock(t *testing.T) {
	returned := make(chan struct{})
	var stream *SnapshotThenStream[string, string]
	_, stream = startRefreshWorkerStream(t, nil, func() {
		stream.Close()
		close(returned)
	}, nil)
	stream.RequestSnapshotRefresh(context.Background())
	waitFor(t, returned, "Close from the callback")
	waitFor(t, stream.Done(), "Done")
}

// A requested refresh's fetch ends when the stream stops, so Close does not
// wait on a fetch that only its context ends.
func TestCloseEndsARequestedRefreshFetch(t *testing.T) {
	fetching := make(chan struct{})
	_, stream := startRefreshWorkerStream(t, func(ctx context.Context) (string, error) {
		close(fetching)
		<-ctx.Done()
		return "", ctx.Err()
	}, nil, nil)
	stream.RequestSnapshotRefresh(context.Background())
	waitFor(t, fetching, "the requested refresh's fetch")
	closeDone := make(chan struct{})
	go func() {
		stream.Close()
		close(closeDone)
	}()
	waitFor(t, closeDone, "Close")
	if err := stream.Err(); err != nil {
		t.Fatalf("Err() = %v after Close", err)
	}
}

// On a stream never started, Close waits for a requested refresh too.
func TestCloseOfAnUnstartedStreamWaitsForARequestedRefresh(t *testing.T) {
	entered := make(chan struct{})
	release := make(chan struct{})
	var returned atomic.Bool
	stream := NewSnapshotThenStream[string, int](SnapshotThenStreamConfig[string, int]{
		FetchSnapshot: func(context.Context) (string, error) { return "snap", nil },
		ApplySnapshot: func(string, []int) {
			close(entered)
			<-release
			returned.Store(true)
		},
		ApplyLivePublications: func([]int) {},
		ReadPublication:       func(p int) []int { return []int{p} },
		Decode:                func([]byte) (int, error) { return 0, nil },
	})
	stream.RequestSnapshotRefresh(context.Background())
	waitFor(t, entered, "ApplySnapshot")
	closeDone := make(chan struct{})
	go func() {
		stream.Close()
		close(closeDone)
	}()
	select {
	case <-closeDone:
		t.Fatal("Close returned while the requested refresh's callback was running")
	case <-time.After(50 * time.Millisecond):
	}
	close(release)
	waitFor(t, closeDone, "Close")
	if !returned.Load() {
		t.Fatal("Close returned before the callback did")
	}
}

// Closing the client from a requested refresh's callback does not wait on
// that callback either.
func TestClientCloseFromARequestedRefreshCallbackDoesNotDeadlock(t *testing.T) {
	returned := make(chan struct{})
	var client *Client
	client, stream := startRefreshWorkerStream(t, nil, func() {
		client.Close()
		close(returned)
	}, nil)
	stream.RequestSnapshotRefresh(context.Background())
	waitFor(t, returned, "Client.Close from the callback")
	waitFor(t, stream.Done(), "Done")
}

// initialRefreshStream is a stream on a loopback Centrifugo server whose
// initial refresh, the one Start runs, calls fetch, apply and onError.
func initialRefreshStream(t *testing.T, fetch func(context.Context) (string, error), apply func(), onError func(error)) (*Client, *SnapshotThenStream[string, string]) {
	t.Helper()
	server := centrifugoAckServer(t)
	client := NewClient("ws"+strings.TrimPrefix(server.URL, "http"), "", nil, nil, 10)
	t.Cleanup(client.Close)
	stream := NewSnapshotThenStream[string, string](SnapshotThenStreamConfig[string, string]{
		Client:          client,
		Channel:         "public:test:proto",
		Decode:          func(b []byte) (string, error) { return string(b), nil },
		FetchSnapshot:   fetch,
		ReadPublication: func(p string) []string { return []string{p} },
		ApplySnapshot: func(string, []string) {
			if apply != nil {
				apply()
			}
		},
		ApplyLivePublications: func([]string) {},
		OnError:               onError,
	})
	t.Cleanup(stream.Close)
	return client, stream
}

func unavailableSnapshot(context.Context) (string, error) {
	return "", &sdkerrors.ServerError{Msg: "snapshot 503", Status: http.StatusServiceUnavailable}
}

// Close, of the stream or of its client, made while a callback of Start's
// initial refresh runs waits for it; Start then returns its error.
func TestCloseWaitsForACallbackOfStartsRefresh(t *testing.T) {
	for _, tc := range []struct {
		name    string
		failing bool // the fetch fails and OnError blocks; else ApplySnapshot blocks
		client  bool // close the client rather than the stream
	}{
		{"OnError/stream.Close", true, false},
		{"OnError/client.Close", true, true},
		{"ApplySnapshot/stream.Close", false, false},
		{"ApplySnapshot/client.Close", false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			entered := make(chan struct{})
			release := make(chan struct{})
			var releaseOnce sync.Once
			releaseAll := func() { releaseOnce.Do(func() { close(release) }) }
			var returned atomic.Bool
			block := func() {
				close(entered)
				<-release
				returned.Store(true)
			}
			fetch := func(context.Context) (string, error) { return "snapshot", nil }
			var apply func()
			var onError func(error)
			if tc.failing {
				fetch = unavailableSnapshot
				onError = func(error) { block() }
			} else {
				apply = block
			}
			client, stream := initialRefreshStream(t, fetch, apply, onError)
			t.Cleanup(releaseAll) // first, on a failure, so the cleanup's Close ends
			started := make(chan error, 1)
			go func() { started <- stream.Start(context.Background()) }()
			waitFor(t, entered, "the initial refresh's callback")

			closeDone := make(chan struct{})
			go func() {
				if tc.client {
					client.Close()
				} else {
					stream.Close()
				}
				close(closeDone)
			}()
			select {
			case <-closeDone:
				t.Fatal("Close returned while a callback of Start's refresh was running")
			case <-time.After(50 * time.Millisecond):
			}
			releaseAll()
			waitFor(t, closeDone, "Close")
			if !returned.Load() {
				t.Fatal("Close returned before the callback did")
			}
			select {
			case err := <-started:
				if tc.failing && err == nil {
					t.Fatal("Start returned nil after its fetch failed")
				}
			case <-time.After(testWait):
				t.Fatal("Start did not return")
			}
			waitFor(t, stream.Done(), "Done")
		})
	}
}

// Close called from the OnError of Start's failed refresh returns at once,
// and Start returns the fetch's error.
func TestCloseFromTheOnErrorOfStartsRefreshDoesNotDeadlock(t *testing.T) {
	returned := make(chan struct{})
	var stream *SnapshotThenStream[string, string]
	_, stream = initialRefreshStream(t, unavailableSnapshot, nil, func(error) {
		stream.Close()
		close(returned)
	})
	started := make(chan error, 1)
	go func() { started <- stream.Start(context.Background()) }()
	waitFor(t, returned, "Close from OnError")
	select {
	case err := <-started:
		var serverErr *sdkerrors.ServerError
		if !errors.As(err, &serverErr) || serverErr.Status != http.StatusServiceUnavailable {
			t.Fatalf("Start = %v, want the fetch's 503", err)
		}
	case <-time.After(testWait):
		t.Fatal("Start did not return")
	}
	waitFor(t, stream.Done(), "Done")
}
