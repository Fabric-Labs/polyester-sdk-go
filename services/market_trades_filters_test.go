package services

import (
	"context"
	"errors"
	"testing"
	"time"

	"connectrpc.com/connect"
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

// GetTradesWith sends ThroughTradeID as given, "0" (an empty page) included,
// with its page token; nil sends none.
func TestGetTradesWithSendsThroughTradeIDWithItsPageToken(t *testing.T) {
	symbol := "BTC-USDT"
	for _, wire := range []string{"binary", "json"} {
		for text, want := range map[string]uint64{"0": 0, "41": 41, "9223372036854775807": 1<<63 - 1} {
			h := &tradesHandler{}
			if _, err := newTradesService(t, h, wire).GetTradesWith(context.Background(), GetTradesParams{
				Symbol: &symbol, ThroughTradeID: &text, PageToken: "next", Limit: 5,
			}); err != nil {
				t.Fatalf("%s/%s: %v", wire, text, err)
			}
			req := h.requests[0]
			if req.ThroughTradeId == nil || req.GetThroughTradeId() != want || req.AfterTradeId != nil || req.GetPageToken() != "next" || req.GetLimit() != 5 {
				t.Fatalf("%s/%s: request %v", wire, text, req)
			}
		}
		h := &tradesHandler{}
		if _, err := newTradesService(t, h, wire).GetTradesWith(context.Background(), GetTradesParams{Symbol: &symbol}); err != nil {
			t.Fatal(err)
		}
		if h.requests[0].ThroughTradeId != nil {
			t.Fatalf("%s: request %v, want no through_trade_id", wire, h.requests[0])
		}
	}
}

func TestGetTradesWithRefusesABadThroughTradeIDBeforeSending(t *testing.T) {
	symbol := "BTC-USDT"
	through, at := "41", time.Unix(1, 0)
	bad := func(id string) GetTradesParams { return GetTradesParams{ThroughTradeID: &id} }
	for name, params := range map[string]GetTradesParams{
		"blank":      bad(""),
		"negative":   bad("-1"),
		"not digits": bad("abc"),
		"too large":  bad("18446744073709551616"),
		"with start": {ThroughTradeID: &through, Start: &at},
		"with end":   {ThroughTradeID: &through, End: &at},
		"with side":  {ThroughTradeID: &through, Side: strPtr("buy")},
	} {
		params.Symbol = &symbol
		h := &tradesHandler{}
		_, err := newTradesService(t, h, "binary").GetTradesWith(context.Background(), params)
		var validation *sdkerrors.ValidationError
		if !errors.As(err, &validation) || len(h.requests) != 0 {
			t.Errorf("%s: err %T %v, requests %d; want *errors.ValidationError and none sent", name, err, err, len(h.requests))
		}
	}
}

// aheadHandler answers GetTrades as the API answers a through_trade_id newer
// than the trades available yet.
type aheadHandler struct{ tradesHandler }

func (h *aheadHandler) GetTrades(context.Context, *connect.Request[market.GetTradesRequest]) (*connect.Response[market.GetTradesResponse], error) {
	return nil, connect.NewError(connect.CodeUnavailable, errors.New("UNAVAILABLE"))
}

func TestGetTradesWithReturnsAThroughTradeIDAheadAsAServerError(t *testing.T) {
	symbol, through := "BTC-USDT", "41"
	_, err := newTradesService(t, &aheadHandler{}, "binary").GetTradesWith(context.Background(), GetTradesParams{Symbol: &symbol, ThroughTradeID: &through})
	var server *sdkerrors.ServerError
	if !errors.As(err, &server) {
		t.Fatalf("err %T %v, want *errors.ServerError", err, err)
	}
}
