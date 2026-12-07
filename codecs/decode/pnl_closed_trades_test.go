package decode

import (
	"reflect"
	"testing"
	"time"

	pnlv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/pnl/v1"
	"github.com/Fabric-Labs/polyester-sdk-go/models"
	"google.golang.org/protobuf/types/known/timestamppb"
)

func u64(v uint64) *uint64 { return &v }
func str(v string) *string { return &v }

// Trading statistics keep the completed-sell figures, their timestamp, the
// coverage start and the Sharpe sample size as sent.
func TestTradingStatisticsKeepsClosedTradeFigures(t *testing.T) {
	asOf := time.Unix(1_796_000_000, 0).UTC()
	closedAsOf := asOf.Add(-time.Minute)
	coverage := time.Date(2026, 11, 20, 0, 0, 0, 0, time.UTC)
	got := TradingStatisticsFromProto(&pnlv1.GetTradingStatisticsResponse{
		AsOf:                        timestamppb.New(asOf),
		ClosedTradeCount:            u64(4),
		WinningTradeCount:           u64(3),
		UntrackedClosedTradeCount:   u64(1),
		PreCoverageClosedTradeCount: u64(2),
		UnvaluedClosedTradeCount:    u64(0),
		WinRatePct:                  str("75"),
		BestClosedTradePnlUsd:       str("12.5"),
		WorstClosedTradePnlUsd:      str("-3.25"),
		ClosedTradesAsOf:            timestamppb.New(closedAsOf),
		CoverageStartTime:           timestamppb.New(coverage),
		Sharpe:                      str("1.9"),
		SharpeDays:                  30,
		ReturnDays:                  7,
	})
	if got.ClosedTradeCount == nil || *got.ClosedTradeCount != 4 || got.WinningTradeCount == nil || *got.WinningTradeCount != 3 ||
		got.UntrackedClosedTradeCount == nil || *got.UntrackedClosedTradeCount != 1 ||
		got.PreCoverageClosedTradeCount == nil || *got.PreCoverageClosedTradeCount != 2 ||
		got.UnvaluedClosedTradeCount == nil || *got.UnvaluedClosedTradeCount != 0 {
		t.Fatalf("counts = %+v", got)
	}
	if got.WinRatePct == nil || *got.WinRatePct != "75" || got.BestClosedTradePnLUSD == nil || *got.BestClosedTradePnLUSD != "12.5" ||
		got.WorstClosedTradePnLUSD == nil || *got.WorstClosedTradePnLUSD != "-3.25" {
		t.Fatalf("figures = %+v", got)
	}
	if got.ClosedTradesAsOf == nil || !got.ClosedTradesAsOf.Equal(closedAsOf) || got.CoverageStartTime == nil || !got.CoverageStartTime.Equal(coverage) {
		t.Fatalf("times = %v %v", got.ClosedTradesAsOf, got.CoverageStartTime)
	}
	if got.Sharpe == nil || *got.Sharpe != "1.9" || got.SharpeDays != 30 || got.ReturnDays != 7 {
		t.Fatalf("sharpe = %+v", got)
	}
}

// Before the first publication every closed figure and its timestamp are
// absent, and stay nil: never 0, which means no qualifying sells.
func TestTradingStatisticsKeepsClosedTradeFiguresAbsent(t *testing.T) {
	got := TradingStatisticsFromProto(&pnlv1.GetTradingStatisticsResponse{
		Notices: []pnlv1.ProfitAndLossNotice{pnlv1.ProfitAndLossNotice_PROFIT_AND_LOSS_NOTICE_CLOSED_TRADES_PENDING_PUBLICATION},
	})
	if got.ClosedTradeCount != nil || got.WinningTradeCount != nil || got.UntrackedClosedTradeCount != nil ||
		got.PreCoverageClosedTradeCount != nil || got.UnvaluedClosedTradeCount != nil || got.WinRatePct != nil ||
		got.BestClosedTradePnLUSD != nil || got.WorstClosedTradePnLUSD != nil || got.ClosedTradesAsOf != nil || got.CoverageStartTime != nil {
		t.Fatalf("statistics = %+v", got)
	}
	if !reflect.DeepEqual(got.Notices, []string{"closed_trades_pending_publication"}) {
		t.Fatalf("notices = %v", got.Notices)
	}
}

