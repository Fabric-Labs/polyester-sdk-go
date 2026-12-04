package hardening_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	sdkerrors "github.com/Fabric-Labs/polyester-sdk-go/errors"
	"github.com/Fabric-Labs/polyester-sdk-go/internal/hardening"
	"github.com/Fabric-Labs/polyester-sdk-go/realtime"
)

// Centrifugo stream recovery across reconnects, through the public realtime
// client against a local Centrifugo-shaped socket that keeps history. The
// stream reports a lost connection in band, right after the last publication
// before it, and the resume after it: recovered, with the missed publications
// first, or a gap.

const recoveryChannel = "public:spot:trades:1:proto"

// event is an Event in a comparable form: "p1" for a publication,
// "disconnected", "recovered" or "gap".
func describe(event realtime.Event[[]byte]) string {
	switch event.Kind {
	case realtime.EventPublication:
		return string(event.Publication)
	case realtime.EventDisconnected:
		return "disconnected"
	case realtime.EventResumed:
		if event.Recovered {
			return "recovered"
		}
		return "gap"
	}
	return fmt.Sprintf("unknown kind %d", event.Kind)
}

func subscribeRecovering(t *testing.T, ws *hardening.CentrifugoHistory) *realtime.Subscription[realtime.Event[[]byte]] {
	t.Helper()
	rt := newRT(ws.WSURL(), "", nil, 5*time.Second)
	t.Cleanup(rt.Close)
	sub, err := realtime.SubscribeProto(context.Background(), rt, recoveryChannel, identityDecode)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(sub.Close)
	ws.AwaitSubscribed(t, recoveryChannel)
	return sub
}

// expectEvents reads the next events, wants them to be want, then nothing
// more for a moment.
func expectEvents(t *testing.T, sub *realtime.Subscription[realtime.Event[[]byte]], want ...string) {
	t.Helper()
	var got []string
	for len(got) < len(want) {
		select {
		case event, ok := <-sub.Messages():
			if !ok {
				t.Fatalf("subscription ended after %q: %v", got, sub.Err())
			}
			got = append(got, describe(event))
		case <-time.After(10 * time.Second):
			t.Fatalf("events %q, want %q", got, want)
		}
	}
	select {
	case event := <-sub.Messages():
		t.Fatalf("after %q, unexpected %q", got, describe(event))
	case <-time.After(200 * time.Millisecond):
	}
	if !slices.Equal(got, want) {
		t.Fatalf("events %q, want %q", got, want)
	}
}

func recoverFrom(epoch string, offset uint64) hardening.SubscribeRequest {
	return hardening.SubscribeRequest{Channel: recoveryChannel, Recover: true, Epoch: epoch, Offset: offset}
}

func expectRequests(t *testing.T, ws *hardening.CentrifugoHistory, want ...hardening.SubscribeRequest) {
	t.Helper()
	if got := ws.SubscribeRequests(); !reflect.DeepEqual(got, want) {
		t.Fatalf("subscribe requests %+v, want %+v", got, want)
	}
}

// A reconnect the server recovers: no gap. The missed publications arrive in
// order before the recovered marker, and the offsets continue.
func TestL2RecoveredResumeDeliversMissedPublicationsBeforeTheMarker(t *testing.T) {
	ws := hardening.SpawnCentrifugoHistory()
	t.Cleanup(ws.Close)
	ws.KeepHistory(recoveryChannel, "e1", hardening.Recovery{})
	sub := subscribeRecovering(t, ws)

	ws.Publish(recoveryChannel, []byte("p1"))
	ws.Publish(recoveryChannel, []byte("p2"))
	ws.DropConnection(recoveryChannel)
	ws.Publish(recoveryChannel, []byte("p3"))
	ws.Publish(recoveryChannel, []byte("p4"))
	expectEvents(t, sub, "p1", "p2", "disconnected", "p3", "p4", "recovered")
	if offset := ws.Publish(recoveryChannel, []byte("p5")); offset != 5 {
		t.Fatalf("p5 at offset %d", offset)
	}
	expectEvents(t, sub, "p5")
	plain := hardening.SubscribeRequest{Channel: recoveryChannel}
	expectRequests(t, ws, plain, recoverFrom("e1", 2))

	// A second drop recovers from the position the first resume reached.
	ws.DropConnection(recoveryChannel)
	ws.Publish(recoveryChannel, []byte("p6"))
	expectEvents(t, sub, "disconnected", "p6", "recovered")
	expectRequests(t, ws, plain, recoverFrom("e1", 2), recoverFrom("e1", 5))
	if err := sub.Err(); err != nil {
		t.Fatalf("Err() = %v", err)
	}
}

