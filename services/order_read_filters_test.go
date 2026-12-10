package services

import (
	"context"
	stderrors "errors"
	"reflect"
	"testing"

	"google.golang.org/protobuf/proto"

	sdkerrors "github.com/Fabric-Labs/polyester-sdk-go/errors"
	orderv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/orders/v1"
	"github.com/Fabric-Labs/polyester-sdk-go/models"
)

// orderReadCall reads open orders, order history or fills with one set of
// filters from pageToken, returning the request it sent (nil when none) and
// its error.
type orderReadCall func(t *testing.T, pageToken *string) (proto.Message, error)

func sentRequest(captures chan proto.Message) proto.Message {
	select {
	case msg := <-captures:
		return msg
	default:
		return nil
	}
}

func openOrdersCall(opts models.ListOpenOrdersOptions) orderReadCall {
	return func(t *testing.T, pageToken *string) (proto.Message, error) {
		factory, captures := scopeCaptureFactory(t)
		_, err := NewOrdersService(factory, auditCatalog(t), nil, nil, nil, nil, nil).ListOpen(context.Background(), nil, nil, pageToken, nil, false, false, nil, opts)
		return sentRequest(captures), err
	}
}

func orderHistoryCall(symbol *string, symbolID *uint32, opts models.ListOrderHistoryOptions) orderReadCall {
	return func(t *testing.T, pageToken *string) (proto.Message, error) {
		factory, captures := scopeCaptureFactory(t)
		_, err := NewOrdersService(factory, auditCatalog(t), nil, nil, nil, nil, nil).ListHistory(context.Background(), nil, nil, symbol, symbolID, pageToken, 0, false, false, nil, opts)
		return sentRequest(captures), err
	}
}

func userTradesCall(opts models.ListUserTradesOptions) orderReadCall {
	return func(t *testing.T, pageToken *string) (proto.Message, error) {
		factory, captures := scopeCaptureFactory(t)
		_, err := NewTradesService(factory, auditCatalog(t), nil, nil, nil).List(context.Background(), nil, nil, nil, nil, 0, pageToken, nil, opts)
		return sentRequest(captures), err
	}
}

// Each read sends its side, status and markets, on the first page and on a
// continuation page alike, so a page token always travels with the filters it
// is bound to.
func TestOrderReadsSendTheirFilters(t *testing.T) {
	sell, buy, filled, canceled, btc := "sell", "BUY", "FILLED", "canceled", "BTC-USDT"
	for _, tc := range []struct {
		name string
		call orderReadCall
		want map[string]any
	}{
		{"open orders by ID", openOrdersCall(models.ListOpenOrdersOptions{Side: &sell, SymbolIDs: []uint32{1, 7}}),
			map[string]any{"side": orderv1.Side_SELL, "symbol_id": []uint32{1, 7}}},
		{"open orders by name", openOrdersCall(models.ListOpenOrdersOptions{Symbols: []string{btc}}),
			map[string]any{"side": orderv1.Side_SIDE_UNSPECIFIED, "symbol_id": []uint32{1}}},
		{"history", orderHistoryCall(nil, nil, models.ListOrderHistoryOptions{Side: &buy, Status: &filled, SymbolIDs: []uint32{7, 1, 7}}),
			map[string]any{"side": orderv1.Side_BUY, "status": orderv1.OrderStatus_FILLED, "symbol_id": []uint32{7, 1}}},
		{"history by name", orderHistoryCall(nil, nil, models.ListOrderHistoryOptions{Status: &canceled, Symbols: []string{btc}}),
			map[string]any{"status": orderv1.OrderStatus_CANCELED, "symbol_id": []uint32{1}}},
		{"history by one market", orderHistoryCall(&btc, nil, models.ListOrderHistoryOptions{}),
			map[string]any{"status": orderv1.OrderStatus_ORDER_STATUS_UNSPECIFIED, "symbol_id": []uint32{1}}},
		{"fills", userTradesCall(models.ListUserTradesOptions{Side: &sell}),
			map[string]any{"side": orderv1.Side_SELL}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, page := range []*string{nil, new("next-page")} {
				msg, err := tc.call(t, page)
				if msg == nil {
					t.Fatalf("page %v: nothing sent: %v", page, err)
				}
				for field, want := range tc.want {
					var got any
					v := capturedField(msg, field)
					switch want.(type) {
					case orderv1.Side:
						got = orderv1.Side(v.Enum())
					case orderv1.OrderStatus:
						got = orderv1.OrderStatus(v.Enum())
					case []uint32:
						ids := []uint32{}
						for i := range v.List().Len() {
							ids = append(ids, uint32(v.List().Get(i).Uint()))
						}
						got = ids
					}
					if !reflect.DeepEqual(got, want) {
						t.Fatalf("page %v: %s = %v, want %v", page, field, got, want)
					}
				}
				if page != nil && capturedField(msg, "page_token").String() != *page {
					t.Fatalf("page_token not sent with the filters")
				}
			}
		})
	}
}

