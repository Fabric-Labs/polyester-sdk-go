package decode_test

import (
	"math"
	"testing"

	"github.com/Fabric-Labs/polyester-sdk-go/codecs/decode"
	orderv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/orders/v1"
	typev1 "github.com/Fabric-Labs/polyester-sdk-go/gen/polyester/type/v1"
	"github.com/Fabric-Labs/polyester-sdk-go/models"
)

// A fill's trading fee reads signed, positive for a charge and negative for a
// rebate, and its integrator fee nonnegative, both exact to all 128 bits and
// 18 decimals. A recorded fill always has both, a zero fee included.
func TestUserTradeFeeIsSignedAndExact(t *testing.T) {
	for _, tc := range []struct {
		name          string
		fee           *typev1.U128
		rebate        bool
		integrator    *typev1.U128
		wantFee       string
		wantIntegrate string
	}{
		{name: "rebate with an integrator charge", fee: &typev1.U128{Lo: 95_123_450_000_000_000}, rebate: true,
			integrator: &typev1.U128{Lo: 1_000_000_000_000_000}, wantFee: "-0.09512345", wantIntegrate: "0.001"},
		{name: "charge", fee: &typev1.U128{Lo: 2_500_000_000_000_000}, wantFee: "0.0025", wantIntegrate: "0"},
		{name: "settled zero", fee: &typev1.U128{}, integrator: &typev1.U128{}, wantFee: "0", wantIntegrate: "0"},
		{name: "zero left out", wantFee: "0", wantIntegrate: "0"},
		{name: "zero rebate", fee: &typev1.U128{}, rebate: true, wantFee: "0", wantIntegrate: "0"},
		{name: "past 64 bits", fee: &typev1.U128{Hi: 1}, integrator: &typev1.U128{Hi: 1, Lo: 1},
			wantFee: "18.446744073709551616", wantIntegrate: "18.446744073709551617"},
		{name: "every bit of a rebate", fee: &typev1.U128{Hi: math.MaxUint64, Lo: math.MaxUint64}, rebate: true,
			integrator: &typev1.U128{Hi: math.MaxUint64, Lo: math.MaxUint64},
			wantFee:    "-340282366920938463463.374607431768211455", wantIntegrate: "340282366920938463463.374607431768211455"},
	} {
		trade := mustDecoded(decode.UserTradeFromProto(&orderv1.UserTrade{
			SymbolId: 1, MatchId: 77, OrderId: 5, Side: orderv1.Side_SELL, PriceTicks: 1, QtyScaled: 1,
			FeeAsset: orderv1.FeeAsset_QUOTE, FeeAmountE18: tc.fee, FeeIsRebate: tc.rebate, IntegratorFeeAmountE18: tc.integrator,
		}))
		if fee, ok := trade.Fee(); !ok || fee != tc.wantFee {
			t.Errorf("%s: Fee() = %q, %v; want %q, true", tc.name, fee, ok, tc.wantFee)
		}
		if fee, ok := trade.IntegratorFee(); !ok || fee != tc.wantIntegrate {
			t.Errorf("%s: IntegratorFee() = %q, %v; want %q, true", tc.name, fee, ok, tc.wantIntegrate)
		}
	}
}

// A UserTrade without a fee magnitude, one not read from the API, has no fee:
// it is never read as zero.
func TestUserTradeWithoutAFeeHasNone(t *testing.T) {
	for _, trade := range []models.UserTrade{
		{},
		{FeeAmountE18: "-1", IntegratorFeeAmountE18: "-1"},
		{FeeAmountE18: "0.5", IntegratorFeeAmountE18: "x"},
	} {
		if fee, ok := trade.Fee(); ok {
			t.Errorf("%+v: Fee() = %q, want none", trade, fee)
		}
		if fee, ok := trade.IntegratorFee(); ok {
			t.Errorf("%+v: IntegratorFee() = %q, want none", trade, fee)
		}
	}
}
