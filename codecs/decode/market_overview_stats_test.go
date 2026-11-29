package decode

import (
	"testing"

	overviewpb "github.com/Fabric-Labs/polyester-sdk-go/gen/marketoverview/v1"
	"github.com/Fabric-Labs/polyester-sdk-go/models"
	"google.golang.org/protobuf/proto"
)

// A BTC-USDT row with its rolling windows, its 24h open, count and VWAP, and
// its UTC-day open.
func statsRow() *overviewpb.MarketOverview {
	row := topOfBookRow()
	row.Open_24HTicks = 73000000000000
	row.TradeCount_24H = 18_446_744_073_709_551_000
	row.Vwap_24HTicks = proto.Int64(74512340000000)
	row.OpenUtcDayTicks = 74100000000000
	row.Stats_1H = &overviewpb.RollingWindowStats{OpenTicks: 74800000000000, HighTicks: 74950000000000, LowTicks: 74700000000000, ChangeBps: 13}
	row.Stats_4H = &overviewpb.RollingWindowStats{OpenTicks: 75200000000000, HighTicks: 75300000000000, LowTicks: 74600000000000, ChangeBps: -39}
	row.Stats_7D = &overviewpb.RollingWindowStats{OpenTicks: 68000000000000, HighTicks: 76167500000000, LowTicks: 67500000000000, ChangeBps: 1014}
	return row
}

func wantStats(t *testing.T, name string, got *models.RollingWindowStats, open, high, low int64, changeBps int32) {
	t.Helper()
	if got == nil {
		t.Fatalf("%s is unset", name)
	}
	wantPrice(t, name+".Open", got.Open, open, "BTC-USDT")
	wantPrice(t, name+".High", got.High, high, "BTC-USDT")
	wantPrice(t, name+".Low", got.Low, low, "BTC-USDT")
	if got.ChangeBps != changeBps {
		t.Fatalf("%s.ChangeBps = %d, want %d", name, got.ChangeBps, changeBps)
	}
}

func assertStats(t *testing.T, row models.MarketOverviewEntry) {
	t.Helper()
	wantPrice(t, "Open24h", row.Open24h, 73000000000000, "BTC-USDT")
	if row.TradeCount24h != 18_446_744_073_709_551_000 {
		t.Fatalf("TradeCount24h = %d", row.TradeCount24h)
	}
	wantPrice(t, "Vwap24h", row.Vwap24h, 74512340000000, "BTC-USDT")
	wantPrice(t, "OpenUTCDay", row.OpenUTCDay, 74100000000000, "BTC-USDT")
	wantStats(t, "Stats1h", row.Stats1h, 74800000000000, 74950000000000, 74700000000000, 13)
	wantStats(t, "Stats4h", row.Stats4h, 75200000000000, 75300000000000, 74600000000000, -39)
	wantStats(t, "Stats7d", row.Stats7d, 68000000000000, 76167500000000, 67500000000000, 1014)
	if row.Stats7d.Open.Format() != "68000" {
		t.Fatalf("Stats7d.Open formats as %q", row.Stats7d.Open.Format())
	}
}

// A row whose stats are unavailable: no open yet, no VWAP, no trade, no
// rolling window.
func assertNoStats(t *testing.T, row models.MarketOverviewEntry) {
	t.Helper()
	if row.Open24h != nil || row.TradeCount24h != 0 || row.Vwap24h != nil || row.OpenUTCDay != nil ||
		row.Stats1h != nil || row.Stats4h != nil || row.Stats7d != nil {
		t.Fatalf("unavailable stats decoded as set: %+v", row)
	}
}

// List rows keep the rolling stats; unavailable ones stay unset.
func TestMarketOverviewListKeepsRollingStats(t *testing.T) {
	list := mustDecoded(MarketOverviewListFromProto(&overviewpb.ListMarketOverviewResponse{
		Markets: []*overviewpb.MarketOverview{statsRow(), topOfBookRow()},
	}, topOfBookCatalogs(t)))
	assertStats(t, list.Markets[0])
	assertNoStats(t, list.Markets[1])
}

// Live publications keep them too.
func TestMarketOverviewPublicationsKeepRollingStats(t *testing.T) {
	payload, err := proto.Marshal(&overviewpb.MarketOverviewBatch{Markets: []*overviewpb.MarketOverview{statsRow(), topOfBookRow()}})
	if err != nil {
		t.Fatal(err)
	}
	batch, err := MarketOverviewBatchDecoder(topOfBookCatalogs(t))(payload)
	if err != nil {
		t.Fatal(err)
	}
	assertStats(t, batch.Markets[0])
	assertNoStats(t, batch.Markets[1])
}

// A VWAP of zero ticks is a price the server sent, not an unavailable one; a
// rolling window with a zero high or low leaves that price unset.
func TestMarketOverviewZeroVwapIsSetAndZeroWindowPricesAreUnset(t *testing.T) {
	row := statsRow()
	row.Vwap_24HTicks = proto.Int64(0)
	row.Stats_1H = &overviewpb.RollingWindowStats{OpenTicks: 74800000000000, ChangeBps: 0}
	entry := mustDecoded(MarketOverviewEntryFromProto(row, topOfBookCatalogs(t)))
	if entry.Vwap24h == nil || entry.Vwap24h.Ticks() != 0 {
		t.Fatalf("Vwap24h = %v, want zero ticks", entry.Vwap24h)
	}
	if entry.Stats1h == nil || entry.Stats1h.High != nil || entry.Stats1h.Low != nil || entry.Stats1h.ChangeBps != 0 {
		t.Fatalf("Stats1h = %+v", entry.Stats1h)
	}
}
