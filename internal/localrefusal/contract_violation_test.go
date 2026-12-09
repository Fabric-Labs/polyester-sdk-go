package localrefusal

import (
	"reflect"
	"testing"

	"github.com/Fabric-Labs/polyester-sdk-go/errors"
	chainwithdrawv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/chain/withdraw/v1"
	orderv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/orders/v1"
	transferv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/transfer/v1"
	"github.com/Fabric-Labs/polyester-sdk-go/internal/refusalfault"
)

func requireViolation(t *testing.T, name string, err error, msg string, want errors.FieldViolation) {
	t.Helper()
	validation, ok := err.(*errors.ValidationError)
	if !ok {
		t.Fatalf("%s: err = %T %v", name, err, err)
	}
	if validation.Msg != msg {
		t.Errorf("%s: Msg = %q, want the SDK's %q", name, validation.Msg, msg)
	}
	if !reflect.DeepEqual(validation.Violations, []errors.FieldViolation{want}) {
		t.Errorf("%s: Violations = %+v, want %+v", name, validation.Violations, want)
	}
	if !reflect.DeepEqual(validation.Metadata, errors.ViolationMetadata([]errors.FieldViolation{want})) {
		t.Errorf("%s: Metadata = %v, want the violation's", name, validation.Metadata)
	}
}

// A refusal of a contract rule names the API's own violation: the rule ID and
// message protovalidate v1.3.0's native rules (or the contract's CEL rule)
// report, so it compares equal to the API's. Its message stays the SDK's.
func TestFieldNamesTheAPIsViolation(t *testing.T) {
	validation := orderv1.ErrorCode_ERROR_CODE_VALIDATION_ERROR
	for _, tc := range []struct {
		name string
		err  error
		msg  string
		want errors.FieldViolation
	}{
		{"orders max items", Field(orderv1.ErrorCode_ERROR_CODE_CANCEL_SCOPE_TOO_LARGE, "too many symbol_ids", "symbol_ids", "repeated.max_items"),
			"too many symbol_ids", errors.FieldViolation{FieldPath: "symbol_ids", RuleID: "repeated.max_items", Message: "must contain no more than 100 item(s)"}},
		{"orders gt", Field(validation, "symbol_id 0", "trigger.symbol_id", "uint32.gt"),
			"symbol_id 0", errors.FieldViolation{FieldPath: "trigger.symbol_id", RuleID: "uint32.gt", Message: "must be greater than 0"}},
		{"orders CEL on an item", Field(validation, "no key", "items[4]", "batch_cancel_item.key_required"),
			"no key", errors.FieldViolation{FieldPath: "items[4]", RuleID: "batch_cancel_item.key_required", Message: "exactly one of order_id or client_order_id must be set"}},
		// A message rule the API reports at a field keeps that field.
		{"orders CEL reported at a field", Field(orderv1.ErrorCode_ERROR_CODE_CANCEL_ALL_AFTER_TIMEOUT_INVALID, "timeout 5", "timeout_sec", "cancel_all_after.timeout_range"),
			"timeout 5", errors.FieldViolation{FieldPath: "timeout_sec", RuleID: "cancel_all_after.timeout_range", Message: "timeout_sec must be 0 or between 10 and 120"}},
		{"withdraw required", Field(chainwithdrawv1.ErrorCode_ERROR_CODE_INVALID_REQUEST, "payload is required", "payload", "required"),
			"payload is required", errors.FieldViolation{FieldPath: "payload", RuleID: "required", Message: "value is required"}},
		{"withdraw defined only", Field(chainwithdrawv1.ErrorCode_ERROR_CODE_INVALID_REQUEST, "action 9", "payload.action", "enum.defined_only"),
			"action 9", errors.FieldViolation{FieldPath: "payload.action", RuleID: "enum.defined_only", Message: "value must be one of the defined enum values"}},
		{"transfer oneof", Field(transferv1.ErrorCode_ERROR_CODE_INVALID_REQUEST, "no destination", "legs[1].destination", "required"),
			"no destination", errors.FieldViolation{FieldPath: "legs[1].destination", RuleID: "required", Message: "exactly one field is required in oneof"}},
		{"schema", Schema(&errors.ValidationError{Msg: "new_price must be positive"}, "new_price_ticks", "int64.gt"),
			"new_price must be positive", errors.FieldViolation{FieldPath: "new_price_ticks", RuleID: "int64.gt", Message: "must be greater than 0"}},
		{"zero ID", ZeroID(refusalfault.Mark(&errors.ValidationError{Msg: "trigger_id is 0"}, refusalfault.ErrZeroID), "trigger_ids[2]", "fixed64.gt"),
			"trigger_id is 0", errors.FieldViolation{FieldPath: "trigger_ids[2]", RuleID: "fixed64.gt", Message: "must be greater than 0"}},
		{"request ID", RequestID(&errors.ValidationError{Msg: "request_id must be 1 to 64 characters"}, ""),
			"request_id must be 1 to 64 characters", errors.FieldViolation{FieldPath: "request_id", RuleID: "string.min_len", Message: "must be at least 1 characters"}},
		{"request ID pattern", RequestID(&errors.ValidationError{Msg: "bad request_id"}, "a b"),
			"bad request_id", errors.FieldViolation{FieldPath: "request_id", RuleID: "string.pattern", Message: "does not match regex pattern `^[A-Za-z0-9._:/-]+$`"}},
		// Where the requests of a service differ, the refusal names its own.
		{"contract", Contract(transferv1.ErrorCode_ERROR_CODE_INVALID_REQUEST, "request_id too long", &transferv1.GetInternalTransferBatchRequest{}, "request_id", "string.max_len"),
			"request_id too long", errors.FieldViolation{FieldPath: "request_id", RuleID: "string.max_len", Message: "must be at most 39 characters"}},
		{"contract string", ContractString(orderv1.ErrorCode_ERROR_CODE_INVALID_CLIENT_ORDER_ID, "bad client_order_id", &orderv1.BatchCancelOrdersRequest{}, "items[0].client_order_id", "a b", "string.pattern"),
			"bad client_order_id", errors.FieldViolation{FieldPath: "items[0].client_order_id", RuleID: "string.pattern", Message: "does not match regex pattern `^[A-Za-z0-9._:/-]*$`"}},
	} {
		requireViolation(t, tc.name, tc.err, tc.msg, tc.want)
	}
}

