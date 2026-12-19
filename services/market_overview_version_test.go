package services

import (
	"testing"

	"github.com/Fabric-Labs/polyester-sdk-go/models"
)

// The version rule, with the original report's case: a buffered row with the
// same last-trade time, a trade or none, and an older price band.

func versionedEntry(tradeTs string, change int32, bandUpdateID, version uint64) models.MarketOverviewEntry {
	row := overviewEntry(1, version, change)
	row.LastTradeTsNs = tradeTs
	row.PriceBand = &models.LivePriceBand{SymbolID: 1, Epoch: 1, UpdateID: bandUpdateID}
	row.Version = version
	return row
}

func bandUpdateID(row models.MarketOverviewEntry) uint64 {
	if row.PriceBand == nil {
		return 0
	}
	return row.PriceBand.UpdateID
}

func TestOverviewOlderVersionWithAnEqualTradeTimeDoesNotReplaceTheSnapshotRow(t *testing.T) {
	for name, tradeTs := range map[string]string{"traded": overviewTradeTs, "no trade": ""} {
		callbacks, view := overviewTestCallbacks()
		callbacks.applySnapshot(
			snapshotOf(versionedEntry(tradeTs, 7, 200, versionSnapshot)),
			overviewBatch(versionedEntry(tradeTs, 3, 100, versionOlder)),
		)
		got := view()[1]
		if got.Version != versionSnapshot || bandUpdateID(got) != 200 || got.Change24hBps != 7 {
			t.Fatalf("%s: row = %+v, want the snapshot row", name, got)
		}
	}
}

func TestOverviewOlderVersionDrainedWhileTheSnapshotIsAppliedDoesNotReplaceIt(t *testing.T) {
	callbacks, view := overviewTestCallbacks()
	callbacks.applySnapshot(snapshotOf(versionedEntry(overviewTradeTs, 7, 200, versionSnapshot)), nil)
	callbacks.applyDrained(overviewBatch(versionedEntry(overviewTradeTs, 3, 100, versionOlder)))
	if got := view()[1]; got.Version != versionSnapshot || got.Change24hBps != 7 {
		t.Fatalf("row = %+v, want the snapshot row", got)
	}
}

func TestOverviewNewerVersionReplacesTheSnapshotRow(t *testing.T) {
	callbacks, view := overviewTestCallbacks()
	callbacks.applySnapshot(
		snapshotOf(versionedEntry(overviewTradeTs, 7, 100, versionSnapshot)),
		overviewBatch(versionedEntry(overviewTradeTs, 3, 200, versionNewer)),
	)
	if got := view()[1]; got.Version != versionNewer || bandUpdateID(got) != 200 || got.Change24hBps != 3 {
		t.Fatalf("row = %+v, want the buffered row", got)
	}
}

func TestOverviewEqualVersionDoesNotReplaceTheSnapshotRow(t *testing.T) {
	callbacks, view := overviewTestCallbacks()
	callbacks.applySnapshot(
		snapshotOf(versionedEntry(overviewTradeTs, 7, 200, versionSnapshot)),
		overviewBatch(versionedEntry(overviewTradeTs, 3, 100, versionSnapshot)),
	)
	if got := view()[1]; got.Change24hBps != 7 || bandUpdateID(got) != 200 {
		t.Fatalf("row = %+v, want the snapshot row", got)
	}
}

func TestOverviewHeldRowWithoutAVersionTakesTheIncomingRow(t *testing.T) {
	for name, incoming := range map[string]uint64{"versioned": versionOlder, "unversioned": 0} {
		callbacks, view := overviewTestCallbacks()
		callbacks.applySnapshot(
			snapshotOf(versionedEntry(overviewTradeTs, 7, 200, 0)),
			overviewBatch(versionedEntry(overviewTradeTs, 3, 100, incoming)),
		)
		if got := view()[1]; got.Version != incoming || got.Change24hBps != 3 {
			t.Fatalf("%s: row = %+v, want the buffered row", name, got)
		}
	}
}