// A resume the server does not recover (its history expired) is a gap, with
// no publication before the marker.
func TestL2UnrecoveredResumeRaisesTheGap(t *testing.T) {
	ws := hardening.SpawnCentrifugoHistory()
	t.Cleanup(ws.Close)
	ws.KeepHistory(recoveryChannel, "e1", hardening.Recovery{Expired: true})
	sub := subscribeRecovering(t, ws)

	ws.Publish(recoveryChannel, []byte("p1"))
	ws.DropConnection(recoveryChannel)
	ws.Publish(recoveryChannel, []byte("p2"))
	expectEvents(t, sub, "p1", "disconnected", "gap")
	if got := ws.SubscribeRequests()[1]; got != recoverFrom("e1", 1) {
		t.Fatalf("resubscribe %+v", got)
	}
	// The stream continues from the server's position.
	ws.Publish(recoveryChannel, []byte("p3"))
	expectEvents(t, sub, "p3")
}

// A stream that restarted with a new epoch while the client was away is a
// gap, and its offsets, lower than the old epoch's, are delivered.
func TestL2ChangedEpochRaisesTheGapAndRestartsTheOffsets(t *testing.T) {
	ws := hardening.SpawnCentrifugoHistory()
	t.Cleanup(ws.Close)
	ws.KeepHistory(recoveryChannel, "e1", hardening.Recovery{})
	sub := subscribeRecovering(t, ws)

	for _, payload := range []string{"p1", "p2", "p3"} {
		ws.Publish(recoveryChannel, []byte(payload))
	}
	ws.DropConnection(recoveryChannel)
	ws.RestartStream(recoveryChannel, "e2")
	ws.Publish(recoveryChannel, []byte("q1"))
	expectEvents(t, sub, "p1", "p2", "p3", "disconnected", "gap")
	if got := ws.SubscribeRequests()[1]; got != recoverFrom("e1", 3) {
		t.Fatalf("resubscribe %+v", got)
	}
	if offset := ws.Publish(recoveryChannel, []byte("q2")); offset != 2 {
		t.Fatalf("q2 at offset %d", offset)
	}
	expectEvents(t, sub, "q2")

	// The next resume recovers within the new epoch.
	ws.DropConnection(recoveryChannel)
	ws.Publish(recoveryChannel, []byte("q3"))
	expectEvents(t, sub, "disconnected", "q3", "recovered")
	if got := ws.SubscribeRequests()[2]; got != recoverFrom("e2", 2) {
		t.Fatalf("second resubscribe %+v", got)
	}
}

// A publication the stream delivered already is not delivered again: not
// when the recovery returns it, nor when it arrives live a second time.
func TestL2DuplicatesAreDeliveredOnce(t *testing.T) {
	ws := hardening.SpawnCentrifugoHistory()
	t.Cleanup(ws.Close)
	ws.KeepHistory(recoveryChannel, "e1", hardening.Recovery{Overlap: 2})
	sub := subscribeRecovering(t, ws)

	ws.Publish(recoveryChannel, []byte("p1"))
	ws.Publish(recoveryChannel, []byte("p2"))
	ws.DropConnection(recoveryChannel)
	ws.Publish(recoveryChannel, []byte("p3"))
	ws.Publish(recoveryChannel, []byte("p4"))
	expectEvents(t, sub, "p1", "p2", "disconnected", "p3", "p4", "recovered")
	ws.Republish(recoveryChannel, 4)
	ws.Republish(recoveryChannel, 1)
	ws.Publish(recoveryChannel, []byte("p5"))
	expectEvents(t, sub, "p5")
}

// managedRecording is a snapshot-then-stream consumer: what it applied, and
// how often it loaded its snapshot and saw a reconnect.
type managedRecording struct {
	stream     *realtime.SnapshotThenStream[string, []byte]
	mu         sync.Mutex
	applied    []string
	fetches    atomic.Int64
	reconnects atomic.Int64
	// reads counts the publications read: buffered or applied.
	reads atomic.Int64
	// failFrom, when above 0, makes every snapshot fetch from that number on
	// fail.
	failFrom atomic.Int64
	rt       *realtime.Client
}

func (m *managedRecording) record(items ...string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.applied = append(m.applied, items...)
}

