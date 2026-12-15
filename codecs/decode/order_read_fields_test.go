package decode_test

import (
	"encoding/json"
	"reflect"
	"testing"

	"github.com/Fabric-Labs/polyester-sdk-go/codecs/decode"
	orderv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/orders/v1"
	"github.com/Fabric-Labs/polyester-sdk-go/models"
	"github.com/Fabric-Labs/polyester-sdk-go/publicid"
)

// orderReadPaths decodes one order through every typed order read: GetOrder,
// open orders, order history and the private order stream.
func orderReadPaths(msg *orderv1.Order) map[string]models.Order {
	return map[string]models.Order{
		"GetOrder":     *mustReply(decode.GetOrderFromProto(&orderv1.GetOrderResponse{Order: msg})).Order,
		"open orders":  mustReply(decode.OrdersListFromOpen(&orderv1.GetOpenOrdersResponse{Orders: []*orderv1.Order{msg}})).Orders[0],
		"history":      mustReply(decode.OrdersListFromHistory(&orderv1.GetOrderHistoryResponse{Orders: []*orderv1.Order{msg}})).Orders[0],
		"order stream": mustDecoded(decode.OrdersFromProto([]*orderv1.Order{msg}))[0],
	}
}

func orderJSON(t *testing.T, order models.Order) map[string]any {
	t.Helper()
	raw, err := json.Marshal(order)
	if err != nil {
		t.Fatal(err)
	}
	var out map[string]any
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatal(err)
	}
	return out
}

func uint64Ptr(v uint64) *uint64 { return &v }

