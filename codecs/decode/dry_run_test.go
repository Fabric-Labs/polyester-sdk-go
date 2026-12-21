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