func (m *managedRecording) awaitApplied(t *testing.T, want ...string) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		m.mu.Lock()
		got := slices.Clone(m.applied)
		m.mu.Unlock()
		if slices.Equal(got, want) {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("applied %q, want %q", got, want)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// startManaged starts a managed stream on ws. Its second snapshot fetch waits
// for blockSecond to close, when given.
func startManaged(t *testing.T, ws *hardening.CentrifugoHistory, blockSecond <-chan struct{}) *managedRecording {
	t.Helper()
	holds := map[int64]<-chan struct{}{}
	if blockSecond != nil {
		holds[2] = blockSecond
	}
	m := newManaged(t, ws, holds)
	if err := m.stream.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	ws.AwaitSubscribed(t, recoveryChannel)
	return m
}

// newManaged returns a managed stream, not started, whose snapshot fetch
// number n, for each n in holds, waits until holds[n] closes.
func newManaged(t *testing.T, ws *hardening.CentrifugoHistory, holds map[int64]<-chan struct{}) *managedRecording {
	t.Helper()
	m := &managedRecording{}
	asStrings := func(items [][]byte) []string {
		out := make([]string, len(items))
		for i, item := range items {
			out[i] = string(item)
		}
		return out
	}
	rt := newRT(ws.WSURL(), "", nil, 5*time.Second)
	t.Cleanup(rt.Close)
	m.rt = rt
	m.stream = realtime.NewSnapshotThenStream(realtime.SnapshotThenStreamConfig[string, []byte]{
		Client:  rt,
		Channel: recoveryChannel,
		Decode:  identityDecode,
		FetchSnapshot: func(context.Context) (string, error) {
			n := m.fetches.Add(1)
			if release, ok := holds[n]; ok {
				<-release
			}
			if from := m.failFrom.Load(); from > 0 && n >= from {
				return "", errors.New("snapshot unavailable")
			}
			return fmt.Sprintf("snapshot %d", n), nil
		},
		ReadPublication: func(p []byte) [][]byte {
			m.reads.Add(1)
			return [][]byte{p}
		},
		ApplySnapshot: func(snapshot string, pending [][]byte) {
			m.record(snapshot)
			m.record(asStrings(pending)...)
		},
		ApplyLivePublications:    func(items [][]byte) { m.record(asStrings(items)...) },
		ApplyDrainedPublications: func(items [][]byte) { m.record(asStrings(items)...) },
		OnReconnect:              func() { m.reconnects.Add(1) },
		MaxBuffered:              8,
	})
	t.Cleanup(m.stream.Close)
	return m
}

// A managed stream keeps its snapshot across a recovered resume: the missed
// publication is applied live, and no snapshot is loaded again.
func TestL2ManagedStreamDoesNotReloadAfterARecoveredResume(t *testing.T) {
	ws := hardening.SpawnCentrifugoHistory()
	t.Cleanup(ws.Close)
	ws.KeepHistory(recoveryChannel, "e1", hardening.Recovery{})
	m := startManaged(t, ws, nil)

	ws.Publish(recoveryChannel, []byte("a"))
	m.awaitApplied(t, "snapshot 1", "a")
	ws.DropConnection(recoveryChannel)
	ws.Publish(recoveryChannel, []byte("b"))
	m.awaitApplied(t, "snapshot 1", "a", "b")
	ws.AwaitSubscribed(t, recoveryChannel)
	ws.Publish(recoveryChannel, []byte("c"))
	m.awaitApplied(t, "snapshot 1", "a", "b", "c")
	if got := m.reconnects.Load(); got != 1 {
		t.Fatalf("OnReconnect ran %d times, want 1", got)
	}
	if got := m.fetches.Load(); got != 1 {
		t.Fatalf("snapshot fetched %d times, want 1: no reload", got)
	}
	if !m.stream.IsReady() || m.stream.Err() != nil {
		t.Fatalf("ready %v, Err() = %v", m.stream.IsReady(), m.stream.Err())
	}
}

// After a resume that did not recover, a managed stream loads its snapshot
// again.
func TestL2ManagedStreamReloadsAfterAGap(t *testing.T) {
	ws := hardening.SpawnCentrifugoHistory()
	t.Cleanup(ws.Close)
	ws.KeepHistory(recoveryChannel, "e1", hardening.Recovery{Expired: true})
	m := startManaged(t, ws, nil)

	ws.Publish(recoveryChannel, []byte("a"))
	m.awaitApplied(t, "snapshot 1", "a")
	ws.DropConnection(recoveryChannel)
	ws.Publish(recoveryChannel, []byte("lost"))
	m.awaitApplied(t, "snapshot 1", "a", "snapshot 2")
	ws.Publish(recoveryChannel, []byte("c"))
	m.awaitApplied(t, "snapshot 1", "a", "snapshot 2", "c")
	if got := m.reconnects.Load(); got != 1 {
		t.Fatalf("OnReconnect ran %d times, want 1", got)
	}
	if got := m.fetches.Load(); got != 2 {
		t.Fatalf("snapshot fetched %d times, want 2: one reload", got)
	}
	if !m.stream.IsReady() {
		t.Fatal("not ready after the reload")
	}
}

// awaitEnd waits for the subscription's channel to close and returns Err.
func awaitEnd(t *testing.T, sub *realtime.Subscription[realtime.Event[[]byte]]) error {
	t.Helper()
	for {
		select {
		case event, ok := <-sub.Messages():
			if !ok {
				return sub.Err()
			}
			t.Fatalf("unexpected %q before the end", describe(event))
		case <-time.After(10 * time.Second):
			t.Fatal("subscription did not end")
		}
	}
}

// A recovered set is delivered whole or not at all: one publication in its
// middle that does not decode ends the subscription, as a live one does, with
// none of the set delivered.
func TestL2RecoveredSetWithAnUndecodablePublicationIsNotDelivered(t *testing.T) {
	ws := hardening.SpawnCentrifugoHistory()
	t.Cleanup(ws.Close)
	ws.KeepHistory(recoveryChannel, "e1", hardening.Recovery{})
	rt := newRT(ws.WSURL(), "", nil, 5*time.Second)
	t.Cleanup(rt.Close)
	sub, err := realtime.SubscribeProto(context.Background(), rt, recoveryChannel, func(b []byte) ([]byte, error) {
		if string(b) == "bad" {
			return nil, fmt.Errorf("undecodable")
		}
		return b, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(sub.Close)
	ws.AwaitSubscribed(t, recoveryChannel)

	ws.Publish(recoveryChannel, []byte("p1"))
	ws.DropConnection(recoveryChannel)
	ws.Publish(recoveryChannel, []byte("p2"))
	ws.Publish(recoveryChannel, []byte("bad"))
	ws.Publish(recoveryChannel, []byte("p4"))
	expectEventsThenEnd(t, sub, "p1", "disconnected")
	if err := sub.Err(); err == nil || !strings.Contains(err.Error(), "undecodable") {
		t.Fatalf("Err() = %v, want the decode error", err)
	}
}

// expectEventsThenEnd reads the events, then wants the subscription to end.
func expectEventsThenEnd(t *testing.T, sub *realtime.Subscription[realtime.Event[[]byte]], want ...string) {
	t.Helper()
	var got []string
	for len(got) < len(want) {
		select {
		case event, ok := <-sub.Messages():
			if !ok {
				t.Fatalf("ended after %q, want %q first: %v", got, want, sub.Err())
			}
			got = append(got, describe(event))
		case <-time.After(10 * time.Second):
			t.Fatalf("events %q, want %q", got, want)
		}
	}
	if !slices.Equal(got, want) {
		t.Fatalf("events %q, want %q", got, want)
	}
	_ = awaitEnd(t, sub)
}

// A server that answers recovered from another epoch is not trusted: the
// resume is a gap, and none of what it returned is delivered.
func TestL2RecoveredAnswerFromAnotherEpochIsAGap(t *testing.T) {
	ws := hardening.SpawnCentrifugoHistory()
	t.Cleanup(ws.Close)
	ws.KeepHistory(recoveryChannel, "e1", hardening.Recovery{IgnoreEpoch: true})
	sub := subscribeRecovering(t, ws)

	ws.Publish(recoveryChannel, []byte("p1"))
	ws.DropConnection(recoveryChannel)
	ws.RestartStream(recoveryChannel, "e2")
	ws.Publish(recoveryChannel, []byte("q1"))
	ws.Publish(recoveryChannel, []byte("q2"))
	expectEvents(t, sub, "p1", "disconnected", "gap")
	if got := ws.SubscribeRequests()[1]; got != recoverFrom("e1", 1) {
		t.Fatalf("resubscribe %+v", got)
	}
	ws.Publish(recoveryChannel, []byte("q3"))
	expectEvents(t, sub, "q3")
}

// Publications a server returns while saying it did not recover are not
// delivered: the resume is a gap.
func TestL2PublicationsReturnedWithoutRecoveryAreNotDelivered(t *testing.T) {
	ws := hardening.SpawnCentrifugoHistory()
	t.Cleanup(ws.Close)
	ws.KeepHistory(recoveryChannel, "e1", hardening.Recovery{ExpiredWithPublications: true})
	sub := subscribeRecovering(t, ws)

	ws.Publish(recoveryChannel, []byte("p1"))
	ws.DropConnection(recoveryChannel)
	ws.Publish(recoveryChannel, []byte("p2"))
	expectEvents(t, sub, "p1", "disconnected", "gap")
}

// After a recovered resume the stream continues from the server's position,
// also past publications the server left out, as a filter does.
func TestL2RecoveredResumeContinuesFromTheServersPosition(t *testing.T) {
	ws := hardening.SpawnCentrifugoHistory()
	t.Cleanup(ws.Close)
	ws.KeepHistory(recoveryChannel, "e1", hardening.Recovery{Filtered: 1})
	sub := subscribeRecovering(t, ws)

	ws.Publish(recoveryChannel, []byte("p1"))
	ws.DropConnection(recoveryChannel)
	ws.Publish(recoveryChannel, []byte("p2"))
	ws.Publish(recoveryChannel, []byte("p3"))
	expectEvents(t, sub, "p1", "disconnected", "p2", "recovered")
	ws.Republish(recoveryChannel, 3)
	ws.Publish(recoveryChannel, []byte("p4"))
	expectEvents(t, sub, "p4")
}

// The stream ends with the refusal when the server refuses the channel on a
// reconnect: a refusal that retrying cannot change.
func TestL2RefusedChannelOnReconnectEndsTheSubscription(t *testing.T) {
	ws := hardening.SpawnCentrifugoHistory()
	t.Cleanup(ws.Close)
	ws.KeepHistory(recoveryChannel, "e1", hardening.Recovery{})
	sub := subscribeRecovering(t, ws)

	ws.Publish(recoveryChannel, []byte("p1"))
	ws.RefuseSubscribes(func(string) (hardening.Refusal, bool) { return hardening.Refusal{Code: 103}, true })
	ws.DropConnection(recoveryChannel)
	expectEventsThenEnd(t, sub, "p1", "disconnected")
	if err := sub.Err(); err == nil || !strings.Contains(err.Error(), "centrifugo error 103") {
		t.Fatalf("Err() = %v, want the refusal", err)
	}
}

// An expired-token reply on a reconnect is retried with a fresh token, as
// Centrifugo's clients do.
func TestL2ExpiredTokenReplyOnReconnectIsRetried(t *testing.T) {
	ws := hardening.SpawnCentrifugoHistory()
	t.Cleanup(ws.Close)
	ws.KeepHistory(recoveryChannel, "e1", hardening.Recovery{})
	sub := subscribeRecovering(t, ws)

	ws.Publish(recoveryChannel, []byte("p1"))
	var replies atomic.Int64
	ws.RefuseSubscribes(func(string) (hardening.Refusal, bool) {
		return hardening.Refusal{Code: 109}, replies.Add(1) == 1
	})
	ws.DropConnection(recoveryChannel)
	expectEvents(t, sub, "p1", "disconnected", "recovered")
	if err := sub.Err(); err != nil {
		t.Fatalf("Err() = %v", err)
	}
}

// The stream ends with the refusal when the token API refuses the token for a
// reconnect.
func TestL2RefusedTokenOnReconnectEndsTheSubscription(t *testing.T) {
	const channel = "private:ledger:transfers:2305843009213693953:proto"
	ws := hardening.SpawnCentrifugoHistory()
	t.Cleanup(ws.Close)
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
	t.Cleanup(api.Close)
	rt := newRT(ws.WSURL(), api.URL, testCreds(t), 5*time.Second)
	t.Cleanup(rt.Close)
	sub, err := realtime.SubscribeProto(context.Background(), rt, channel, identityDecode)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(sub.Close)
	ws.AwaitSubscribed(t, channel)

	refusing.Store(true)
	ws.DropConnection(channel)
	expectEventsThenEnd(t, sub, "disconnected")
	var refused *sdkerrors.AuthError
	if !errors.As(sub.Err(), &refused) {
		t.Fatalf("Err() = %v, want the token refusal", sub.Err())
	}
}

// Closing a subscription while it reconnects ends it cleanly: the lost
// connection it was retrying is no error of the stream.
func TestL2CloseWhileReconnectingEndsCleanly(t *testing.T) {
	ws := hardening.SpawnCentrifugoHistory()
	t.Cleanup(ws.Close)
	sub := subscribeRecovering(t, ws)

	connects := ws.Connects()
	ws.StopConfirming()
	ws.DropConnection(recoveryChannel)
	expectEvents(t, sub, "disconnected")
	// Close while the reconnect's socket waits for the connect reply, past
	// the backoff.
	hardening.WaitUntil(t, func() bool { return ws.Connects() > connects }, 10*time.Second)
	sub.Close()
	if err := awaitEnd(t, sub); err != nil {
		t.Fatalf("Err() = %v after Close, want nil", err)
	}
}

// A gap reported while the snapshot refresh of an earlier gap runs refreshes
// again: the first refresh may predate what the second drop missed.
func TestL2ManagedStreamRefreshesAgainForAGapDuringARefresh(t *testing.T) {
	ws := hardening.SpawnCentrifugoHistory()
	t.Cleanup(ws.Close)
	ws.KeepHistory(recoveryChannel, "e1", hardening.Recovery{Expired: true})
	release := make(chan struct{})
	m := startManaged(t, ws, release)

	ws.Publish(recoveryChannel, []byte("a"))
	m.awaitApplied(t, "snapshot 1", "a")
	ws.DropConnection(recoveryChannel)
	// The first gap's refresh waits on its fetch.
	hardening.WaitUntil(t, func() bool { return m.fetches.Load() == 2 }, 10*time.Second)
	ws.AwaitSubscribed(t, recoveryChannel)
	ws.DropConnection(recoveryChannel)
	ws.AwaitSubscribed(t, recoveryChannel)
	// The second gap arrived while the first refresh runs.
	hardening.WaitUntil(t, func() bool { return m.reconnects.Load() == 2 }, 10*time.Second)
	ws.Publish(recoveryChannel, []byte("b"))
	close(release)
	hardening.WaitUntil(t, func() bool { return m.fetches.Load() == 3 }, 10*time.Second)
	hardening.WaitUntil(t, func() bool {
		m.mu.Lock()
		defer m.mu.Unlock()
		return slices.Contains(m.applied, "b") && slices.Contains(m.applied, "snapshot 3")
	}, 10*time.Second)
	time.Sleep(200 * time.Millisecond)
	if got := m.fetches.Load(); got != 3 {
		t.Fatalf("snapshot fetched %d times, want 3", got)
	}
}

// A second gap while a refresh waits on its fetch discards that refresh's
// snapshot, which predates the gap: it is never applied, with publications
// after the gap merged into it. The second gap's refresh takes them.
func TestL2ManagedStreamDiscardsASnapshotOlderThanASecondGap(t *testing.T) {
	ws := hardening.SpawnCentrifugoHistory()
	t.Cleanup(ws.Close)
	ws.KeepHistory(recoveryChannel, "e1", hardening.Recovery{Expired: true})
	release := make(chan struct{})
	m := startManaged(t, ws, release)

	ws.Publish(recoveryChannel, []byte("a"))
	m.awaitApplied(t, "snapshot 1", "a")
	ws.DropConnection(recoveryChannel)
	hardening.WaitUntil(t, func() bool { return m.fetches.Load() == 2 }, 10*time.Second)
	ws.AwaitSubscribed(t, recoveryChannel)
	ws.DropConnection(recoveryChannel)
	ws.AwaitSubscribed(t, recoveryChannel)
	hardening.WaitUntil(t, func() bool { return m.reconnects.Load() == 2 }, 10*time.Second)
	ws.Publish(recoveryChannel, []byte("b"))
	close(release)

	m.awaitApplied(t, "snapshot 1", "a", "snapshot 3", "b")
	time.Sleep(200 * time.Millisecond)
	m.awaitApplied(t, "snapshot 1", "a", "snapshot 3", "b")
}

// A gap discards a refresh RequestSnapshotRefresh began before it: its
// snapshot predates the publications after the gap, which go into the gap's
// refresh instead.
func TestL2ManagedStreamGapDiscardsARequestedRefreshInFlight(t *testing.T) {
	ws := hardening.SpawnCentrifugoHistory()
	t.Cleanup(ws.Close)
	ws.KeepHistory(recoveryChannel, "e1", hardening.Recovery{Expired: true})
	release := make(chan struct{})
	m := startManaged(t, ws, release)
	m.stream.RequestSnapshotRefresh(context.Background())
	hardening.WaitUntil(t, func() bool { return m.fetches.Load() == 2 }, 10*time.Second)

	ws.DropConnection(recoveryChannel)
	ws.AwaitSubscribed(t, recoveryChannel)
	hardening.WaitUntil(t, func() bool { return m.reconnects.Load() == 1 }, 10*time.Second)
	ws.Publish(recoveryChannel, []byte("x"))
	hardening.WaitUntil(t, func() bool { return m.reads.Load() == 1 }, 10*time.Second)
	close(release)

	m.awaitApplied(t, "snapshot 1", "snapshot 3", "x")
	time.Sleep(200 * time.Millisecond)
	m.awaitApplied(t, "snapshot 1", "snapshot 3", "x")
}

// A gap during Start's first fetch discards that fetch's snapshot: Start
// returns ready only once a snapshot newer than the gap is applied.
func TestL2ManagedStartReturnsReadyWithASnapshotNewerThanAGapDuringItsFetch(t *testing.T) {
	ws := hardening.SpawnCentrifugoHistory()
	t.Cleanup(ws.Close)
	ws.KeepHistory(recoveryChannel, "e1", hardening.Recovery{Expired: true})
	release := make(chan struct{})
	m := newManaged(t, ws, map[int64]<-chan struct{}{1: release})
	started := make(chan error, 1)
	go func() { started <- m.stream.Start(context.Background()) }()
	ws.AwaitSubscribed(t, recoveryChannel)
	hardening.WaitUntil(t, func() bool { return m.fetches.Load() == 1 }, 10*time.Second)

	ws.DropConnection(recoveryChannel)
	ws.AwaitSubscribed(t, recoveryChannel)
	hardening.WaitUntil(t, func() bool { return m.reconnects.Load() == 1 }, 10*time.Second)
	ws.Publish(recoveryChannel, []byte("x"))
	hardening.WaitUntil(t, func() bool { return m.reads.Load() == 1 }, 10*time.Second)
	close(release)

	select {
	case err := <-started:
		if err != nil {
			t.Fatalf("Start returned %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("Start did not return")
	}
	if !m.stream.IsReady() {
		t.Fatal("Start returned before the stream was ready")
	}
	m.mu.Lock()
	applied := slices.Clone(m.applied)
	m.mu.Unlock()
	if len(applied) < 2 || applied[0] == "snapshot 1" || !strings.HasPrefix(applied[0], "snapshot ") || applied[1] != "x" {
		t.Fatalf("applied %q when Start returned, want a snapshot newer than the gap, then x", applied)
	}
}

// A RefreshSnapshot a gap superseded mid-fetch returns only once the gap's
// newer snapshot is applied and the stream is ready: nil means a snapshot
// newer than its call is applied.
func TestL2ManagedRefreshSnapshotSupersededByAGapReturnsWithTheNewerSnapshot(t *testing.T) {
	ws := hardening.SpawnCentrifugoHistory()
	t.Cleanup(ws.Close)
	ws.KeepHistory(recoveryChannel, "e1", hardening.Recovery{Expired: true})
	releaseManual := make(chan struct{})
	releaseGap := make(chan struct{})
	var manualOnce, gapOnce sync.Once
	openManual := func() { manualOnce.Do(func() { close(releaseManual) }) }
	openGap := func() { gapOnce.Do(func() { close(releaseGap) }) }
	m := newManaged(t, ws, map[int64]<-chan struct{}{2: releaseManual, 3: releaseGap})
	// Before the stream's Close: a held fetch would keep it waiting.
	t.Cleanup(func() { openManual(); openGap() })
	if err := m.stream.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	ws.AwaitSubscribed(t, recoveryChannel)
	refreshed := make(chan error, 1)
	go func() { refreshed <- m.stream.RefreshSnapshot(context.Background()) }()
	hardening.WaitUntil(t, func() bool { return m.fetches.Load() == 2 }, 10*time.Second)

	ws.DropConnection(recoveryChannel)
	ws.AwaitSubscribed(t, recoveryChannel)
	hardening.WaitUntil(t, func() bool { return m.reconnects.Load() == 1 }, 10*time.Second)
	ws.Publish(recoveryChannel, []byte("x"))
	hardening.WaitUntil(t, func() bool { return m.reads.Load() == 1 }, 10*time.Second)
	openManual()
	// The manual refresh's snapshot is discarded: it waits for the gap's.
	hardening.WaitUntil(t, func() bool { return m.fetches.Load() == 3 }, 10*time.Second)
	time.Sleep(200 * time.Millisecond)
	select {
	case err := <-refreshed:
		t.Fatalf("RefreshSnapshot returned %v before the gap's snapshot", err)
	default:
	}
	openGap()

	select {
	case err := <-refreshed:
		if err != nil {
			t.Fatalf("RefreshSnapshot returned %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("RefreshSnapshot did not return")
	}
	if !m.stream.IsReady() || m.stream.Err() != nil {
		t.Fatalf("ready %v, Err() = %v after RefreshSnapshot", m.stream.IsReady(), m.stream.Err())
	}
	m.mu.Lock()
	applied := slices.Clone(m.applied)
	m.mu.Unlock()
	if len(applied) < 3 || !slices.Equal(applied[:3], []string{"snapshot 1", "snapshot 3", "x"}) {
		t.Fatalf("applied %q, want snapshot 1, snapshot 3, x", applied)
	}
}

// A RefreshSnapshot waiting for a gap's snapshot returns the failure that
// stops the stream meanwhile, not nil: nil means a snapshot is applied, or
// the stream was closed.
func TestL2ManagedRefreshSnapshotWaitingReturnsTheFailureThatStopsTheStream(t *testing.T) {
	ws := hardening.SpawnCentrifugoHistory()
	t.Cleanup(ws.Close)
	ws.KeepHistory(recoveryChannel, "e1", hardening.Recovery{Expired: true})
	releaseManual := make(chan struct{})
	releaseGap := make(chan struct{})
	var manualOnce, gapOnce sync.Once
	openManual := func() { manualOnce.Do(func() { close(releaseManual) }) }
	openGap := func() { gapOnce.Do(func() { close(releaseGap) }) }
	m := newManaged(t, ws, map[int64]<-chan struct{}{2: releaseManual, 3: releaseGap})
	// Before the stream's Close: a held fetch would keep it waiting.
	t.Cleanup(func() { openManual(); openGap() })
	if err := m.stream.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	ws.AwaitSubscribed(t, recoveryChannel)
	refreshed := make(chan error, 1)
	go func() { refreshed <- m.stream.RefreshSnapshot(context.Background()) }()
	hardening.WaitUntil(t, func() bool { return m.fetches.Load() == 2 }, 10*time.Second)
	ws.DropConnection(recoveryChannel)
	ws.AwaitSubscribed(t, recoveryChannel)
	hardening.WaitUntil(t, func() bool { return m.reconnects.Load() == 1 }, 10*time.Second)
	openManual()
	// RefreshSnapshot now waits for the gap's refresh, whose fetch is held.
	hardening.WaitUntil(t, func() bool { return m.fetches.Load() == 3 }, 10*time.Second)

	// More publications than MaxBuffered (8) while not ready: an overflow.
	for i := range 9 {
		ws.Publish(recoveryChannel, []byte(fmt.Sprintf("p%d", i)))
	}

	var err error
	select {
	case err = <-refreshed:
	case <-time.After(10 * time.Second):
		t.Fatal("RefreshSnapshot did not return")
	}
	var overflow *sdkerrors.QueueOverflowError
	if !errors.As(err, &overflow) {
		t.Fatalf("RefreshSnapshot returned %v, want the overflow that stopped the stream", err)
	}
	if m.stream.Err() != err {
		t.Fatalf("Err() = %v, want the error RefreshSnapshot returned: %v", m.stream.Err(), err)
	}
}

// A RefreshSnapshot waiting for a gap's snapshot returns nil when the stream
// is closed meanwhile.
func TestL2ManagedRefreshSnapshotWaitingReturnsNilWhenClosed(t *testing.T) {
	ws := hardening.SpawnCentrifugoHistory()
	t.Cleanup(ws.Close)
	ws.KeepHistory(recoveryChannel, "e1", hardening.Recovery{Expired: true})
	releaseManual := make(chan struct{})
	releaseGap := make(chan struct{})
	var manualOnce, gapOnce sync.Once
	openManual := func() { manualOnce.Do(func() { close(releaseManual) }) }
	openGap := func() { gapOnce.Do(func() { close(releaseGap) }) }
	m := newManaged(t, ws, map[int64]<-chan struct{}{2: releaseManual, 3: releaseGap})
	t.Cleanup(func() { openManual(); openGap() })
	if err := m.stream.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	ws.AwaitSubscribed(t, recoveryChannel)
	refreshed := make(chan error, 1)
	go func() { refreshed <- m.stream.RefreshSnapshot(context.Background()) }()
	hardening.WaitUntil(t, func() bool { return m.fetches.Load() == 2 }, 10*time.Second)
	ws.DropConnection(recoveryChannel)
	ws.AwaitSubscribed(t, recoveryChannel)
	hardening.WaitUntil(t, func() bool { return m.reconnects.Load() == 1 }, 10*time.Second)
	openManual()
	hardening.WaitUntil(t, func() bool { return m.fetches.Load() == 3 }, 10*time.Second)

	m.stream.Stop()

	select {
	case err := <-refreshed:
		if err != nil {
			t.Fatalf("RefreshSnapshot returned %v after a close", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("RefreshSnapshot did not return")
	}
}

// Temporary Centrifugo errors on a reconnect are retried, as Centrifugo's
// clients do, and the resume recovers.
func TestL2TemporarySubscribeErrorsOnReconnectAreRetried(t *testing.T) {
	ws := hardening.SpawnCentrifugoHistory()
	t.Cleanup(ws.Close)
	ws.KeepHistory(recoveryChannel, "e1", hardening.Recovery{})
	sub := subscribeRecovering(t, ws)

	ws.Publish(recoveryChannel, []byte("p1"))
	var replies atomic.Int64
	ws.RefuseSubscribes(func(string) (hardening.Refusal, bool) {
		return hardening.Refusal{Code: 103, Temporary: true}, replies.Add(1) <= 3
	})
	ws.DropConnection(recoveryChannel)
	ws.Publish(recoveryChannel, []byte("p2"))
	expectEvents(t, sub, "p1", "disconnected", "p2", "recovered")
	if got := replies.Load(); got != 4 {
		t.Fatalf("subscribes after the drop = %d, want three refused and one answered", got)
	}
	if err := sub.Err(); err != nil {
		t.Fatalf("Err() = %v", err)
	}
}

// subscribeBatched subscribes on a queue of maxQueue items, three items per
// publication: a batched channel.
func subscribeBatched(t *testing.T, ws *hardening.CentrifugoHistory, maxQueue int) *realtime.Subscription[realtime.Event[[]byte]] {
	t.Helper()
	rt := realtime.NewClient(ws.WSURL(), "", nil, &http.Client{Timeout: 5 * time.Second}, maxQueue)
	t.Cleanup(rt.Close)
	sub, err := realtime.SubscribeProtoBatch(context.Background(), rt, recoveryChannel, func(b []byte) ([][]byte, error) {
		return [][]byte{b, b, b}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(sub.Close)
	ws.AwaitSubscribed(t, recoveryChannel)
	return sub
}

// awaitResumeMeasured waits, reading nothing, until the subscription queued an
// item after the drop marker. It measures its free space after a resubscribe
// before it queues anything, so that measurement saw just the marker.
func awaitResumeMeasured(t *testing.T, sub *realtime.Subscription[realtime.Event[[]byte]]) {
	t.Helper()
	hardening.WaitUntil(t, func() bool { return len(sub.Messages()) >= 2 }, 10*time.Second)
}

// A recovered set whose items, with the resume marker, need one slot more
// than the subscription's free queue space is not delivered: the resume is a
// gap, not an overflow that ends the stream.
func TestL2RecoveredSetLargerThanTheQueueIsAGap(t *testing.T) {
	ws := hardening.SpawnCentrifugoHistory()
	t.Cleanup(ws.Close)
	ws.KeepHistory(recoveryChannel, "e1", hardening.Recovery{})
	sub := subscribeBatched(t, ws, 7)

	ws.Publish(recoveryChannel, []byte("p1"))
	expectEvents(t, sub, "p1", "p1", "p1")
	ws.DropConnection(recoveryChannel)
	ws.Publish(recoveryChannel, []byte("p2"))
	ws.Publish(recoveryChannel, []byte("p3"))
	awaitResumeMeasured(t, sub)
	// The unread drop marker leaves six slots: six recovered items and the
	// resume marker do not fit.
	expectEvents(t, sub, "disconnected", "gap")
	ws.Publish(recoveryChannel, []byte("p4"))
	expectEvents(t, sub, "p4", "p4", "p4")
	if err := sub.Err(); err != nil {
		t.Fatalf("Err() = %v", err)
	}
}

// A recovered set that, with its resume marker, exactly fills the free queue
// space is delivered.
func TestL2RecoveredSetThatExactlyFitsTheQueueIsDelivered(t *testing.T) {
	ws := hardening.SpawnCentrifugoHistory()
	t.Cleanup(ws.Close)
	ws.KeepHistory(recoveryChannel, "e1", hardening.Recovery{})
	sub := subscribeBatched(t, ws, 8)

	ws.Publish(recoveryChannel, []byte("p1"))
	expectEvents(t, sub, "p1", "p1", "p1")
	ws.DropConnection(recoveryChannel)
	ws.Publish(recoveryChannel, []byte("p2"))
	ws.Publish(recoveryChannel, []byte("p3"))
	awaitResumeMeasured(t, sub)
	// Seven slots: six recovered items and the resume marker fill them.
	expectEvents(t, sub, "disconnected", "p2", "p2", "p2", "p3", "p3", "p3", "recovered")
}