// A rule the API's handler checks keeps the SDK's message: one that is no
// contract rule, one Own names, and one whose violation differs between the
// requests of the service.
func TestFieldKeepsTheSDKsMessageOtherwise(t *testing.T) {
	validation := orderv1.ErrorCode_ERROR_CODE_VALIDATION_ERROR
	for _, tc := range []struct {
		name       string
		err        error
		path, rule string
	}{
		{"handler rule", Field(orderv1.ErrorCode_ERROR_CODE_BAD_PRICE, "price must be positive", "order.limit_gtc.price_ticks", "positive"), "order.limit_gtc.price_ticks", "positive"},
		{"own", Own(validation, "orders.create requires order_type 'limit' or 'market'", "order.execution", "required"), "order.execution", "required"},
		{"own schema", OwnSchema(&errors.ValidationError{Msg: "orders.create requires order_type 'limit' or 'market'"}, "order.execution", "required"), "order.execution", "required"},
		{"differs between requests", Field(validation, "too many items", "items", "repeated.max_items"), "items", "repeated.max_items"},
		{"contract without the rule", Contract(validation, "symbol_id 0", &orderv1.CreateOrderRequest{}, "order.symbol_id", "required"), "order.symbol_id", "required"},
	} {
		msg := tc.err.(*errors.ValidationError).Msg
		requireViolation(t, tc.name, tc.err, msg, errors.FieldViolation{FieldPath: tc.path, RuleID: tc.rule, Message: msg})
	}
}

// A refusal of a field some requests of the service carry without the rule
// keeps the SDK's message unless it names its request: it never borrows
// another request's rule.
func TestFieldNeverBorrowsAnotherRequestsRule(t *testing.T) {
	validation := orderv1.ErrorCode_ERROR_CODE_VALIDATION_ERROR
	err := Field(validation, "symbol_id is 0", "symbol_id", "uint32.gt")
	requireViolation(t, "lookup", err, "symbol_id is 0", errors.FieldViolation{FieldPath: "symbol_id", RuleID: "uint32.gt", Message: "symbol_id is 0"})
	err = Contract(validation, "symbol_id is 0", &orderv1.ModifyOrderRequest{}, "symbol_id", "uint32.gt")
	requireViolation(t, "named request", err, "symbol_id is 0", errors.FieldViolation{FieldPath: "symbol_id", RuleID: "uint32.gt", Message: "must be greater than 0"})
}