func TestOverviewIncomingRowWithoutAVersionDoesNotReplaceAVersionedRow(t *testing.T) {
	callbacks, view := overviewTestCallbacks()
	callbacks.applySnapshot(
		snapshotOf(versionedEntry(overviewTradeTs, 7, 200, versionSnapshot)),
		overviewBatch(versionedEntry(overviewTradeTs, 3, 100, 0)),
	)
	if got := view()[1]; got.Version != versionSnapshot || got.Change24hBps != 7 {
		t.Fatalf("row = %+v, want the snapshot row", got)
	}
}

func TestOverviewNewerVersionWithAnOlderTradeTimeStillReplacesTheSnapshotRow(t *testing.T) {
	callbacks, view := overviewTestCallbacks()
	callbacks.applySnapshot(
		snapshotOf(versionedEntry(overviewTradeTs, 7, 200, versionSnapshot)),
		overviewBatch(versionedEntry("1795721087185742363", 3, 100, versionNewer)),
	)
	if got := view()[1]; got.Version != versionNewer {
		t.Fatalf("row = %+v, want the buffered row", got)
	}
}

// liveRow is the row the merge holds after a snapshot of held and the live rows.
func liveRow(held models.MarketOverviewEntry, live ...models.MarketOverviewEntry) models.MarketOverviewEntry {
	callbacks, view := overviewTestCallbacks()
	callbacks.applySnapshot(snapshotOf(held), nil)
	for _, row := range live {
		callbacks.applyLive(overviewBatch(row))
	}
	return view()[1]
}

func TestOverviewAnOlderLiveRowAfterANewerOneIsSkipped(t *testing.T) {
	got := liveRow(
		versionedEntry(overviewTradeTs, 7, 100, versionSnapshot),
		versionedEntry(overviewTradeTs, 5, 200, versionNewer),
		versionedEntry(overviewTradeTs, 3, 150, versionNewer-1),
	)
	if got.Version != versionNewer || got.Change24hBps != 5 || bandUpdateID(got) != 200 {
		t.Fatalf("row = %+v, want the newer live row", got)
	}
}

func TestOverviewAnEqualVersionLiveResendIsSkipped(t *testing.T) {
	got := liveRow(
		versionedEntry(overviewTradeTs, 7, 200, versionSnapshot),
		versionedEntry(overviewTradeTs, 3, 100, versionSnapshot),
	)
	if got.Change24hBps != 7 || bandUpdateID(got) != 200 {
		t.Fatalf("row = %+v, want the held row", got)
	}
}

func TestOverviewANewerLiveRowApplies(t *testing.T) {
	got := liveRow(
		versionedEntry(overviewTradeTs, 7, 100, versionSnapshot),
		versionedEntry(overviewTradeTs, 3, 200, versionNewer),
	)
	if got.Version != versionNewer || got.Change24hBps != 3 || bandUpdateID(got) != 200 {
		t.Fatalf("row = %+v, want the newer live row", got)
	}
}

func TestOverviewAHeldRowWithoutAVersionTakesAnyLiveRow(t *testing.T) {
	for name, incoming := range map[string]uint64{"versioned": versionOlder, "unversioned": 0} {
		got := liveRow(
			versionedEntry(overviewTradeTs, 7, 200, 0),
			versionedEntry(overviewTradeTs, 3, 100, incoming),
		)
		if got.Version != incoming || got.Change24hBps != 3 {
			t.Fatalf("%s: row = %+v, want the live row", name, got)
		}
	}
}

func TestOverviewALiveRowWithoutAVersionDoesNotReplaceAVersionedRow(t *testing.T) {
	got := liveRow(
		versionedEntry(overviewTradeTs, 7, 200, versionSnapshot),
		versionedEntry(overviewTradeTs, 3, 100, 0),
	)
	if got.Version != versionSnapshot || got.Change24hBps != 7 {
		t.Fatalf("row = %+v, want the held row", got)
	}
}