// A side other than buy or sell, a history status that is not a terminal
// one, a market of 0, more than 100 markets, and markets given both by name
// and by ID, or both one at a time and as a list, are refused before sending.
func TestOrderReadsRefuseBadFiltersBeforeSending(t *testing.T) {
	long, working, btc := "long", "working", "BTC-USDT"
	var tooMany []uint32
	for id := range uint32(101) {
		tooMany = append(tooMany, id+1)
	}
	for _, tc := range []struct {
		name string
		call orderReadCall
		code string
	}{
		{"open orders side", openOrdersCall(models.ListOpenOrdersOptions{Side: &long}), orderv1.ErrorCode_ERROR_CODE_INVALID_SIDE.String()},
		{"history side", orderHistoryCall(nil, nil, models.ListOrderHistoryOptions{Side: &long}), orderv1.ErrorCode_ERROR_CODE_INVALID_SIDE.String()},
		{"fills side", userTradesCall(models.ListUserTradesOptions{Side: &long}), orderv1.ErrorCode_ERROR_CODE_INVALID_SIDE.String()},
		{"history status", orderHistoryCall(nil, nil, models.ListOrderHistoryOptions{Status: &working}), ""},
		{"zero market", openOrdersCall(models.ListOpenOrdersOptions{SymbolIDs: []uint32{1, 0}}), ""},
		{"too many markets", orderHistoryCall(nil, nil, models.ListOrderHistoryOptions{SymbolIDs: tooMany}), ""},
		{"names and IDs", openOrdersCall(models.ListOpenOrdersOptions{Symbols: []string{btc}, SymbolIDs: []uint32{1}}), ""},
		{"one market and a list", orderHistoryCall(&btc, nil, models.ListOrderHistoryOptions{SymbolIDs: []uint32{1}}), ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			msg, err := tc.call(t, nil)
			var validation *sdkerrors.ValidationError
			if !stderrors.As(err, &validation) || (tc.code != "" && validation.Code != tc.code) {
				t.Fatalf("err = %T %v, want a *errors.ValidationError %s", err, err, tc.code)
			}
			if msg != nil {
				t.Fatalf("sent %v, want nothing sent", msg)
			}
		})
	}
}

// The market list is read once, and refused at the 101st distinct market
// without reading further, however long the list is.
func TestOrderReadMarketsStopAtThe101stDistinctMarket(t *testing.T) {
	read := 0
	endless := func(yield func(uint32, error) bool) {
		for id := uint32(1); ; id++ {
			read++
			// Each market twice: repeats are dropped, not counted.
			for range 2 {
				if !yield(id, nil) {
					return
				}
			}
		}
	}
	_, err := distinctMarkets(endless, "orders.ListHistory")
	var validation *sdkerrors.ValidationError
	if !stderrors.As(err, &validation) || validation.Msg != "orders.ListHistory accepts at most 100 markets" {
		t.Fatalf("err = %v, want the 100-market refusal", err)
	}
	if read != 101 {
		t.Fatalf("read %d distinct markets, want to stop at the 101st", read)
	}

	huge := make([]uint32, 250_000)
	for i := range huge {
		huge[i] = uint32(i + 1)
	}
	if msg, err := orderHistoryCall(nil, nil, models.ListOrderHistoryOptions{SymbolIDs: huge})(t, nil); !stderrors.As(err, &validation) || msg != nil {
		t.Fatalf("err = %v, sent %v: want 250000 markets refused before sending", err, msg)
	}
}
