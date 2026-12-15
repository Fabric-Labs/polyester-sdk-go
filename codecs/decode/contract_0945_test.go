package decode_test

import (
	"testing"

	"google.golang.org/protobuf/proto"

	"github.com/Fabric-Labs/polyester-sdk-go/codecs/decode"
	orderv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/orders/v1"
	typev1 "github.com/Fabric-Labs/polyester-sdk-go/gen/polyester/type/v1"
	"github.com/Fabric-Labs/polyester-sdk-go/publicid"
)

// An order's self-trade prevention reduction keeps its presence: absent is
// unknown (nil), a present zero is zero, and a quantity names the order's
// pair as its other quantities do. A negative one is refused.
func TestOrderReadsItsSelfTradePreventionReduction(t *testing.T) {
	got, err := decode.OrderFromProto(&orderv1.Order{OrderId: 1, SymbolId: 3})
	if err != nil || got.StpReducedQuantity != nil {
		t.Fatalf("absent = %+v, err %v", got.StpReducedQuantity, err)
	}
	got, err = decode.OrderFromProto(&orderv1.Order{OrderId: 1, SymbolId: 3, StpReducedQuantity: proto.Int64(0)})
	if err != nil || got.StpReducedQuantity == nil || got.StpReducedQuantity.Scaled() != 0 {
		t.Fatalf("zero = %+v, err %v", got.StpReducedQuantity, err)
	}
	got, err = decode.OrderFromProto(&orderv1.Order{OrderId: 1, SymbolId: 3, StpReducedQuantity: proto.Int64(250)})
	if err != nil || got.StpReducedQuantity == nil || got.StpReducedQuantity.Scaled() != 250 ||
		got.StpReducedQuantity.SymbolID() == nil || *got.StpReducedQuantity.SymbolID() != 3 {
		t.Fatalf("250 = %+v, err %v", got.StpReducedQuantity, err)
	}
	// The pair's base scale is attached as to the order's other quantities.
	scaled := decode.ScaleOrder(got, func(symbolID uint32) (int, bool) { return 8, symbolID == 3 })
	if scale := scaled.StpReducedQuantity.Scale(); scale == nil || *scale != 8 {
		t.Fatalf("scaled = %+v", scaled.StpReducedQuantity)
	}
	_, err = decode.OrderFromProto(&orderv1.Order{OrderId: 1, SymbolId: 3, StpReducedQuantity: proto.Int64(-7)})
	requireNegativeQty(t, err, "Order.stp_reduced_quantity", "-7")
}

// A fill of an order placed for an integrator names the integrator's main
// account and its fee, exactly, beside the trading fee; a fill without one
// reads "" and "0".
func TestUserTradeReadsTheIntegratorAndItsFee(t *testing.T) {
	got, err := decode.UserTradeFromProto(&orderv1.UserTrade{
		OrderId:                1,
		SymbolId:               3,
		FeeAmountE18:           &typev1.U128{Lo: 2_500_000_000_000_000},
		IntegratorId:           proto.Uint64(77),
		IntegratorFeeAmountE18: &typev1.U128{Hi: 1, Lo: 5},
	})
	if err != nil {
		t.Fatal(err)
	}
	if got.IntegratorID != publicid.Format(publicid.Account, 77) || got.IntegratorFeeAmountE18 != "18446744073709551621" ||
		got.FeeAmountE18 != "2500000000000000" {
		t.Fatalf("got %+v", got)
	}
	plain, err := decode.UserTradeFromProto(&orderv1.UserTrade{OrderId: 1, SymbolId: 3})
	if err != nil || plain.IntegratorID != "" || plain.IntegratorFeeAmountE18 != "0" {
		t.Fatalf("plain = %+v, err %v", plain, err)
	}
}
