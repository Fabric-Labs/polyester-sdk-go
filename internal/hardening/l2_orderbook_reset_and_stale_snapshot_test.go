package hardening_test

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Fabric-Labs/polyester-sdk-go/models"
	"github.com/Fabric-Labs/polyester-sdk-go/orderbook"
	"github.com/Fabric-Labs/polyester-sdk-go/services"
)

// A live reset replaces the managed book whatever its sequence, and a
// reconnect snapshot older than the book, of an older epoch or behind it in
// the same one, is never published.

type bookSeen struct {
	seq       string
	available bool
	qty       int64
}

func seenOf(view models.OrderbookData) bookSeen {
	seen := bookSeen{seq: view.BookSeq, available: view.Available}
	if len(view.Bids) > 0 {
		seen.qty = view.Bids[0].Qty.Scaled()
	}
	return seen
}

func expectView(t *testing.T, sub *orderbook.Subscription, what string, want bookSeen) {
	t.Helper()
	if got := seenOf(nextTierView(t, sub, what)); got != want {
		t.Fatalf("%s: got %+v, want %+v", what, got, want)
	}
}

// openEpochBook opens a book at epoch 7, sequence 100, its best bid 100, then
// moves it to 101 with 101.
func openEpochBook(t *testing.T) (*orderbook.Subscription, *tierMarket, func() int64) {
	t.Helper()
	return openEpochBookWith(t, services.CreateSubscriptionOptions{})
}

func openEpochBookWith(t *testing.T, opts services.CreateSubscriptionOptions) (*orderbook.Subscription, *tierMarket, func() int64) {
	t.Helper()
	service, market := newTierService(t, 600)
	market.update(func(m *tierMarket) { m.epoch, m.seq, m.bids[tierBestBid] = 7, 100, 100 })
	onGap, gaps := gapCounter()
	opts.Depth, opts.OnSequenceGap = 10, onGap
	sub := tierBook(t, service, opts)
	if got := market.nextSubscribed(t); got != tierChannel(20) {
		t.Fatalf("subscribed %q", got)
	}
	expectView(t, sub, "first view", bookSeen{"100", true, 100})
	market.send(t, 20, tierDelta{start: 100, end: 101, bids: map[int64]int64{tierBestBid: 101}})
	expectView(t, sub, "view of 101", bookSeen{"101", true, 101})
	return sub, market, gaps
}

// restart closes the socket as a server restart does (1012); the resubscribe
// recovers nothing, so the book reads a snapshot again.
func restart(t *testing.T, market *tierMarket) {
	t.Helper()
	market.mu.Lock()
	conns := market.conns[tierChannel(20)]
	delete(market.conns, tierChannel(20))
	market.mu.Unlock()
	for _, conn := range conns {
		conn.mu.Lock()
		_ = conn.conn.WriteClose(1012, "service restart", time.Now().Add(time.Second))
		conn.mu.Unlock()
		_ = conn.conn.Close()
	}
	select {
	case got := <-market.subscribed:
		if got != tierChannel(20) {
			t.Fatalf("resubscribed %q", got)
		}
	case <-time.After(15 * time.Second):
		t.Fatal("no resubscribe after the restart")
	}
}

// refreshSignal reports each snapshot refresh the book completes. A
// reconnect's refresh can publish its snapshot, with the deltas buffered
// behind it, before it completes, so a view does not say Err() is cleared
// yet. The refresh clears Err() just before OnSnapshotRefresh runs.
type refreshSignal chan struct{}

func newRefreshSignal() refreshSignal { return make(refreshSignal, 16) }

func (r refreshSignal) onRefresh() { r <- struct{}{} }

func (r refreshSignal) wait(t *testing.T, what string) {
	t.Helper()
	select {
	case <-r:
	case <-time.After(tierWait):
		t.Fatalf("%s did not complete within %s", what, tierWait)
	}
}

// openRefreshedEpochBook is openEpochBook, once its first snapshot refresh has
// completed; refreshed reports each later one.
func openRefreshedEpochBook(t *testing.T) (sub *orderbook.Subscription, market *tierMarket, gaps func() int64, refreshed refreshSignal) {
	t.Helper()
	refreshed = newRefreshSignal()
	sub, market, gaps = openEpochBookWith(t, services.CreateSubscriptionOptions{OnSnapshotRefresh: refreshed.onRefresh})
	refreshed.wait(t, "the first snapshot refresh")
	return sub, market, gaps, refreshed
}

