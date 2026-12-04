package services

import (
	"context"
	"errors"
	"testing"
	"time"

	sdkerrors "github.com/Fabric-Labs/polyester-sdk-go/errors"
	pnlv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/pnl/v1"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"
)

// A Range sends the explicit interval in the period oneof, in place of a
// window, with its end only when one is given.
func TestTradingStatisticsSendsRange(t *testing.T) {
	start := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	end := start.AddDate(0, 0, 2)
	cases := []struct {
		name  string
		rng   TradingStatisticsRange
		wantR *pnlv1.TradingStatisticsRange
	}{
		{"start and end", TradingStatisticsRange{StartTime: start, EndTime: &end},
			&pnlv1.TradingStatisticsRange{StartTime: timestamppb.New(start), EndTime: timestamppb.New(end)}},
		{"open end", TradingStatisticsRange{StartTime: start},
			&pnlv1.TradingStatisticsRange{StartTime: timestamppb.New(start)}},
		{"start in another zone", TradingStatisticsRange{StartTime: start.In(time.FixedZone("UTC+4", 4*3600))},
			&pnlv1.TradingStatisticsRange{StartTime: timestamppb.New(start)}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			handler := &pnlHandler{}
			service := newPnLService(t, handler)
			rng := tc.rng
			if _, err := service.GetTradingStatistics(context.Background(), ProfitAndLossParams{Range: &rng, Product: "spot"}); err != nil {
				t.Fatal(err)
			}
			want := &pnlv1.GetTradingStatisticsRequest{
				Period:  &pnlv1.GetTradingStatisticsRequest_Range{Range: tc.wantR},
				Product: pnlv1.ProfitAndLossProduct_PROFIT_AND_LOSS_PRODUCT_SPOT,
			}
			if len(handler.stats) != 1 || !proto.Equal(handler.stats[0], want) {
				t.Fatalf("requests = %v, want %v", handler.stats, want)
			}
		})
	}
}

// Exactly one of Window and Range selects the period, a Range is for trading
// statistics only, and its days are refused before sending as the contract
// refuses them.
func TestTradingStatisticsRefusesInvalidRangeBeforeSending(t *testing.T) {
	handler := &pnlHandler{}
	service := newPnLService(t, handler)
	ctx := context.Background()
	start := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	same, before, notMidnight := start, start.AddDate(0, 0, -1), start.AddDate(0, 0, 1).Add(time.Second)
	far := time.Date(10000, 1, 1, 0, 0, 0, 0, time.UTC)
	stats := func(params ProfitAndLossParams) func() error {
		return func() error { _, err := service.GetTradingStatistics(ctx, params); return err }
	}
	calls := map[string]func() error{
		"neither":                stats(ProfitAndLossParams{}),
		"window and range":       stats(ProfitAndLossParams{Window: "days_7", Range: &TradingStatisticsRange{StartTime: start}}),
		"no start":               stats(ProfitAndLossParams{Range: &TradingStatisticsRange{}}),
		"start not at midnight":  stats(ProfitAndLossParams{Range: &TradingStatisticsRange{StartTime: start.Add(time.Hour)}}),
		"start outside range":    stats(ProfitAndLossParams{Range: &TradingStatisticsRange{StartTime: far}}),
		"end not at midnight":    stats(ProfitAndLossParams{Range: &TradingStatisticsRange{StartTime: start, EndTime: &notMidnight}}),
		"end equal to the start": stats(ProfitAndLossParams{Range: &TradingStatisticsRange{StartTime: start, EndTime: &same}}),
		"end before the start":   stats(ProfitAndLossParams{Range: &TradingStatisticsRange{StartTime: start, EndTime: &before}}),
		"range on get": func() error {
			_, err := service.Get(ctx, ProfitAndLossParams{Window: "days_7", Range: &TradingStatisticsRange{StartTime: start}})
			return err
		},
	}
	for name, call := range calls {
		var validation *sdkerrors.ValidationError
		if err := call(); !errors.As(err, &validation) {
			t.Errorf("%s: err = %v, want a ValidationError", name, err)
		}
	}
	if len(handler.gets)+len(handler.stats) != 0 {
		t.Fatalf("sent %d reads, %d statistics", len(handler.gets), len(handler.stats))
	}
}
