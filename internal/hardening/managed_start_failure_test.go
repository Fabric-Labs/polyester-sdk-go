package hardening_test

import (
	"context"
	"errors"
	"testing"
	"time"

	sdkerrors "github.com/Fabric-Labs/polyester-sdk-go/errors"
	"github.com/Fabric-Labs/polyester-sdk-go/internal/hardening"
	"github.com/Fabric-Labs/polyester-sdk-go/realtime"
)

// A managed stream that fails closed while its first snapshot fetch is in
// flight: Start returns that failure, not the cancellation of the fetch it
// ends. An error the stream recovers from is no such failure.

// streamWithAStuckFetch returns a stream that buffers at most two
// publications and whose snapshot fetch returns only when its context ends;
// fetching receives once the fetch starts.
func streamWithAStuckFetch(t *testing.T, wsURL string) (*realtime.SnapshotThenStream[string, []byte], chan struct{}) {
	t.Helper()
	rt := newRT(wsURL, "", nil, 10*time.Second)
	t.Cleanup(rt.Close)
	fetching := make(chan struct{}, 1)
	stream := realtime.NewSnapshotThenStream(realtime.SnapshotThenStreamConfig[string, []byte]{
		Client:  rt,
		Channel: recoveryChannel,
		Decode:  identityDecode,
		FetchSnapshot: func(ctx context.Context) (string, error) {
			fetching <- struct{}{}
			<-ctx.Done()
			return "", ctx.Err()
		},
		ReadPublication:       func(p []byte) [][]byte { return [][]byte{p} },
		ApplySnapshot:         func(string, [][]byte) {},
		ApplyLivePublications: func([][]byte) {},
		MaxBuffered:           2,
	})
	t.Cleanup(stream.Close)
	return stream, fetching
}

func startInBackground(stream *realtime.SnapshotThenStream[string, []byte]) chan error {
	started := make(chan error, 1)
	go func() { started <- stream.Start(context.Background()) }()
	return started
}

func awaitStart(t *testing.T, started chan error) error {
	t.Helper()
	select {
	case err := <-started:
		return err
	case <-time.After(10 * time.Second):
		t.Fatal("Start did not return")
		return nil
	}
}

func TestManagedStartReturnsAnOverflowDuringTheFirstFetch(t *testing.T) {
	ws := hardening.SpawnCentrifugoHistory()
	defer ws.Close()
	ws.KeepHistory(recoveryChannel, "e1", hardening.Recovery{})
	stream, fetching := streamWithAStuckFetch(t, ws.WSURL())
	started := startInBackground(stream)
	ws.AwaitSubscribed(t, recoveryChannel)
	<-fetching

	for _, payload := range []string{"1", "2", "3"} {
		ws.Publish(recoveryChannel, []byte(payload))
	}

	err := awaitStart(t, started)
	var overflow *sdkerrors.QueueOverflowError
	if !errors.As(err, &overflow) {
		t.Fatalf("Start returned %v, want the overflow", err)
	}
	if stream.Err() != err {
		t.Fatalf("Err() = %v, want the error Start returned: %v", stream.Err(), err)
	}
}

func TestManagedStartClosedDuringTheFirstFetchReportsNoFailure(t *testing.T) {
	ws := hardening.SpawnCentrifugoHistory()
	defer ws.Close()
	ws.KeepHistory(recoveryChannel, "e1", hardening.Recovery{})
	stream, fetching := streamWithAStuckFetch(t, ws.WSURL())
	started := startInBackground(stream)
	<-fetching

	stream.Close()

	if err := awaitStart(t, started); !errors.Is(err, context.Canceled) {
		t.Fatalf("Start returned %v, want the cancellation of its fetch", err)
	}
	if err := stream.Err(); err != nil {
		t.Fatalf("Err() = %v after a close", err)
	}
}

// The server ending the channel fails the stream closed through failClosed.
func TestManagedStartReturnsTheServerEndingDuringTheFirstFetch(t *testing.T) {
	frames := make(chan []byte, 1)
	ws := hardening.SpawnCentrifugoFrames(nil, frames)
	defer ws.Close()
	stream, fetching := streamWithAStuckFetch(t, ws.WSURL())
	started := startInBackground(stream)
	<-fetching

	frames <- hardening.CentrifugoUnsubscribe(recoveryChannel, 2000, "server unsubscribe")

	err := awaitStart(t, started)
	var ended *sdkerrors.SubscriptionEndedError
	if !errors.As(err, &ended) {
		t.Fatalf("Start returned %v, want the server's unsubscribe", err)
	}
	if stream.Err() != err {
		t.Fatalf("Err() = %v, want the error Start returned: %v", stream.Err(), err)
	}
}

// A lost connection is recorded in Err() while the stream reconnects; it is
// not why a close during the first fetch stopped the stream.
func TestManagedStartClosedAfterADroppedConnectionReportsNoFailure(t *testing.T) {
	ws := hardening.SpawnCentrifugoHistory()
	defer ws.Close()
	ws.KeepHistory(recoveryChannel, "e1", hardening.Recovery{})
	stream, fetching := streamWithAStuckFetch(t, ws.WSURL())
	started := startInBackground(stream)
	ws.AwaitSubscribed(t, recoveryChannel)
	<-fetching
	ws.StopConfirming()
	ws.DropConnection(recoveryChannel)
	hardening.WaitUntil(t, func() bool { return stream.Err() != nil }, 10*time.Second)
	dropped := stream.Err()

	stream.Close()

	if err := awaitStart(t, started); !errors.Is(err, context.Canceled) {
		t.Fatalf("Start returned %v, want the cancellation of its fetch, not the drop (%v)", err, dropped)
	}
}
