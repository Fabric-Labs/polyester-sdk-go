package codecs

import (
	"testing"

	orderv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/orders/v1"
)

// A SELL trailing stop 100% away would trigger at a price of zero: its
// distance is 1 to 9999 bps, refused with TRAILING_DISTANCE_INVALID above
// that, as the API refuses it. A BUY keeps its 10000 bps maximum.
func TestTrailingStopSellDistanceIsBelow100Percent(t *testing.T) {
	sell := triggerCase{kind: "trailing_stop", side: "sell", opts: CreateTriggerOptions{TrailingDistanceBps: refI32(10_000)}}
	requireCode(t, "sell 10000 bps", createCodedTrigger(sell), orderv1.ErrorCode_ERROR_CODE_TRAILING_DISTANCE_INVALID)

	sell.opts.TrailingDistanceBps = refI32(9_999)
	if err := createCodedTrigger(sell); err != nil {
		t.Fatalf("sell 9999 bps: %v", err)
	}
	buy := triggerCase{kind: "trailing_stop", side: "buy", limitPrice: refPrice("70000"), opts: CreateTriggerOptions{TrailingDistanceBps: refI32(10_000)}}
	if err := createCodedTrigger(buy); err != nil {
		t.Fatalf("buy 10000 bps: %v", err)
	}
	buy.opts.TrailingDistanceBps = refI32(10_001)
	requireCode(t, "buy 10001 bps", createCodedTrigger(buy), orderv1.ErrorCode_ERROR_CODE_TRAILING_DISTANCE_INVALID)

	// A modify carries no side: 10000 is sent, and the API refuses it for a
	// SELL trailing stop.
	if _, err := ModifyTriggerToProto("trg_2", 1, "BTC-USDT", nil, ModifyTriggerOptions{TrailingDistanceBps: refI32(10_000)}); err != nil {
		t.Fatalf("modify 10000 bps: %v", err)
	}
}
