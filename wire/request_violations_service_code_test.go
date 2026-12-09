package wire

import (
	"errors"
	"reflect"
	"testing"

	validate "buf.build/gen/go/bufbuild/protovalidate/protocolbuffers/go/buf/validate"
	"connectrpc.com/connect"
	"google.golang.org/protobuf/proto"

	sdkerrors "github.com/Fabric-Labs/polyester-sdk-go/errors"
	withdrawv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/chain/withdraw/v1"
	orderv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/orders/v1"
	transferv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/transfer/v1"
)

// bufViolation is one protovalidate violation on path (field names, an
// index after "[" as in "legs[0]") with ruleID.
func bufViolation(ruleID, message string, path ...string) *validate.Violation {
	elements := make([]*validate.FieldPathElement, 0, len(path))
	for _, name := range path {
		element := &validate.FieldPathElement{FieldName: proto.String(name)}
		if name == "legs[0]" {
			element = &validate.FieldPathElement{FieldName: proto.String("legs"), Subscript: &validate.FieldPathElement_Index{Index: 0}}
		}
		elements = append(elements, element)
	}
	violation := &validate.Violation{RuleId: proto.String(ruleID), Message: proto.String(message)}
	if len(elements) > 0 {
		violation.Field = &validate.FieldPath{Elements: elements}
	}
	return violation
}

// schemaRefusal is a ConnectRPC invalid_argument answer carrying details in
// order: the request validation interceptor's buf.validate.Violations first,
// then whatever the service's error interceptor added.
func schemaRefusal(t *testing.T, details ...proto.Message) error {
	t.Helper()
	connectErr := connect.NewError(connect.CodeInvalidArgument, errors.New("validation error"))
	for _, detail := range details {
		wireDetail, err := connect.NewErrorDetail(detail)
		if err != nil {
			t.Fatal(err)
		}
		connectErr.AddDetail(wireDetail)
	}
	return connectErr
}

