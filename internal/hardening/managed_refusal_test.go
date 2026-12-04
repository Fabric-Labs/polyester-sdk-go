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
// the token API, or whose token request is redirected, which the SDK refuses,
// ends with that refusal, as its subscription does: retrying cannot change it.

const privateChannel = "private:ledger:transfers:2305843009213693953:proto"

// tokenAPI answers subscription token requests as mode says: "ok" with a
// token, "refuse" with a 403, "redirect" with a 307 elsewhere. requests
// counts the token requests after mode left "ok".
type tokenAPI struct {
	url      string
	mode     atomic.Value
	requests atomic.Int64
}

func spawnTokenAPI(t *testing.T) *tokenAPI {
	t.Helper()
	api := &tokenAPI{}
	api.mode.Store("ok")
	server := hardening.NewTestServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mode := api.mode.Load().(string)
		if r.URL.Path == "/v1/rt/subscribe" && mode != "ok" {
			api.requests.Add(1)
		}
		if r.URL.Path == "/v1/rt/subscribe" && mode == "redirect" {
			http.Redirect(w, r, "https://elsewhere.invalid/v1/rt/subscribe", http.StatusTemporaryRedirect)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/v1/rt/subscribe" && mode == "refuse" {
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"code":"permission_denied","message":"no"}`))
			return
		}
		_, _ = w.Write([]byte(`{"token":"t"}`))
	}))
	t.Cleanup(server.Close)
	api.url = server.URL
	return api
}

// privateStream returns a stream on privateChannel whose snapshot fetch runs
// fetch.
func privateStream(t *testing.T, ws *hardening.CentrifugoHistory, api *tokenAPI, fetch func(context.Context) (string, error)) *realtime.SnapshotThenStream[string, []byte] {
	t.Helper()
	rt := newRT(ws.WSURL(), api.url, testCreds(t), 10*time.Second)
	t.Cleanup(rt.Close)
	stream := realtime.NewSnapshotThenStream(realtime.SnapshotThenStreamConfig[string, []byte]{
		Client:                rt,
		Channel:               privateChannel,
		Decode:                identityDecode,
		FetchSnapshot:         fetch,
		ReadPublication:       func(p []byte) [][]byte { return [][]byte{p} },
		ApplySnapshot:         func(string, [][]byte) {},
		ApplyLivePublications: func([][]byte) {},
	})
	t.Cleanup(stream.Close)
	return stream
}

func isRedirectRefusal(err error) bool {
	var redirected *sdkerrors.RedirectRefusedError
	return errors.As(err, &redirected)
}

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
	ws := hardening.SpawnCentrifugoHistory()
	defer ws.Close()
	ws.KeepHistory(privateChannel, "e1", hardening.Recovery{})
	api := spawnTokenAPI(t)
	stream := privateStream(t, ws, api, func(context.Context) (string, error) { return "snapshot", nil })
	if err := stream.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	ws.AwaitSubscribed(t, privateChannel)

	api.mode.Store("refuse")
	ws.DropConnection(privateChannel)

	awaitStopped(t, stream)
	var refused *sdkerrors.AuthError
	if !errors.As(stream.Err(), &refused) {
		t.Fatalf("Err() = %v, want the token refusal", stream.Err())
	}
}

func TestManagedStartRedirectedDuringTheFirstFetchFailsStart(t *testing.T) {
	ws := hardening.SpawnCentrifugoHistory()
	defer ws.Close()
	ws.KeepHistory(privateChannel, "e1", hardening.Recovery{})
	api := spawnTokenAPI(t)
	fetching := make(chan struct{}, 1)
	stream := privateStream(t, ws, api, func(ctx context.Context) (string, error) {
		fetching <- struct{}{}
		<-ctx.Done()
		return "", ctx.Err()
	})
	started := startInBackground(stream)
	ws.AwaitSubscribed(t, privateChannel)
	<-fetching

	api.mode.Store("redirect")
	ws.DropConnection(privateChannel)

	err := awaitStart(t, started)
	if !isRedirectRefusal(err) {
		t.Fatalf("Start returned %v, want the redirect refusal", err)
	}
	if stream.Err() != err {
		t.Fatalf("Err() = %v, want the error Start returned: %v", stream.Err(), err)
	}
	awaitStopped(t, stream)
}

// A redirect ends the stream at once: the stream never subscribes again, so
// a token API that would then refuse is never asked.
func TestManagedStreamRedirectedOnReconnectEndsWithoutSubscribingAgain(t *testing.T) {
	ws := hardening.SpawnCentrifugoHistory()
	defer ws.Close()
	ws.KeepHistory(privateChannel, "e1", hardening.Recovery{})
	api := spawnTokenAPI(t)
	stream := privateStream(t, ws, api, func(context.Context) (string, error) { return "snapshot", nil })
	if err := stream.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	ws.AwaitSubscribed(t, privateChannel)

	api.mode.Store("redirect")
	ws.DropConnection(privateChannel)
	hardening.WaitUntil(t, func() bool { return api.requests.Load() >= 1 }, 10*time.Second)
	api.mode.Store("refuse")

	awaitStopped(t, stream)
	if !isRedirectRefusal(stream.Err()) {
		t.Fatalf("Err() = %v, want the redirect refusal", stream.Err())
	}
	if got := api.requests.Load(); got != 1 {
		t.Fatalf("%d token requests after the redirect began, want only the redirected one", got)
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
