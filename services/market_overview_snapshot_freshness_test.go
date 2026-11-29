package services

import (
	"testing"

	"github.com/Fabric-Labs/polyester-sdk-go/models"
)

const (
	snapshotTradeTs = "1795721087978971514"
	olderTradeTs    = "1795721087185742363"
	newerTradeTs    = "1795721088000000000"
)

// overviewTestCallbacks are the callbacks CreateSubscription gives the
// snapshot coordinator, over a fresh merge, and the last view they emitted.
func overviewTestCallbacks() (overviewCallbacks, func() map[uint32]models.MarketOverviewEntry) {
	merged := newOverviewMerge(func(models.MarketOverviewEntry) bool { return true })
	var last []models.MarketOverviewEntry
	callbacks := overviewStreamCallbacks(merged, func() { last = merged.rows() })
	return callbacks, func() map[uint32]models.MarketOverviewEntry {
		view := map[uint32]models.MarketOverviewEntry{}
		for _, row := range last {
			view[row.SymbolID] = row
		}
		return view
	}
}

func overviewEntry(symbolID uint32, tradeTs string, change int32) models.MarketOverviewEntry {
	return models.MarketOverviewEntry{SymbolID: symbolID, LastTradeTsNs: tradeTs, Change24hBps: change}
}

func overviewBatch(rows ...models.MarketOverviewEntry) []models.MarketOverviewList {
	return []models.MarketOverviewList{{Markets: rows}}
}

func snapshotOf(rows ...models.MarketOverviewEntry) models.MarketOverviewList {
	return models.MarketOverviewList{Markets: rows}
}

// Rows buffered while the snapshot loaded are merged by freshness: an older
// one does not replace the snapshot's newer row; a newer one does, and so does
// one with the same last-trade time, with its changes; a market the snapshot
// did not have is added.
func TestOverviewBufferedRowsAreMergedByFreshness(t *testing.T) {
	volume := "250"
	equal := overviewEntry(1, snapshotTradeTs, 7)
	equal.Volume24HUsdScaled = &volume
	for name, tc := range map[string]struct {
		buffered    models.MarketOverviewEntry
		wantTradeTs string
		wantChange  int32
	}{
		"older":           {overviewEntry(1, olderTradeTs, 3), snapshotTradeTs, 0},
		"newer":           {overviewEntry(1, newerTradeTs, 5), newerTradeTs, 5},
		"equal timestamp": {equal, snapshotTradeTs, 7},
	} {
		callbacks, view := overviewTestCallbacks()
		callbacks.applySnapshot(snapshotOf(overviewEntry(1, snapshotTradeTs, 0)), overviewBatch(tc.buffered, overviewEntry(2, olderTradeTs, 1)))
		got := view()
		if got[1].LastTradeTsNs != tc.wantTradeTs || got[1].Change24hBps != tc.wantChange {
			t.Fatalf("%s: row = %+v, want trade %s change %d", name, got[1], tc.wantTradeTs, tc.wantChange)
		}
		if name == "equal timestamp" && (got[1].Volume24HUsdScaled == nil || *got[1].Volume24HUsdScaled != "250") {
			t.Fatalf("equal timestamp: volume = %v, want the buffered row's", got[1].Volume24HUsdScaled)
		}
		if _, ok := got[2]; !ok {
			t.Fatalf("%s: a buffered market missing from the snapshot was not added", name)
		}
	}
}

// Publications drained while the snapshot is being applied are merged with the
// same guard; publications the coordinator dispatched live apply as they come,
// an older last-trade time included.
func TestOverviewDrainedPublicationsAreGuardedAndLiveOnesAreNot(t *testing.T) {
	callbacks, view := overviewTestCallbacks()
	callbacks.applySnapshot(snapshotOf(overviewEntry(1, snapshotTradeTs, 0)), nil)

	callbacks.applyDrained(overviewBatch(overviewEntry(1, olderTradeTs, 3)))
	if got := view()[1]; got.LastTradeTsNs != snapshotTradeTs {
		t.Fatalf("drained: an older row replaced the snapshot row: %+v", got)
	}
	callbacks.applyDrained(overviewBatch(overviewEntry(1, snapshotTradeTs, 7)))
	if got := view()[1]; got.Change24hBps != 7 {
		t.Fatalf("drained: an equal-trade-time row did not apply: %+v", got)
	}
	callbacks.applyLive(overviewBatch(overviewEntry(1, olderTradeTs, 9)))
	if got := view()[1]; got.LastTradeTsNs != olderTradeTs || got.Change24hBps != 9 {
		t.Fatalf("live: a live row did not apply as before: %+v", got)
	}
}

func overviewRowWithStats(symbolID uint32, tradeTs string, open int64) models.MarketOverviewEntry {
	row := overviewEntry(symbolID, tradeTs, 0)
	price := models.MustPriceTicks(open)
	row.Open24h, row.OpenUTCDay, row.Vwap24h = &price, &price, &price
	row.TradeCount24h = uint64(open)
	row.Stats1h = &models.RollingWindowStats{Open: &price, High: &price, Low: &price, ChangeBps: 1}
	row.Stats4h = &models.RollingWindowStats{Open: &price, ChangeBps: 4}
	row.Stats7d = &models.RollingWindowStats{Open: &price, ChangeBps: 7}
	return row
}

func wantRowStats(t *testing.T, step string, got models.MarketOverviewEntry, open int64) {
	t.Helper()
	if got.Open24h == nil || got.Open24h.Ticks() != open || got.OpenUTCDay == nil || got.OpenUTCDay.Ticks() != open ||
		got.Vwap24h == nil || got.Vwap24h.Ticks() != open || got.TradeCount24h != uint64(open) ||
		got.Stats1h == nil || got.Stats1h.Open.Ticks() != open || got.Stats1h.ChangeBps != 1 ||
		got.Stats4h == nil || got.Stats4h.ChangeBps != 4 || got.Stats7d == nil || got.Stats7d.ChangeBps != 7 {
		t.Fatalf("%s: row = %+v, want the stats of open %d", step, got, open)
	}
}

// Every row the merge applies keeps its own stats: the snapshot's, a buffered
// one's, a drained one's and a live one's. A live row without stats leaves
// them unset, as the server sent it.
func TestOverviewMergeKeepsEachRowsStats(t *testing.T) {
	callbacks, view := overviewTestCallbacks()
	callbacks.applySnapshot(
		snapshotOf(overviewRowWithStats(1, snapshotTradeTs, 100)),
		overviewBatch(overviewRowWithStats(2, olderTradeTs, 200), overviewRowWithStats(1, olderTradeTs, 101)),
	)
	wantRowStats(t, "snapshot", view()[1], 100)
	wantRowStats(t, "buffered", view()[2], 200)

	callbacks.applyDrained(overviewBatch(overviewRowWithStats(1, newerTradeTs, 300)))
	wantRowStats(t, "drained", view()[1], 300)

	callbacks.applyLive(overviewBatch(overviewRowWithStats(2, newerTradeTs, 400)))
	wantRowStats(t, "live", view()[2], 400)

	callbacks.applyLive(overviewBatch(overviewEntry(1, newerTradeTs, 0)))
	if got := view()[1]; got.Open24h != nil || got.Vwap24h != nil || got.OpenUTCDay != nil || got.TradeCount24h != 0 ||
		got.Stats1h != nil || got.Stats4h != nil || got.Stats7d != nil {
		t.Fatalf("live row without stats: %+v", got)
	}
}
