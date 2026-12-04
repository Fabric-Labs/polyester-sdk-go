package hardening_test

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	sdkerrors "github.com/Fabric-Labs/polyester-sdk-go/errors"
	"github.com/Fabric-Labs/polyester-sdk-go/internal/hardening"
	"github.com/Fabric-Labs/polyester-sdk-go/realtime"
)

// A managed stream whose resubscribe is refused for good, by Centrifugo or by
// the token API, ends with that refusal, as its subscription does: retrying
// cannot change it.

func refuseChannel(string) (hardening.Refusal, bool) { return hardening.Refusal{Code: 103}, true }

func awaitStopped(t *testing.T, stream *realtime.SnapshotThenStream[string, []byte]) {
	t.Helper()
	select {
	case <-stream.Done():
	case <-time.After(10 * time.Second):
		t.Fatalf("the stream kept resubscribing; Err() = %v", stream.Err())
	}
}

func isChannelRefusal(err error) bool {
	var realtimeErr *sdkerrors.RealtimeError
	return errors.As(err, &realtimeErr) && strings.Contains(err.Error(), "centrifugo error 103")
}

func TestManagedStartRefusedDuringTheFirstFetchFailsStart(t *testing.T) {
	ws := hardening.SpawnCentrifugoHistory()
	defer ws.Close()
	ws.KeepHistory(recoveryChannel, "e1", hardening.Recovery{})
	stream, fetching := streamWithAStuckFetch(t, ws.WSURL())
	started := startInBackground(stream)
	ws.AwaitSubscribed(t, recoveryChannel)
	<-fetching

	ws.RefuseSubscribes(refuseChannel)
	ws.DropConnection(recoveryChannel)

	err := awaitStart(t, started)
	if !isChannelRefusal(err) {
		t.Fatalf("Start returned %v, want the refusal", err)
	}
	if stream.Err() != err {
		t.Fatalf("Err() = %v, want the error Start returned: %v", stream.Err(), err)
	}
	awaitStopped(t, stream)
}

func TestManagedStreamWithATokenRefusedOnReconnectEnds(t *testing.T) {
	const channel = "private:ledger:transfers:2305843009213693953:proto"
	ws := hardening.SpawnCentrifugoHistory()
	defer ws.Close()
	ws.KeepHistory(channel, "e1", hardening.Recovery{})
	var refusing atomic.Bool
	api := hardening.NewTestServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/v1/rt/subscribe" && refusing.Load() {
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"code":"permission_denied","message":"no"}`))
			return
		}
		_, _ = w.Write([]byte(`{"token":"t"}`))
	}))
	defer api.Close()
	rt := newRT(ws.WSURL(), api.URL, testCreds(t), 5*time.Second)
	defer rt.Close()
	stream := realtime.NewSnapshotThenStream(realtime.SnapshotThenStreamConfig[string, []byte]{
		Client:                rt,
		Channel:               channel,
		Decode:                identityDecode,
		FetchSnapshot:         func(context.Context) (string, error) { return "snapshot", nil },
		ReadPublication:       func(p []byte) [][]byte { return [][]byte{p} },
		ApplySnapshot:         func(string, [][]byte) {},
		ApplyLivePublications: func([][]byte) {},
	})
	defer stream.Close()
	if err := stream.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	ws.AwaitSubscribed(t, channel)

	refusing.Store(true)
	ws.DropConnection(channel)

	awaitStopped(t, stream)
	var refused *sdkerrors.AuthError
	if !errors.As(stream.Err(), &refused) {
		t.Fatalf("Err() = %v, want the token refusal", stream.Err())
	}
}

// A refusal while a gap's refresh fetch is in flight ends the stream without
// waiting for that fetch, which returns only once its context ends.
func TestManagedStreamRefusedDuringAGapRefreshEnds(t *testing.T) {
	ws := hardening.SpawnCentrifugoHistory()
	defer ws.Close()
	ws.KeepHistory(recoveryChannel, "e1", hardening.Recovery{})
	rt := newRT(ws.WSURL(), "", nil, 10*time.Second)
	defer rt.Close()
	var fetches atomic.Int64
	refetching := make(chan struct{}, 1)
	stream := realtime.NewSnapshotThenStream(realtime.SnapshotThenStreamConfig[string, []byte]{
		Client:  rt,
		Channel: recoveryChannel,
		Decode:  identityDecode,
		FetchSnapshot: func(ctx context.Context) (string, error) {
			if fetches.Add(1) == 1 {
				return "snapshot", nil
			}
			refetching <- struct{}{}
			<-ctx.Done()
			return "", ctx.Err()
		},
		ReadPublication:       func(p []byte) [][]byte { return [][]byte{p} },
		ApplySnapshot:         func(string, [][]byte) {},
		ApplyLivePublications: func([][]byte) {},
	})
	defer stream.Close()
	if err := stream.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	ws.AwaitSubscribed(t, recoveryChannel)

	// A gap: the stream restarted while the connection was down.
	ws.RestartStream(recoveryChannel, "e2")
	ws.DropConnection(recoveryChannel)
	ws.AwaitSubscribed(t, recoveryChannel)
	select {
	case <-refetching:
	case <-time.After(10 * time.Second):
		t.Fatal("the gap did not refresh the snapshot")
	}

	ws.RefuseSubscribes(refuseChannel)
	ws.DropConnection(recoveryChannel)

	awaitStopped(t, stream)
	if !isChannelRefusal(stream.Err()) {
		t.Fatalf("Err() = %v, want the refusal", stream.Err())
	}
}
