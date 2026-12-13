package realtime

import (
	"errors"
	"fmt"
	"runtime"
	"sync/atomic"
	"testing"
	"time"

	sdkerrors "github.com/Fabric-Labs/polyester-sdk-go/errors"
	orderv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/orders/v1"
)

// A terminal close: the SetOnError callback has returned by the time Close
// does, and does not start after it. One processor makes a callback the stream
// started on a goroutine of its own run after the test's own steps.
func TestPrivateOrdersTerminalErrorCallbackEndsBeforeCloseReturns(t *testing.T) {
	defer runtime.GOMAXPROCS(runtime.GOMAXPROCS(1))
	f := newFakePrivateServer(t)
	c := newTestOrderClient(t, f, testTiming())
	sub, ws := connectOrders(t, f, c)

	var closed, sawClosed atomic.Bool
	var started, returned atomic.Int32
	sub.SetOnError(func(error) {
		started.Add(1)
		time.Sleep(10 * time.Millisecond)
		if closed.Load() {
			sawClosed.Store(true)
		}
		returned.Add(1)
	})

	ws.closeWith(4403)
	<-sub.Done()
	sub.Close()
	closed.Store(true)
	if got := returned.Load(); got != 1 {
		t.Fatalf("callbacks returned before Close did: %d, want 1", got)
	}
	time.Sleep(50 * time.Millisecond)
	if sawClosed.Load() || started.Load() != 1 {
		t.Fatalf("a callback ran after Close returned (started %d)", started.Load())
	}
}

// A non-terminal error: Close made on another goroutine while the callback
// runs waits for it.
func TestPrivateOrdersCloseWaitsForARunningErrorCallback(t *testing.T) {
	f := newFakePrivateServer(t)
	c := newTestOrderClient(t, f, testTiming())
	sub, ws := connectOrders(t, f, c)
	seq := ws.snapshot(t, "s1", 1, "c1", testOrder(1, 1))
	expectEvent[OrderSnapshot](t, sub)

	entered := make(chan struct{})
	release := make(chan struct{})
	var returned atomic.Bool
	sub.SetOnError(func(error) {
		close(entered)
		<-release
		returned.Store(true)
	})
	corrupt := testOrder(1, 2)
	corrupt.OrigQtyScaled = -1
	ws.send(t, "s1", seq+1, unitFrame("c2", []*orderv1.Order{corrupt}, nil))
	waitFor(t, entered, "error callback")

	closeDone := make(chan struct{})
	go func() {
		sub.Close()
		close(closeDone)
	}()
	select {
	case <-closeDone:
		t.Fatal("Close returned while the error callback was running")
	case <-time.After(50 * time.Millisecond):
	}
	close(release)
	waitFor(t, closeDone, "Close")
	if !returned.Load() {
		t.Fatal("Close returned before the error callback did")
	}
}

// Close called from inside the error callback signals shutdown and returns,
// for a terminal and a non-terminal error alike.
func TestPrivateOrdersCloseFromTheErrorCallbackDoesNotDeadlock(t *testing.T) {
	for _, terminal := range []bool{true, false} {
		t.Run(fmt.Sprintf("terminal=%v", terminal), func(t *testing.T) {
			f := newFakePrivateServer(t)
			c := newTestOrderClient(t, f, testTiming())
			sub, ws := connectOrders(t, f, c)
			seq := ws.snapshot(t, "s1", 1, "c1", testOrder(1, 1))
			expectEvent[OrderSnapshot](t, sub)

			returned := make(chan struct{})
			var once atomic.Bool
			sub.SetOnError(func(error) {
				if once.CompareAndSwap(false, true) {
					sub.Close()
					close(returned)
				}
			})
			if terminal {
				ws.closeWith(4403)
			} else {
				corrupt := testOrder(1, 2)
				corrupt.OrigQtyScaled = -1
				ws.send(t, "s1", seq+1, unitFrame("c2", []*orderv1.Order{corrupt}, nil))
			}
			waitFor(t, returned, "Close from the error callback")
			waitFor(t, sub.Done(), "Done")
			sub.Close()
			waitNoPrivateStreamGoroutines(t)
		})
	}
}