// A daily row keeps its completed sells, win rate, drawdown and Sharpe, and
// the page keeps its closed-trade timestamp; absent figures stay nil.
func TestDailyProfitAndLossKeepsClosedTradeFigures(t *testing.T) {
	closedAsOf := time.Unix(1_796_000_000, 0).UTC()
	got := DailyProfitAndLossListFromProto(&pnlv1.ListDailyProfitAndLossResponse{
		ClosedTradesAsOf: timestamppb.New(closedAsOf),
		Days: []*pnlv1.DailyProfitAndLoss{
			{
				ClosedTradeCount: u64(2), WinningTradeCount: u64(1), UntrackedClosedTradeCount: u64(0),
				PreCoverageClosedTradeCount: u64(1), UnvaluedClosedTradeCount: u64(3),
				WinRatePct: str("50"), MaxDrawdownPct: str("4.2"), Sharpe: str("-0.5"), SharpeDays: 14,
			},
			{Notices: []pnlv1.ProfitAndLossNotice{pnlv1.ProfitAndLossNotice_PROFIT_AND_LOSS_NOTICE_CLOSED_TRADE_COVERAGE_UNAVAILABLE}},
		},
	})
	if got.ClosedTradesAsOf == nil || !got.ClosedTradesAsOf.Equal(closedAsOf) || len(got.Days) != 2 {
		t.Fatalf("list = %+v", got)
	}
	day := got.Days[0]
	want := models.DailyProfitAndLoss{
		ClosedTradeCount: u64(2), WinningTradeCount: u64(1), UntrackedClosedTradeCount: u64(0),
		PreCoverageClosedTradeCount: u64(1), UnvaluedClosedTradeCount: u64(3),
		WinRatePct: str("50"), MaxDrawdownPct: str("4.2"), Sharpe: str("-0.5"), SharpeDays: 14,
	}
	if !reflect.DeepEqual(day, want) {
		t.Fatalf("day = %+v, want %+v", day, want)
	}
	empty := got.Days[1]
	if empty.ClosedTradeCount != nil || empty.WinRatePct != nil || empty.MaxDrawdownPct != nil || empty.Sharpe != nil || empty.SharpeDays != 0 ||
		!reflect.DeepEqual(empty.Notices, []string{"closed_trade_coverage_unavailable"}) {
		t.Fatalf("day without closed figures = %+v", empty)
	}
}

// The decoded figures share no memory with the reply.
func TestClosedTradeFiguresAreCopies(t *testing.T) {
	msg := &pnlv1.GetTradingStatisticsResponse{ClosedTradeCount: u64(4), WinRatePct: str("75")}
	got := TradingStatisticsFromProto(msg)
	*msg.ClosedTradeCount, *msg.WinRatePct = 9, "0"
	if *got.ClosedTradeCount != 4 || *got.WinRatePct != "75" {
		t.Fatalf("statistics follow the reply: %+v", got)
	}
}

// A complete sample of identical daily returns names its own notice, apart
// from too few days: Sharpe is nil and SharpeDays keeps the sample's size, on
// trading statistics and on a day alike.
func TestProfitAndLossNamesAZeroVarianceSharpe(t *testing.T) {
	notice := []pnlv1.ProfitAndLossNotice{pnlv1.ProfitAndLossNotice_PROFIT_AND_LOSS_NOTICE_SHARPE_ZERO_VARIANCE}
	stats := TradingStatisticsFromProto(&pnlv1.GetTradingStatisticsResponse{SharpeDays: 30, Notices: notice})
	if stats.Sharpe != nil || stats.SharpeDays != 30 || len(stats.Notices) != 1 || stats.Notices[0] != "sharpe_zero_variance" {
		t.Fatalf("statistics = %+v", stats)
	}
	days := DailyProfitAndLossListFromProto(&pnlv1.ListDailyProfitAndLossResponse{Days: []*pnlv1.DailyProfitAndLoss{{SharpeDays: 14, Notices: notice}}})
	if day := days.Days[0]; day.Sharpe != nil || day.SharpeDays != 14 || len(day.Notices) != 1 || day.Notices[0] != "sharpe_zero_variance" {
		t.Fatalf("day = %+v", day)
	}
}

// A holding whose whole cost is unknown keeps its mark, so its value is
// PositionQuantity times MarkPriceUSD, while its unrealized PnL is absent;
// a calculated zero stays "0", apart from an absent figure.
func TestProfitAndLossHoldingKeepsMarkWithoutKnownCost(t *testing.T) {
	pnl := ProfitAndLossFromProto(&pnlv1.GetProfitAndLossResponse{Holdings: []*pnlv1.HoldingProfitAndLoss{
		{AssetId: 2, PositionQuantity: "2", UntrackedQuantity: "2", CostUsd: "0", MarkPriceUsd: str("60000")},
		{AssetId: 3, PositionQuantity: "1", UntrackedQuantity: "0", CostUsd: "10", EntryPriceUsd: str("10"), MarkPriceUsd: str("10"), UnrealizedPnlUsd: str("0")},
	}})
	untracked, flat := pnl.Holdings[0], pnl.Holdings[1]
	if untracked.MarkPriceUSD == nil || *untracked.MarkPriceUSD != "60000" || untracked.UnrealizedPnLUSD != nil || untracked.EntryPriceUSD != nil {
		t.Fatalf("unknown-cost holding = %+v", untracked)
	}
	if flat.UnrealizedPnLUSD == nil || *flat.UnrealizedPnLUSD != "0" {
		t.Fatalf("calculated zero = %+v", flat)
	}
}
