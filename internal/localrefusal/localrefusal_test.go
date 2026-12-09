package localrefusal

import (
	"testing"

	"github.com/Fabric-Labs/polyester-sdk-go/errors"
	orderv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/orders/v1"
)

func TestOrderPicksTheRefusalTheAPIAnswers(t *testing.T) {
	first := Field(orderv1.ErrorCode_ERROR_CODE_VALIDATION_ERROR, "first", "a", "r")
	second := Field(orderv1.ErrorCode_ERROR_CODE_VALIDATION_ERROR, "second", "b", "r")
	specific := &errors.ValidationError{Msg: "specific", Code: orderv1.ErrorCode_ERROR_CODE_INVALID_SIDE.String()}
	uncoded := &errors.ValidationError{Msg: "uncoded"}

	var o Order
	if err := o.Check(nil); err != nil || o.Err() != nil {
		t.Fatalf("Check(nil) = %v, Err = %v", err, o.Err())
	}
	if err := o.Check(first); err != nil {
		t.Fatalf("Check(schema) = %v, want nil: the checks go on", err)
	}
	if err := o.Check(second); err != nil || o.Err() != first {
		t.Fatalf("Check(second schema) = %v, Err = %v, want the first kept", err, o.Err())
	}
	if err := o.Check(specific); err != specific {
		t.Fatalf("Check(specific) = %v, want it: a specific code wins", err)
	}
	if err := o.Fail(uncoded); err != first {
		t.Fatalf("Fail(uncoded) = %v, want the schema refusal kept", err)
	}

	var none Order
	if err := none.Fail(uncoded); err != uncoded {
		t.Fatalf("Fail(uncoded) with nothing kept = %v, want it", err)
	}
	var fresh Order
	if err := fresh.Fail(second); err != second {
		t.Fatalf("Fail(schema) = %v, want it kept and returned", err)
	}
	var refuse Order
	refuse.Refuse("msg", "", "rule")
	if got := errors.Violations(refuse.Err()); len(got) != 1 || got[0].FieldPath != "" || got[0].RuleID != "rule" {
		t.Fatalf("Refuse kept %v", got)
	}
}