// A queue overflow: the callback sees the subscription failed, and has
// returned by the time Done closes.
func TestPrivateOrdersOverflowErrorCallbackEndsBeforeDone(t *testing.T) {
	f := newFakePrivateServer(t)
	c := NewClient("ws://127.0.0.1:1", f.srv.URL, testCreds(t), nil, 2)
	c.privateTiming = testTiming()
	t.Cleanup(c.Close)
	sub := subscribeOrders(t, c, testAccount)

	var sawErr, returned atomic.Bool
	sub.SetOnError(func(err error) {
		time.Sleep(10 * time.Millisecond)
		var overflow *sdkerrors.QueueOverflowError
		sawErr.Store(errors.As(err, &overflow) && errors.As(sub.Err(), &overflow))
		returned.Store(true)
	})
	ws := f.accept(t)
	ws.expectAuth(t)
	ws.confirm(t, "s1", ws.expectSubscribe(t))
	for seq := uint64(1); seq <= 2; seq++ {
		ws.send(t, "s1", seq, unitFrame(fmt.Sprint("c", seq), nil, nil))
	}
	waitFor(t, sub.Done(), "Done")
	if !returned.Load() {
		t.Fatal("Done closed before the error callback returned")
	}
	if !sawErr.Load() {
		t.Fatal("the error callback did not see the QueueOverflowError on Err")
	}
}

func waitFor(t *testing.T, ch <-chan struct{}, what string) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(testWait):
		t.Fatalf("%s did not happen", what)
	}
}

// A terminal close reaches every account's callback at once; each closing the
// whole client from its callback must not wait on the other.
func TestPrivateOrdersClientCloseFromEveryErrorCallbackDoesNotDeadlock(t *testing.T) {
	const otherAccount uint64 = 43
	f := newFakePrivateServer(t)
	c := newTestOrderClient(t, f, testTiming())
	first, ws := connectOrders(t, f, c)
	second := subscribeOrders(t, c, otherAccount)
	ws.confirm(t, "s2", ws.expectSubscribe(t))
	expectEvent[OrderStreamConnected](t, second)

	var returned atomic.Int32
	for _, sub := range []*Subscription[OrderStreamEvent]{first, second} {
		sub.SetOnError(func(error) {
			c.Close()
			returned.Add(1)
		})
	}
	ws.closeWith(4403)
	waitFor(t, first.Done(), "first Done")
	waitFor(t, second.Done(), "second Done")
	if got := returned.Load(); got != 2 {
		t.Fatalf("callbacks returned: %d, want 2", got)
	}
	waitNoPrivateStreamGoroutines(t)
}

// A terminal error whose event overflows the queue: the overflow fails the
// consumer and starts its callback, and the terminal error's callback starts
// after. Done must not close in between, with one callback returned and the
// other not yet started. The hook holds the stream between the two until Done
// closes or 200 ms pass.
func TestPrivateOrdersOverflowDuringReportCountsBothCallbacksBeforeDone(t *testing.T) {
	var held atomic.Pointer[Subscription[OrderStreamEvent]]
	testHookReportOffered = func() {
		select {
		case <-held.Load().Done():
		case <-time.After(200 * time.Millisecond):
		}
	}
	t.Cleanup(func() { testHookReportOffered = nil })
	f := newFakePrivateServer(t)
	c := NewClient("ws://127.0.0.1:1", f.srv.URL, testCreds(t), nil, 2)
	c.privateTiming = testTiming()
	t.Cleanup(c.Close)
	sub := subscribeOrders(t, c, testAccount)
	held.Store(sub)

	var started, afterDone atomic.Int32
	var closed, sawClosed atomic.Bool
	sub.SetOnError(func(err error) {
		select {
		case <-sub.Done():
			afterDone.Add(1)
		default:
		}
		started.Add(1)
		if !errors.As(err, new(*sdkerrors.QueueOverflowError)) {
			time.Sleep(20 * time.Millisecond)
		}
		if closed.Load() {
			sawClosed.Store(true)
		}
	})
	ws := f.accept(t)
	ws.expectAuth(t)
	ws.confirm(t, "s1", ws.expectSubscribe(t))
	// Connected and this unit fill the queue of 2, left unread.
	ws.send(t, "s1", 1, unitFrame("c1", nil, nil))
	ws.closeWith(4403)
	waitFor(t, sub.Done(), "Done")
	sub.Close()
	closed.Store(true)
	if got := started.Load(); got != 2 {
		t.Fatalf("callbacks started before Done closed: %d, want 2 (overflow and 4403)", got)
	}
	time.Sleep(50 * time.Millisecond)
	if afterDone.Load() != 0 || sawClosed.Load() || started.Load() != 2 {
		t.Fatalf("a callback ran after Done or Close (after Done %d, started %d)", afterDone.Load(), started.Load())
	}
}