func TestManagedBookLiveResetWhoseSequenceRestartsReplacesTheBook(t *testing.T) {
	sub, market, gaps := openEpochBook(t)
	market.send(t, 20, tierDelta{start: 0, end: 1, reset: true, bids: map[int64]int64{tierBestBid: 1}})
	expectView(t, sub, "view of the reset", bookSeen{"1", true, 1})
	market.send(t, 20, tierDelta{start: 1, end: 2, bids: map[int64]int64{tierBestBid: 2}})
	expectView(t, sub, "view after the reset", bookSeen{"2", true, 2})
	if gaps() != 0 {
		t.Fatalf("gaps = %d", gaps())
	}
}

func TestManagedBookLiveResetWhoseSequenceRestartsEndsAGap(t *testing.T) {
	sub, market, gaps := openEpochBook(t)
	market.send(t, 20, tierDelta{start: 105, end: 106, bids: map[int64]int64{tierBestBid: 106}})
	expectView(t, sub, "view of the gap", bookSeen{"101", false, 101})
	market.send(t, 20, tierDelta{start: 0, end: 1, reset: true, bids: map[int64]int64{tierBestBid: 1}})
	expectView(t, sub, "view of the reset", bookSeen{"1", true, 1})
	market.send(t, 20, tierDelta{start: 1, end: 2, bids: map[int64]int64{tierBestBid: 2}})
	expectView(t, sub, "view after the reset", bookSeen{"2", true, 2})
	if gaps() != 1 {
		t.Fatalf("gaps = %d", gaps())
	}
}

func TestManagedBookLiveResetAtTheBookSequenceReplacesTheBook(t *testing.T) {
	sub, market, _ := openEpochBook(t)
	market.send(t, 20, tierDelta{start: 101, end: 101, reset: true, bids: map[int64]int64{tierBestBid: 7}})
	expectView(t, sub, "view of the reset", bookSeen{"101", true, 7})
}

func TestManagedBookTwoLiveResetsInARowEachReplaceTheBook(t *testing.T) {
	sub, market, gaps := openEpochBook(t)
	market.send(t, 20, tierDelta{start: 0, end: 1, reset: true, bids: map[int64]int64{tierBestBid: 1}})
	expectView(t, sub, "view of the first reset", bookSeen{"1", true, 1})
	market.send(t, 20, tierDelta{start: 0, end: 1, reset: true, bids: map[int64]int64{tierBestBid: 3}})
	expectView(t, sub, "view of the second reset", bookSeen{"1", true, 3})
	market.send(t, 20, tierDelta{start: 1, end: 2, bids: map[int64]int64{tierBestBid: 2}})
	expectView(t, sub, "view after the resets", bookSeen{"2", true, 2})
	if gaps() != 0 {
		t.Fatalf("gaps = %d", gaps())
	}
}

