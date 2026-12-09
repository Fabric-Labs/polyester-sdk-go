package localrefusal

import (
	"reflect"
	"testing"

	"connectrpc.com/connect"

	"github.com/Fabric-Labs/polyester-sdk-go/errors"
	guardv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/chain/guard/v1"
)

// ContractAll lists every rule's violation in the order given, each with the
// API's rule ID and text, under the first rule's message; a rule the request
// does not have keeps its own sentence.
func TestContractAllListsEveryViolationInOrder(t *testing.T) {
	req := &guardv1.BatchSignProtectedActionsRequest{}
	err := ContractAll(connect.CodeInvalidArgument, req, []Rule{
		{Msg: "too many", Path: "actions", ID: "repeated.max_items"},
		{Msg: "actions[0]: action is required", Path: "actions[0].action", ID: "required"},
		{Msg: "no such rule", Path: "actions[1].nope", ID: "required"},
	})
	if err.Msg != "too many" || err.Code != "invalid_argument" {
		t.Fatalf("refusal = %+v", err)
	}
	want := []errors.FieldViolation{
		{FieldPath: "actions", RuleID: "repeated.max_items", Message: "must contain no more than 20 item(s)"},
		{FieldPath: "actions[0].action", RuleID: "required", Message: "value is required"},
		{FieldPath: "actions[1].nope", RuleID: "required", Message: "no such rule"},
	}
	if !reflect.DeepEqual(err.Violations, want) {
		t.Fatalf("Violations = %+v\nwant         %+v", err.Violations, want)
	}
	if !reflect.DeepEqual(err.Metadata, errors.ViolationMetadata(want)) {
		t.Fatalf("Metadata = %+v", err.Metadata)
	}
}
