package decode

import (
	"testing"

	orderv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/orders/v1"
	"github.com/Fabric-Labs/polyester-sdk-go/models"
)

// A dry run a submit would refuse names the refusal with the same code,
// its cause and its field violations, and the legs it would never place.
func TestARefusedDryRunNamesItsRefusal(t *testing.T) {
	got := DryRunResultFromProto(&orderv1.DryRunResult{
		Rejection: &orderv1.ErrorDetail{
			Code:       orderv1.ErrorCode_ERROR_CODE_INSUFFICIENT_FUNDS,
			CauseCode:  orderv1.ErrorCode_ERROR_CODE_MIN_QTY,
			Violations: []*orderv1.FieldViolation{{FieldPath: "new_qty_scaled", RuleId: "positive", Message: "must be positive"}},
		},
		UnplacedLegs: []*orderv1.DryRunUnplacedLeg{{Leg: orderv1.DryRunTriggerEffect_TRAILING_STOP, Code: orderv1.ErrorCode_ERROR_CODE_BAD_PRICE}},
	})
	if got.Admissible || got.Rejection == nil || got.Rejection.Code != "ERROR_CODE_INSUFFICIENT_FUNDS" || got.Rejection.CauseCode != "ERROR_CODE_MIN_QTY" ||
		len(got.Rejection.Violations) != 1 || got.Rejection.Violations[0].FieldPath != "new_qty_scaled" {
		t.Fatalf("rejection %+v", got.Rejection)
	}
	if len(got.UnplacedLegs) != 1 || got.UnplacedLegs[0] != (models.DryRunUnplacedLeg{Leg: "trailing_stop", Code: "ERROR_CODE_BAD_PRICE"}) {
		t.Fatalf("unplaced legs %+v", got.UnplacedLegs)
	}
	if got.Holds == nil || got.Orders == nil || got.Triggers == nil || got.EndedOrderListIDs == nil || got.MarketChecks == nil {
		t.Fatalf("an empty list reads as [], never null: %+v", got)
	}
	if DryRunResultFromProto(nil) != nil {
		t.Fatal("no dry run result decodes to nil")
	}
}

// A dry run of a resume names the terms the trigger resumes with: its price,
// which a trailing stop has none of, and its order's self-trade prevention
// mode. An exit too small to place an order is named, and an effect this SDK
// does not know is kept as its number.
func TestADryRunNamesAResumesTermsAndAnExitTooSmall(t *testing.T) {
	price := int64(67_000_000_000_000)
	got := DryRunResultFromProto(&orderv1.DryRunResult{Triggers: []*orderv1.DryRunTriggerEffect{
		{TriggerId: 9, Effect: orderv1.DryRunTriggerEffect_RESUMED, TriggerPriceTicks: &price, SelfTradePreventionMode: orderv1.SelfTradePreventionMode_EXPIRE_MAKER},
		{TriggerId: 10, Effect: orderv1.DryRunTriggerEffect_RESUMED, SelfTradePreventionMode: orderv1.SelfTradePreventionMode_EXPIRE_TAKER},
		{TriggerId: 11, Effect: orderv1.DryRunTriggerEffect_ENDS_BELOW_MINIMUM, Leg: orderv1.DryRunTriggerEffect_STOP_LOSS},
		{TriggerId: 12, Effect: orderv1.DryRunTriggerEffect_Effect(99)},
	}}).Triggers
	if len(got) != 4 {
		t.Fatalf("triggers %+v", got)
	}
	if got[0].Effect != "resumed" || got[0].TriggerPrice == nil || got[0].TriggerPrice.Ticks() != price || got[0].SelfTradePreventionMode != "expire_maker" {
		t.Fatalf("resumed stop-loss %+v", got[0])
	}
	if got[1].TriggerPrice != nil || got[1].SelfTradePreventionMode != "expire_taker" {
		t.Fatalf("resumed trailing stop %+v", got[1])
	}
	if got[2].Effect != "ends_below_minimum" || got[2].Leg != "stop_loss" || got[2].TriggerPrice != nil || got[2].SelfTradePreventionMode != "" {
		t.Fatalf("exit too small %+v", got[2])
	}
	if got[3].Effect == "" {
		t.Fatalf("an effect this SDK does not know reads as none: %+v", got[3])
	}
}
