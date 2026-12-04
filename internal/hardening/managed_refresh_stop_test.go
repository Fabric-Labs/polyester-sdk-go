package hardening_test

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	sdkerrors "github.com/Fabric-Labs/polyester-sdk-go/errors"
	"github.com/Fabric-Labs/polyester-sdk-go/internal/hardening"
	"github.com/Fabric-Labs/polyester-sdk-go/realtime"
)

// What RefreshSnapshot and Start return when the stream stops while they
// refresh or wait for a gap's snapshot: the caller's cancellation first, then
// ErrClientClosed, then the failure that stopped the stream; nil only after
// a Close of the stream itself.

// held holds the snapshot fetches numbered in it until opened.
type held struct {
	holds map[int64]<-chan struct{}
	opens map[int64]func()
}

func holdFetches(ns ...int64) *held {
	h := &held{holds: map[int64]<-chan struct{}{}, opens: map[int64]func(){}}
	for _, n := range ns {
		ch := make(chan struct{})
		var once sync.Once
		h.holds[n] = ch
		h.opens[n] = func() { once.Do(func() { close(ch) }) }
	}
	return h
}

func (h *held) open(n int64) { h.opens[n]() }

func (h *held) openAll() {
	for _, open := range h.opens {
		open()
	}
}

// startedManaged returns a managed stream, not started, on a channel whose
// history expired, so every resume is a gap. Its held fetches open on
// cleanup, before the stream's Close waits on them.
func startedManaged(t *testing.T, h *held) (*hardening.CentrifugoHistory, *managedRecording) {
	t.Helper()
	ws := hardening.SpawnCentrifugoHistory()
	t.Cleanup(ws.Close)
	ws.KeepHistory(recoveryChannel, "e1", hardening.Recovery{Expired: true})
	m := newManaged(t, ws, h.holds)
	t.Cleanup(h.openAll)
	return ws, m
}

func gap(t *testing.T, ws *hardening.CentrifugoHistory, m *managedRecording, reconnects int64) {
	t.Helper()
	ws.DropConnection(recoveryChannel)
	ws.AwaitSubscribed(t, recoveryChannel)
	hardening.WaitUntil(t, func() bool { return m.reconnects.Load() == reconnects }, 10*time.Second)
}

func awaitResult(t *testing.T, results <-chan error, what string) error {
	t.Helper()
	select {
	case err := <-results:
		return err
	case <-time.After(10 * time.Second):
		t.Fatalf("%s did not return", what)
		return nil
	}
}

// A gap whose refresh fails both attempts fails the stream closed, before
// any queued refresh can apply: RefreshSnapshot waiting for it returns that
// failure.
func TestManagedRefreshSnapshotReturnsTheFailureOfAGapRefreshItWaitsFor(t *testing.T) {
	h := holdFetches(2)
	ws, m := startedManaged(t, h)
	if err := m.stream.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	ws.AwaitSubscribed(t, recoveryChannel)
	m.failFrom.Store(3)
	refreshed := make(chan error, 1)
	go func() { refreshed <- m.stream.RefreshSnapshot(context.Background()) }()
	hardening.WaitUntil(t, func() bool { return m.fetches.Load() == 2 }, 10*time.Second)
	gap(t, ws, m, 1)
	h.open(2)

	err := awaitResult(t, refreshed, "RefreshSnapshot")
	if err == nil {
		t.Fatal("RefreshSnapshot returned nil on a failed stream")
	}
	if !m.stream.IsDisposed() {
		t.Fatalf("the failed gap refresh left the stream running; RefreshSnapshot returned %v", err)
	}
	if m.stream.Err() != err {
		t.Fatalf("Err() = %v, want the failure RefreshSnapshot returned: %v", m.stream.Err(), err)
	}
}

func TestManagedStartReturnsTheFailureOfAGapRefreshItWaitsFor(t *testing.T) {
	h := holdFetches(1)
	ws, m := startedManaged(t, h)
	m.failFrom.Store(2)
	started := make(chan error, 1)
	go func() { started <- m.stream.Start(context.Background()) }()
	ws.AwaitSubscribed(t, recoveryChannel)
	hardening.WaitUntil(t, func() bool { return m.fetches.Load() == 1 }, 10*time.Second)
	gap(t, ws, m, 1)
	h.open(1)

	err := awaitResult(t, started, "Start")
	if err == nil {
		t.Fatal("Start returned nil on a failed stream")
	}
	if err.Error() != "snapshot unavailable" {
		t.Fatalf("Start returned %v, want the gap refresh's failure", err)
	}
	if !m.stream.IsDisposed() {
		t.Fatal("Start returned with the stream running")
	}
}

