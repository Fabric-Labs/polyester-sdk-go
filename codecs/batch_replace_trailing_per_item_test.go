package codecs

import (
	"testing"

	"github.com/Fabric-Labs/polyester-sdk-go/models"
)

// A batch replace item's trailing stop with no distance, or with a 10000 bps
// slippage cap, is sent for the API to answer on the item, which knows the
// order's side. A modify still refuses both before sending, and a batch
// replace item still refuses what the wire can't carry or the schema refuses.
func TestBatchReplaceSendsATrailingStopModifyRefuses(t *testing.T) {
	bps := func(v int32) *int32 { return &v }
	for name, trailing := range map[string]models.TrailingStopInput{
		"no distance":         {},
		"a 10000 bps cap":     {DistanceBps: bps(100), MaxSlippageBps: bps(10000)},
		"no distance, capped": {MaxSlippageBps: bps(10000)},
	} {
		t.Run(name, func(t *testing.T) {
			risk := &models.AttachedRiskInput{TrailingStop: &trailing}
			item := models.BatchReplaceItem{Key: models.OrderKeyByID(FormatID(7)), NewAttachedRisk: risk}
			batch, err := BatchReplaceOrdersToProto([]models.BatchReplaceItem{item}, 1, nil, nil, 8, "BTC-USDT")
			if err != nil {
				t.Fatalf("batch replace refused the item before sending: %v", err)
			}
			if batch.GetItems()[0].GetNewAttachedRisk().GetTrailingStop() == nil {
				t.Fatalf("batch replace sent %v", batch.GetItems()[0])
			}
			if _, err := ModifyOrderToProto("BTC-USDT", 1, models.OrderKeyByID(FormatID(7)), nil, nil, nil, nil, risk, false, nil, nil, 8); err == nil {
				t.Fatal("modify sent what it refuses before sending")
			}
		})
	}
	for name, trailing := range map[string]models.TrailingStopInput{
		"two distances":    {DistanceBps: bps(100), DistanceTicks: func(v int64) *int64 { return &v }(5)},
		"a cap over 10000": {DistanceBps: bps(100), MaxSlippageBps: bps(10001)},
		"a cap of 0":       {DistanceBps: bps(100), MaxSlippageBps: bps(0)},
	} {
		t.Run(name, func(t *testing.T) {
			item := models.BatchReplaceItem{Key: models.OrderKeyByID(FormatID(7)), NewAttachedRisk: &models.AttachedRiskInput{TrailingStop: &trailing}}
			if _, err := BatchReplaceOrdersToProto([]models.BatchReplaceItem{item}, 1, nil, nil, 8, "BTC-USDT"); err == nil {
				t.Fatal("batch replace sent what it refuses before sending")
			}
		})
	}
}