// Order reads keep the terminal time, origin and MARKET slippage protection
// the server sends, and omit each one the server leaves unset.
func TestOrderReadsKeepTerminalTimeOriginAndMarketSlippage(t *testing.T) {
	cases := []struct {
		name string
		msg  *orderv1.Order
		want map[string]any
	}{
		{
			name: "filled TWAP child with bps slippage",
			msg: &orderv1.Order{
				OrderId: 11, SymbolId: 1, Status: orderv1.OrderStatus_FILLED,
				OrderType:    orderv1.OrderType_MARKET,
				CreatedTsNs:  1_700_000_000_000_000_000,
				TerminalTsNs: 1_700_000_000_250_000_000,
				Origin: &orderv1.OrderOrigin{
					Scope:       orderv1.OrderOriginScope_STANDALONE_TRIGGER,
					TriggerType: orderv1.OrderTriggerType_TWAP,
					TriggerId:   uint64Ptr(77),
					ChildSeq:    3,
				},
				MarketMaxSlippageBps: 100,
			},
			want: map[string]any{
				"terminal_ts_ns": "1700000000250000000",
				"origin": map[string]any{
					"scope":        "standalone_trigger",
					"trigger_type": "twap",
					"trigger_id":   publicid.Format(publicid.Trigger, 77),
					"child_seq":    float64(3),
				},
				"market_max_slippage_bps": float64(100),
			},
		},
		{
			name: "attached-risk market child with a tick cap",
			msg: &orderv1.Order{
				OrderId: 12, SymbolId: 1, Status: orderv1.OrderStatus_CANCELED,
				OrderType:    orderv1.OrderType_MARKET,
				TerminalTsNs: 1_700_000_001_000_000_000,
				Origin: &orderv1.OrderOrigin{
					Scope:         orderv1.OrderOriginScope_ATTACHED_RISK,
					TriggerType:   orderv1.OrderTriggerType_STOP_LOSS,
					TriggerId:     uint64Ptr(78),
					ParentOrderId: uint64Ptr(10),
				},
				MarketClientRefPriceTicks: 50_000_000_000,
				MarketMaxSlippageTicks:    2_500_000,
			},
			want: map[string]any{
				"terminal_ts_ns": "1700000001000000000",
				"origin": map[string]any{
					"scope":           "attached_risk",
					"trigger_type":    "stop_loss",
					"trigger_id":      publicid.Format(publicid.Trigger, 78),
					"parent_order_id": publicid.Format(publicid.Order, 10),
				},
				"market_client_ref_price": map[string]any{"ticks": float64(50_000_000_000)},
				"market_max_slippage":     map[string]any{"ticks": float64(2_500_000)},
			},
		},
		{
			name: "slice of a Swap",
			msg: &orderv1.Order{
				OrderId: 15, SymbolId: 1, Status: orderv1.OrderStatus_FILLED,
				TerminalTsNs: 1_700_000_003_000_000_000,
				Origin: &orderv1.OrderOrigin{
					Scope:  orderv1.OrderOriginScope_SWAP,
					SwapId: uint64Ptr(0x7fff_ffff_ffff_fff1),
				},
			},
			want: map[string]any{
				"terminal_ts_ns": "1700000003000000000",
				"origin": map[string]any{
					"scope":   "swap",
					"swap_id": "swp_NQm6nKp8qEx", // "swp_" and the base58 of 0x7fff_ffff_ffff_fff1
				},
			},
		},
		{
			name: "direct order",
			msg: &orderv1.Order{
				OrderId: 13, SymbolId: 1, Status: orderv1.OrderStatus_FILLED,
				TerminalTsNs: 1_700_000_002_000_000_000,
				Origin:       &orderv1.OrderOrigin{Scope: orderv1.OrderOriginScope_DIRECT},
			},
			want: map[string]any{
				"terminal_ts_ns": "1700000002000000000",
				"origin":         map[string]any{"scope": "direct"},
			},
		},
		{
			name: "open order without any of them",
			msg:  &orderv1.Order{OrderId: 14, SymbolId: 1, Status: orderv1.OrderStatus_WORKING},
			want: map[string]any{},
		},
	}
	keys := []string{
		"terminal_ts_ns", "origin", "market_client_ref_price", "market_max_slippage", "market_max_slippage_bps",
	}
	for _, tc := range cases {
		for path, order := range orderReadPaths(tc.msg) {
			got := orderJSON(t, order)
			for _, key := range keys {
				want, wantOK := tc.want[key]
				value, ok := got[key]
				if ok != wantOK || !reflect.DeepEqual(value, want) {
					t.Errorf("%s via %s: %s=%v (present %v), want %v (present %v)", tc.name, path, key, value, ok, want, wantOK)
				}
			}
		}
	}
}

// A Swap's order names its Swap on every read that decodes an order, the
// private order stream's snapshot and units included, and a scope newer than
// this SDK keeps its number.
func TestOrderOriginNamesItsSwap(t *testing.T) {
	msg := &orderv1.Order{OrderId: 21, SymbolId: 1, Origin: &orderv1.OrderOrigin{Scope: orderv1.OrderOriginScope_SWAP, SwapId: uint64Ptr(42)}}
	read := mustDecoded(decode.OrderFromProto(msg))
	stream := mustDecoded(decode.OrdersFromProto([]*orderv1.Order{msg}))
	for name, origin := range map[string]*models.OrderOrigin{"read": read.Origin, "stream": stream[0].Origin} {
		if origin == nil || origin.Scope != "swap" || origin.SwapID != "swp_j" /* "swp_" and the base58 of 42 */ ||
			origin.TriggerType != "" || origin.TriggerID != "" || origin.ParentOrderID != "" || origin.ChildSeq != 0 {
			t.Fatalf("%s: origin = %+v", name, origin)
		}
	}
	newer := mustDecoded(decode.OrderFromProto(&orderv1.Order{OrderId: 22, SymbolId: 1, Origin: &orderv1.OrderOrigin{Scope: orderv1.OrderOriginScope(9)}}))
	if newer.Origin == nil || newer.Origin.Scope != "unknown(9)" || newer.Origin.SwapID != "" {
		t.Fatalf("newer scope: origin = %+v", newer.Origin)
	}
}