// On a stream a failure stopped, a caller's cancelled ctx is what
// RefreshSnapshot returns, every time.
func TestManagedRefreshSnapshotPrefersTheCallersCancellationToTheFailure(t *testing.T) {
	ws, m := startedManaged(t, holdFetches())
	if err := m.stream.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	ws.AwaitSubscribed(t, recoveryChannel)
	// A requested refresh failing both attempts fails the stream closed.
	m.failFrom.Store(2)
	m.stream.RequestSnapshotRefresh(context.Background())
	hardening.WaitUntil(t, m.stream.IsDisposed, 10*time.Second)
	if m.stream.Err() == nil {
		t.Fatal("the stream stopped with no failure")
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	for i := range 500 {
		if err := m.stream.RefreshSnapshot(ctx); !errors.Is(err, context.Canceled) {
			t.Fatalf("call %d: RefreshSnapshot returned %v, want the caller's cancellation", i, err)
		}
	}
}

// Client.Close while RefreshSnapshot waits returns ErrClientClosed, as Start
// does.
func TestManagedRefreshSnapshotWaitingReturnsErrClientClosedWhenTheClientCloses(t *testing.T) {
	h := holdFetches(2, 3)
	ws, m := startedManaged(t, h)
	if err := m.stream.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	ws.AwaitSubscribed(t, recoveryChannel)
	refreshed := make(chan error, 1)
	go func() { refreshed <- m.stream.RefreshSnapshot(context.Background()) }()
	hardening.WaitUntil(t, func() bool { return m.fetches.Load() == 2 }, 10*time.Second)
	gap(t, ws, m, 1)
	h.open(2)
	hardening.WaitUntil(t, func() bool { return m.fetches.Load() == 3 }, 10*time.Second)

	// Close waits for the stream, whose gap refresh holds a fetch.
	go m.rt.Close()

	if err := awaitResult(t, refreshed, "RefreshSnapshot"); !errors.Is(err, realtime.ErrClientClosed) {
		t.Fatalf("RefreshSnapshot returned %v, want ErrClientClosed", err)
	}
}

// A failure that stops the stream during RefreshSnapshot's own fetch is what
// it returns.
func TestManagedRefreshSnapshotReturnsTheFailureDuringItsOwnFetch(t *testing.T) {
	h := holdFetches(2)
	ws, m := startedManaged(t, h)
	if err := m.stream.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	ws.AwaitSubscribed(t, recoveryChannel)
	refreshed := make(chan error, 1)
	go func() { refreshed <- m.stream.RefreshSnapshot(context.Background()) }()
	hardening.WaitUntil(t, func() bool { return m.fetches.Load() == 2 }, 10*time.Second)
	// More publications than MaxBuffered (8) while it refreshes: an overflow.
	for i := range 9 {
		ws.Publish(recoveryChannel, []byte(fmt.Sprintf("p%d", i)))
	}
	hardening.WaitUntil(t, m.stream.IsDisposed, 10*time.Second)
	h.open(2)

	err := awaitResult(t, refreshed, "RefreshSnapshot")
	var overflow *sdkerrors.QueueOverflowError
	if !errors.As(err, &overflow) {
		t.Fatalf("RefreshSnapshot returned %v, want the overflow", err)
	}
}

// Start whose stream is closed while it waits for a gap's snapshot reports
// the close, as it always has, and not the cancellation of its own run.
func TestManagedStartClosedWhileWaitingForAGapsSnapshotReportsTheClose(t *testing.T) {
	h := holdFetches(1, 2)
	ws, m := startedManaged(t, h)
	started := make(chan error, 1)
	go func() { started <- m.stream.Start(context.Background()) }()
	ws.AwaitSubscribed(t, recoveryChannel)
	hardening.WaitUntil(t, func() bool { return m.fetches.Load() == 1 }, 10*time.Second)
	gap(t, ws, m, 1)
	h.open(1)
	// Start's snapshot is discarded: it waits for the gap's, whose fetch is
	// held.
	hardening.WaitUntil(t, func() bool { return m.fetches.Load() == 2 }, 10*time.Second)

	go m.stream.Close()
	time.Sleep(300 * time.Millisecond)
	h.open(2)

	err := awaitResult(t, started, "Start")
	var closed *sdkerrors.RealtimeError
	if !errors.As(err, &closed) || errors.Is(err, context.Canceled) {
		t.Fatalf("Start returned %v, want the close (snapshot-then-stream closed during start)", err)
	}
}
