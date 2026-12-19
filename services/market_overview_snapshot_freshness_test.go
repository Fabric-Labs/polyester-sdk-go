package services

import (
	"testing"

	"github.com/Fabric-Labs/polyester-sdk-go/models"
)

// Row versions. Every change to a row gives it a strictly greater version. A
// buffered or drained row replaces the held row for its market only when the
// held row has no version (0) or the buffered row's version is greater.
const (
	overviewTradeTs = "1795721087978971514"
	versionSnapshot = uint64(1_800_000_000_123_456_789)
	versionOlder    = versionSnapshot - 1_000
	versionNewer    = versionSnapshot + 1_000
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

func overviewEntry(symbolID uint32, version uint64, change int32) models.MarketOverviewEntry {
	return models.MarketOverviewEntry{SymbolID: symbolID, LastTradeTsNs: overviewTradeTs, Change24hBps: change, Version: version}
}

func overviewBatch(rows ...models.MarketOverviewEntry) []models.MarketOverviewList {
	return []models.MarketOverviewList{{Markets: rows}}
}

func snapshotOf(rows ...models.MarketOverviewEntry) models.MarketOverviewList {
	return models.MarketOverviewList{Markets: rows}
}

// Rows buffered while the snapshot loaded are merged by version: an older or
// equal one does not replace the snapshot's row, a newer one does with its
// changes, and a market the snapshot did not have is added.
func TestOverviewBufferedRowsAreMergedByVersion(t *testing.T) {
	volume := "250"
	newer := overviewEntry(1, versionNewer, 5)
	newer.Volume24HUsdScaled = &volume
	for name, tc := range map[string]struct {
		buffered    models.MarketOverviewEntry
		wantVersion uint64
		wantChange  int32
	}{
		"older": {overviewEntry(1, versionOlder, 3), versionSnapshot, 0},
		"equal": {overviewEntry(1, versionSnapshot, 7), versionSnapshot, 0},
		"newer": {newer, versionNewer, 5},
	} {
		callbacks, view := overviewTestCallbacks()
		callbacks.applySnapshot(snapshotOf(overviewEntry(1, versionSnapshot, 0)), overviewBatch(tc.buffered, overviewEntry(2, versionOlder, 1)))
		got := view()
		if got[1].Version != tc.wantVersion || got[1].Change24hBps != tc.wantChange {
			t.Fatalf("%s: row = %+v, want version %d change %d", name, got[1], tc.wantVersion, tc.wantChange)
		}
		if name == "newer" && (got[1].Volume24HUsdScaled == nil || *got[1].Volume24HUsdScaled != "250") {
			t.Fatalf("newer: volume = %v, want the buffered row's", got[1].Volume24HUsdScaled)
		}
		if _, ok := got[2]; !ok {
			t.Fatalf("%s: a buffered market missing from the snapshot was not added", name)
		}
	}
}

// Publications drained while the snapshot is being applied, and publications
// the coordinator dispatched live, are merged with the same rule.
func TestOverviewDrainedAndLivePublicationsAreMergedByVersion(t *testing.T) {
	callbacks, view := overviewTestCallbacks()
	callbacks.applySnapshot(snapshotOf(overviewEntry(1, versionSnapshot, 0)), nil)
	callbacks.applyDrained(overviewBatch(overviewEntry(1, versionOlder, 3)))
	if got := view()[1]; got.Version != versionSnapshot {
		t.Fatalf("drained: an older row replaced the snapshot row: %+v", got)
	}
	callbacks.applyDrained(overviewBatch(overviewEntry(1, versionNewer, 7)))
	if got := view()[1]; got.Change24hBps != 7 {
		t.Fatalf("drained: a newer row did not apply: %+v", got)
	}
	callbacks.applyLive(overviewBatch(overviewEntry(1, versionOlder, 9)))
	if got := view()[1]; got.Version != versionNewer || got.Change24hBps != 7 {
		t.Fatalf("live: an older live row replaced a newer one: %+v", got)
	}
	callbacks.applyLive(overviewBatch(overviewEntry(1, versionNewer+1, 9)))
	if got := view()[1]; got.Version != versionNewer+1 || got.Change24hBps != 9 {
		t.Fatalf("live: a newer live row did not apply: %+v", got)
	}
}

func overviewRowWithStats(symbolID uint32, version uint64, open int64) models.MarketOverviewEntry {
	row := overviewEntry(symbolID, version, 0)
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
		snapshotOf(overviewRowWithStats(1, versionSnapshot, 100)),
		overviewBatch(overviewRowWithStats(2, versionOlder, 200), overviewRowWithStats(1, versionOlder, 101)),
	)
	wantRowStats(t, "snapshot", view()[1], 100)
	wantRowStats(t, "buffered", view()[2], 200)

	callbacks.applyDrained(overviewBatch(overviewRowWithStats(1, versionNewer, 300)))
	wantRowStats(t, "drained", view()[1], 300)

	callbacks.applyLive(overviewBatch(overviewRowWithStats(2, versionNewer, 400)))
	wantRowStats(t, "live", view()[2], 400)

	// A newer version of the row: an equal one is the same row sent again.
	callbacks.applyLive(overviewBatch(overviewEntry(1, versionNewer+1, 0)))
	if got := view()[1]; got.Open24h != nil || got.Vwap24h != nil || got.OpenUTCDay != nil || got.TradeCount24h != 0 ||
		got.Stats1h != nil || got.Stats4h != nil || got.Stats7d != nil {
		t.Fatalf("live row without stats: %+v", got)
	}
}