// A request validation refusal that also carries a service's ErrorDetail
// reads with the service's code. The field violations are the service
// detail's own when it has any (orders), else the request validation's.
// Without a coded service detail the answer reads as before.
func TestRequestViolationsTakeTheServiceDetailsCode(t *testing.T) {
	keyViolation := bufViolation("string.min_len", "value length must be at least 1 characters", "payload", "idempotency_key")
	legViolation := bufViolation("uint32.gt", "value must be greater than 0", "legs[0]", "asset_id")
	priceViolation := bufViolation("int64.gt", "value must be greater than 0", "new_price_ticks")
	sideViolation := bufViolation("enum.defined_only", "value must be one of the defined enum values", "order", "side")
	timeoutViolation := bufViolation("cancel_all_after.timeout_range", "timeout_sec must be 0 or between 10 and 120")
	clientTriggerViolation := bufViolation("string.min_len", "value length must be at least 1 characters", "client_trigger_id")
	ordersDetail := func(code orderv1.ErrorCode, path, rule, message string) *orderv1.ErrorDetail {
		return &orderv1.ErrorDetail{Code: code, Violations: []*orderv1.FieldViolation{{FieldPath: path, RuleId: rule, Message: message}}}
	}
	// The orders API's request validation lists every violation, and its
	// detail takes the code of the first.
	const (
		uniqueTargets = "each item target must be unique within a batch"
		keyRequired   = "exactly one of order_id or client_order_id must be set"
		minLen1       = "value length must be at least 1 characters"
		required      = "value is required"
	)
	uniqueTargetsViolation := bufViolation("batch_replace_orders.unique_targets", uniqueTargets)
	keyRequiredViolation := bufViolation("cancel_order.key_required", keyRequired)
	emptyClientOrderIDViolation := bufViolation("string.min_len", minLen1, "client_order_id")
	noSideViolation := bufViolation("required", required, "order", "side")
	noSizeViolation := bufViolation("required", required, "order", "sizing")
	for _, tc := range []struct {
		name       string
		err        error
		code       string
		violations []sdkerrors.FieldViolation
	}{
		{
			name:       "withdraw schema refusal",
			err:        schemaRefusal(t, &validate.Violations{Violations: []*validate.Violation{keyViolation}}, &withdrawv1.ErrorDetail{Code: withdrawv1.ErrorCode_ERROR_CODE_INVALID_REQUEST}),
			code:       "ERROR_CODE_INVALID_REQUEST",
			violations: []sdkerrors.FieldViolation{{FieldPath: "payload.idempotency_key", RuleID: "string.min_len", Message: "value length must be at least 1 characters"}},
		},
		{
			name:       "internal transfer schema refusal",
			err:        schemaRefusal(t, &validate.Violations{Violations: []*validate.Violation{legViolation}}, &transferv1.ErrorDetail{Code: transferv1.ErrorCode_ERROR_CODE_INVALID_REQUEST}),
			code:       "ERROR_CODE_INVALID_REQUEST",
			violations: []sdkerrors.FieldViolation{{FieldPath: "legs[0].asset_id", RuleID: "uint32.gt", Message: "value must be greater than 0"}},
		},
		{
			name: "orders schema refusal",
			err: schemaRefusal(t, &validate.Violations{Violations: []*validate.Violation{priceViolation}},
				ordersDetail(orderv1.ErrorCode_ERROR_CODE_VALIDATION_ERROR, "new_price_ticks", "int64.gt", "value must be greater than 0")),
			code:       "ERROR_CODE_VALIDATION_ERROR",
			violations: []sdkerrors.FieldViolation{{FieldPath: "new_price_ticks", RuleID: "int64.gt", Message: "value must be greater than 0"}},
		},
		{
			name: "orders schema refusal with a mapped code",
			err: schemaRefusal(t, &validate.Violations{Violations: []*validate.Violation{sideViolation}},
				ordersDetail(orderv1.ErrorCode_ERROR_CODE_INVALID_SIDE, "order.side", "enum.defined_only", "value must be one of the defined enum values")),
			code:       "ERROR_CODE_INVALID_SIDE",
			violations: []sdkerrors.FieldViolation{{FieldPath: "order.side", RuleID: "enum.defined_only", Message: "value must be one of the defined enum values"}},
		},
		{
			name: "orders message rule named on its field",
			err: schemaRefusal(t, &validate.Violations{Violations: []*validate.Violation{timeoutViolation}},
				ordersDetail(orderv1.ErrorCode_ERROR_CODE_CANCEL_ALL_AFTER_TIMEOUT_INVALID, "timeout_sec", "cancel_all_after.timeout_range", "timeout_sec must be 0 or between 10 and 120")),
			code:       "ERROR_CODE_CANCEL_ALL_AFTER_TIMEOUT_INVALID",
			violations: []sdkerrors.FieldViolation{{FieldPath: "timeout_sec", RuleID: "cancel_all_after.timeout_range", Message: "timeout_sec must be 0 or between 10 and 120"}},
		},
		{
			name: "orders batch replace naming one order twice",
			err: schemaRefusal(t, &validate.Violations{Violations: []*validate.Violation{uniqueTargetsViolation}},
				ordersDetail(orderv1.ErrorCode_ERROR_CODE_VALIDATION_ERROR, "", "batch_replace_orders.unique_targets", uniqueTargets)),
			code:       "ERROR_CODE_VALIDATION_ERROR",
			violations: []sdkerrors.FieldViolation{{FieldPath: "", RuleID: "batch_replace_orders.unique_targets", Message: uniqueTargets}},
		},
		{
			name: "orders cancel with a blank client order ID key",
			err: schemaRefusal(t, &validate.Violations{Violations: []*validate.Violation{keyRequiredViolation, emptyClientOrderIDViolation}},
				&orderv1.ErrorDetail{Code: orderv1.ErrorCode_ERROR_CODE_VALIDATION_ERROR, Violations: []*orderv1.FieldViolation{
					{FieldPath: "", RuleId: "cancel_order.key_required", Message: keyRequired},
					{FieldPath: "client_order_id", RuleId: "string.min_len", Message: minLen1},
				}}),
			code: "ERROR_CODE_VALIDATION_ERROR",
			violations: []sdkerrors.FieldViolation{
				{FieldPath: "", RuleID: "cancel_order.key_required", Message: keyRequired},
				{FieldPath: "client_order_id", RuleID: "string.min_len", Message: minLen1},
			},
		},
		{
			name: "orders preview without a side",
			err: schemaRefusal(t, &validate.Violations{Violations: []*validate.Violation{noSideViolation}},
				ordersDetail(orderv1.ErrorCode_ERROR_CODE_INVALID_SIDE, "order.side", "required", required)),
			code:       "ERROR_CODE_INVALID_SIDE",
			violations: []sdkerrors.FieldViolation{{FieldPath: "order.side", RuleID: "required", Message: required}},
		},
		{
			name: "orders preview without a side or a size",
			err: schemaRefusal(t, &validate.Violations{Violations: []*validate.Violation{noSizeViolation, noSideViolation}},
				&orderv1.ErrorDetail{Code: orderv1.ErrorCode_ERROR_CODE_VALIDATION_ERROR, Violations: []*orderv1.FieldViolation{
					{FieldPath: "order.sizing", RuleId: "required", Message: required},
					{FieldPath: "order.side", RuleId: "required", Message: required},
				}}),
			code: "ERROR_CODE_VALIDATION_ERROR",
			violations: []sdkerrors.FieldViolation{
				{FieldPath: "order.sizing", RuleID: "required", Message: required},
				{FieldPath: "order.side", RuleID: "required", Message: required},
			},
		},
		{
			name: "trigger read filter refusal",
			err: schemaRefusal(t, &validate.Violations{Violations: []*validate.Violation{clientTriggerViolation}},
				&orderv1.ErrorDetail{Code: orderv1.ErrorCode_ERROR_CODE_CLIENT_TRIGGER_ID_INVALID}),
			code:       "ERROR_CODE_CLIENT_TRIGGER_ID_INVALID",
			violations: []sdkerrors.FieldViolation{{FieldPath: "client_trigger_id", RuleID: "string.min_len", Message: "value length must be at least 1 characters"}},
		},
		{
			name:       "request violations alone",
			err:        schemaRefusal(t, &validate.Violations{Violations: []*validate.Violation{legViolation}}),
			code:       "invalid_argument",
			violations: []sdkerrors.FieldViolation{{FieldPath: "legs[0].asset_id", RuleID: "uint32.gt", Message: "value must be greater than 0"}},
		},
		{
			name:       "request violations and a service detail with no code",
			err:        schemaRefusal(t, &validate.Violations{Violations: []*validate.Violation{legViolation}}, &transferv1.ErrorDetail{}),
			code:       "invalid_argument",
			violations: []sdkerrors.FieldViolation{{FieldPath: "legs[0].asset_id", RuleID: "uint32.gt", Message: "value must be greater than 0"}},
		},
	} {
		mapped := MapConnectError(tc.err)
		var validation *sdkerrors.ValidationError
		if !errors.As(mapped, &validation) {
			t.Errorf("%s: mapped = %T %v, want a *ValidationError", tc.name, mapped, mapped)
			continue
		}
		if validation.Code != tc.code {
			t.Errorf("%s: Code = %q, want %q", tc.name, validation.Code, tc.code)
		}
		if !reflect.DeepEqual(validation.Violations, tc.violations) {
			t.Errorf("%s: Violations = %+v, want %+v", tc.name, validation.Violations, tc.violations)
		}
		if !reflect.DeepEqual(validation.Metadata, sdkerrors.ViolationMetadata(tc.violations)) {
			t.Errorf("%s: Metadata = %v, want the violations'", tc.name, validation.Metadata)
		}
	}
}