// resetsDuringRefresh refreshes the book from a snapshot at 101, as it is,
// while the given deltas arrive: they are buffered behind it.
func resetsDuringRefresh(t *testing.T, sub *orderbook.Subscription, market *tierMarket, deltas ...tierDelta) {
	t.Helper()
	market.update(func(m *tierMarket) {
		m.seq, m.bids[tierBestBid] = 101, 101
		m.beforeSnapshot = func() {
			for _, delta := range deltas {
				market.send(t, 20, delta)
			}
			// Held back until the deltas reached the client.
			time.Sleep(300 * time.Millisecond)
		}
	})
	if err := sub.RefreshSnapshot(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestManagedBookBufferedResetAfterOnePastTheSnapshotReplacesTheBook(t *testing.T) {
	sub, market, gaps := openEpochBook(t)
	resetsDuringRefresh(t, sub, market,
		tierDelta{start: 0, end: 150, reset: true, bids: map[int64]int64{tierBestBid: 150}},
		tierDelta{start: 0, end: 150, reset: true, bids: map[int64]int64{tierBestBid: 7}},
	)
	expectView(t, sub, "view after the refresh", bookSeen{"150", true, 7})
	market.send(t, 20, tierDelta{start: 150, end: 151, bids: map[int64]int64{tierBestBid: 8}})
	expectView(t, sub, "view of 151", bookSeen{"151", true, 8})
	if gaps() != 0 {
		t.Fatalf("gaps = %d", gaps())
	}
}

func TestManagedBookBufferedResetRestartingLowerAfterOnePastTheSnapshotApplies(t *testing.T) {
	sub, market, gaps := openEpochBook(t)
	resetsDuringRefresh(t, sub, market,
		tierDelta{start: 0, end: 150, reset: true, bids: map[int64]int64{tierBestBid: 150}},
		tierDelta{start: 0, end: 1, reset: true, bids: map[int64]int64{tierBestBid: 1}},
		tierDelta{start: 1, end: 2, bids: map[int64]int64{tierBestBid: 2}},
	)
	expectView(t, sub, "view after the refresh", bookSeen{"2", true, 2})
	if gaps() != 0 {
		t.Fatalf("gaps = %d", gaps())
	}
}

func TestManagedBookControlBufferedStaleResetBeforeAnyAppliedDeltaIsDropped(t *testing.T) {
	sub, market, gaps := openEpochBook(t)
	resetsDuringRefresh(t, sub, market,
		tierDelta{start: 100, end: 101, bids: map[int64]int64{tierBestBid: 9}},
		tierDelta{start: 0, end: 50, reset: true, bids: map[int64]int64{tierBestBid: 50}},
	)
	expectView(t, sub, "view after the refresh", bookSeen{"101", true, 101})
	if gaps() != 0 {
		t.Fatalf("gaps = %d", gaps())
	}
}

func TestManagedBookBufferedResetAtOrBelowTheSnapshotIsDropped(t *testing.T) {
	for _, end := range []uint64{50, 101} {
		sub, market, gaps := openEpochBook(t)
		resetsDuringRefresh(t, sub, market,
			tierDelta{start: 0, end: end, reset: true, bids: map[int64]int64{tierBestBid: 9}},
		)
		expectView(t, sub, "view after the refresh", bookSeen{"101", true, 101})
		if gaps() != 0 {
			t.Fatalf("reset ending at %d: gaps = %d", end, gaps())
		}
	}
}

// OnEvent runs while the refreshed snapshot is applied: a publication that
// arrives meanwhile is drained behind it, before the stream is ready again.
func TestManagedBookDrainedResetAtOrBelowTheSnapshotIsDropped(t *testing.T) {
	for _, end := range []uint64{50, 101} {
		var during atomic.Pointer[func()]
		sub, market, gaps := openEpochBookWith(t, services.CreateSubscriptionOptions{
			OnEvent: func(models.OrderbookData) {
				if hook := during.Swap(nil); hook != nil {
					(*hook)()
				}
			},
		})
		market.update(func(m *tierMarket) { m.seq, m.bids[tierBestBid] = 101, 101 })
		hook := func() {
			market.send(t, 20, tierDelta{start: 0, end: end, reset: true, bids: map[int64]int64{tierBestBid: 9}})
			// Held until the reset reached the client, which drains it.
			time.Sleep(300 * time.Millisecond)
		}
		during.Store(&hook)
		if err := sub.RefreshSnapshot(context.Background()); err != nil {
			t.Fatal(err)
		}
		market.send(t, 20, tierDelta{start: 101, end: 102, bids: map[int64]int64{tierBestBid: 102}})
		// Already-held updates may repeat the view; none shows the reset.
		for {
			view := seenOf(nextTierView(t, sub, "view after the refresh"))
			if view == (bookSeen{"102", true, 102}) {
				break
			}
			if view != (bookSeen{"101", true, 101}) {
				t.Fatalf("reset ending at %d: view %+v", end, view)
			}
		}
		if gaps() != 0 {
			t.Fatalf("reset ending at %d: gaps = %d", end, gaps())
		}
	}
}

func TestManagedBookControlLiveResetToAHigherSequenceReplacesTheBook(t *testing.T) {
	sub, market, gaps := openEpochBook(t)
	market.send(t, 20, tierDelta{start: 0, end: 200, reset: true, bids: map[int64]int64{tierBestBid: 200}})
	expectView(t, sub, "view of the reset", bookSeen{"200", true, 200})
	market.send(t, 20, tierDelta{start: 200, end: 201, bids: map[int64]int64{tierBestBid: 201}})
	expectView(t, sub, "view after the reset", bookSeen{"201", true, 201})
	if gaps() != 0 {
		t.Fatalf("gaps = %d", gaps())
	}
}

func TestManagedBookReconnectSnapshotBehindTheBookInItsEpochIsNotPublished(t *testing.T) {
	sub, market, gaps, refreshed := openRefreshedEpochBook(t)
	// The snapshot read after the reconnect still answers the book at 100.
	restart(t, market)
	market.send(t, 20, tierDelta{start: 101, end: 102, bids: map[int64]int64{tierBestBid: 102}})
	expectView(t, sub, "view after the reconnect", bookSeen{"102", true, 102})
	// The reconnect's 1012 stays in Err() until its refresh completes.
	refreshed.wait(t, "the reconnect's snapshot refresh")
	if gaps() != 0 {
		t.Fatalf("gaps = %d", gaps())
	}
	assertSnapshots(t, market, "20", "20")
	if err := sub.Err(); err != nil {
		t.Fatalf("err = %v", err)
	}
}

func TestManagedBookReconnectSnapshotOfAnOlderEpochIsNotPublished(t *testing.T) {
	sub, market, gaps, refreshed := openRefreshedEpochBook(t)
	// An older epoch is older whatever its sequence.
	market.update(func(m *tierMarket) { m.epoch, m.seq, m.bids[tierBestBid] = 6, 5000, 5000 })
	restart(t, market)
	market.send(t, 20, tierDelta{start: 101, end: 102, bids: map[int64]int64{tierBestBid: 102}})
	expectView(t, sub, "view after the reconnect", bookSeen{"102", true, 102})
	// The reconnect's 1012 stays in Err() until its refresh completes.
	refreshed.wait(t, "the reconnect's snapshot refresh")
	if gaps() != 0 {
		t.Fatalf("gaps = %d", gaps())
	}
	assertSnapshots(t, market, "20", "20")
	if err := sub.Err(); err != nil {
		t.Fatalf("err = %v", err)
	}
}

func TestManagedBookKeptOverAStaleSnapshotStillDetectsAGap(t *testing.T) {
	sub, market, gaps := openEpochBook(t)
	restart(t, market)
	// The stream moved on while the socket was down.
	market.send(t, 20, tierDelta{start: 104, end: 105, bids: map[int64]int64{tierBestBid: 105}})
	expectView(t, sub, "view of the gap", bookSeen{"101", false, 101})
	if gaps() != 1 {
		t.Fatalf("gaps = %d", gaps())
	}
	market.send(t, 20, tierDelta{start: 0, end: 1, reset: true, bids: map[int64]int64{tierBestBid: 1}})
	expectView(t, sub, "view of the reset", bookSeen{"1", true, 1})
}

func TestManagedBookManualRefreshBehindTheBookKeepsTheBook(t *testing.T) {
	sub, market, gaps := openEpochBook(t)
	if err := sub.RefreshSnapshot(context.Background()); err != nil {
		t.Fatal(err)
	}
	market.send(t, 20, tierDelta{start: 101, end: 102, bids: map[int64]int64{tierBestBid: 102}})
	expectView(t, sub, "view after the refresh", bookSeen{"102", true, 102})
	if gaps() != 0 {
		t.Fatalf("gaps = %d", gaps())
	}
}

func TestManagedBookControlNewerEpochSnapshotAtALowerSequenceReplacesTheBook(t *testing.T) {
	sub, market, gaps := openEpochBook(t)
	market.update(func(m *tierMarket) { m.epoch, m.seq, m.bids[tierBestBid] = 8, 5, 5 })
	restart(t, market)
	expectView(t, sub, "view after the reconnect", bookSeen{"5", true, 5})
	market.send(t, 20, tierDelta{start: 5, end: 6, bids: map[int64]int64{tierBestBid: 6}})
	expectView(t, sub, "view of 6", bookSeen{"6", true, 6})
	if gaps() != 0 {
		t.Fatalf("gaps = %d", gaps())
	}
}

func TestManagedBookControlNewerSnapshotInTheSameEpochReplacesTheBook(t *testing.T) {
	sub, market, _ := openEpochBook(t)
	market.update(func(m *tierMarket) { m.seq, m.bids[tierBestBid] = 150, 150 })
	restart(t, market)
	expectView(t, sub, "view after the reconnect", bookSeen{"150", true, 150})
}

func TestManagedBookStaleSnapshotAfterAnUnavailableOneIsNotPublished(t *testing.T) {
	sub, market, _ := openEpochBook(t)
	market.update(func(m *tierMarket) { m.unavailable = true })
	if err := sub.RefreshSnapshot(context.Background()); err != nil {
		t.Fatal(err)
	}
	expectView(t, sub, "unavailable view", bookSeen{"100", false, 0})
	// Available again, but behind the book last shown available.
	market.update(func(m *tierMarket) { m.unavailable, m.seq = false, 99 })
	if err := sub.RefreshSnapshot(context.Background()); err != nil {
		t.Fatal(err)
	}
	market.update(func(m *tierMarket) { m.seq, m.bids[tierBestBid] = 120, 120 })
	if err := sub.RefreshSnapshot(context.Background()); err != nil {
		t.Fatal(err)
	}
	expectView(t, sub, "view of the newer snapshot", bookSeen{"120", true, 120})
}
