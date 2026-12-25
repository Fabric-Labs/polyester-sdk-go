package services

import (
	"context"
	"errors"
	"testing"

	sdkerrors "github.com/Fabric-Labs/polyester-sdk-go/errors"
	market "github.com/Fabric-Labs/polyester-sdk-go/gen/marketdata/v1"
)

// GetTradesWith sends the aggressor side filter, on the first page and on a
// continued one; nil sends none.
func TestGetTradesWithSendsTheAggressorSide(t *testing.T) {
	symbol := "BTC-USDT"
	for _, wire := range []string{"binary", "json"} {
		for _, tc := range []struct {
			name string
			side *string
			want market.SideFilter
		}{
			{"none", nil, market.SideFilter_SIDE_UNSPECIFIED},
			{"buy", strPtr("buy"), market.SideFilter_BUY},
			{"sell", strPtr("sell"), market.SideFilter_SELL},
			{"any case", strPtr("SELL"), market.SideFilter_SELL},
		} {
			for _, token := range []string{"", "next"} {
				h := &tradesHandler{}
				if _, err := newTradesService(t, h, wire).GetTradesWith(context.Background(), GetTradesParams{
					Symbol: &symbol, Side: tc.side, PageToken: token,
				}); err != nil {
					t.Fatalf("%s/%s: %v", wire, tc.name, err)
				}
				if len(h.requests) != 1 || h.requests[0].GetSide() != tc.want || h.requests[0].GetPageToken() != token {
					t.Fatalf("%s/%s: requests %v, want one with side %s and page token %q", wire, tc.name, h.requests, tc.want, token)
				}
			}
		}
	}
}

// A side that is not buy or sell, a blank one included, is refused rather
// than read as every print.
func TestGetTradesWithRefusesAnUnknownSideBeforeSending(t *testing.T) {
	symbol := "BTC-USDT"
	for _, side := range []string{"", " ", "both", "none"} {
		h := &tradesHandler{}
		_, err := newTradesService(t, h, "binary").GetTradesWith(context.Background(), GetTradesParams{Symbol: &symbol, Side: &side})
		var validation *sdkerrors.ValidationError
		if !errors.As(err, &validation) || len(h.requests) != 0 {
			t.Errorf("side %q: err %T %v, requests %d; want *errors.ValidationError and none sent", side, err, err, len(h.requests))
		}
	}
}
