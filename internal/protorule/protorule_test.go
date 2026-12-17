package protorule

import (
	"testing"
	"time"

	"buf.build/gen/go/bufbuild/protovalidate/protocolbuffers/go/buf/validate"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protodesc"
	"google.golang.org/protobuf/reflect/protoregistry"
	"google.golang.org/protobuf/types/descriptorpb"
	"google.golang.org/protobuf/types/dynamicpb"
	"google.golang.org/protobuf/types/known/timestamppb"

	chainwithdrawv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/chain/withdraw/v1"
	orderv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/orders/v1"
	transferv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/transfer/v1"
	triggersv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/triggers/v1"
)

// The violations protovalidate v1.3.0's native rules report for the
// contract's fields, as the API sends them: each rule ID and message is the
// API's own answer for that field.
func TestViolationIsTheAPIsOwn(t *testing.T) {
	for _, tc := range []struct {
		msg          proto.Message
		path, rule   string
		ruleID, text string
	}{
		{&orderv1.ModifyOrderRequest{}, "client_order_id", "string.max_len", "string.max_len", "must be at most 36 characters"},
		{&orderv1.ModifyOrderRequest{}, "request_id", "string.pattern", "string.pattern", "does not match regex pattern `^[A-Za-z0-9._:/-]+$`"},
		{&orderv1.ModifyOrderRequest{}, "request_id", "string.min_len", "string.min_len", "must be at least 1 characters"},
		{&orderv1.ModifyOrderRequest{}, "key", "required", "required", "exactly one field is required in oneof"},
		{&orderv1.CancelAllOrdersRequest{}, "symbol_ids", "repeated.max_items", "repeated.max_items", "must contain no more than 100 item(s)"},
		{&triggersv1.CreateTriggerRequest{}, "trigger.client_trigger_id", "string.max_bytes", "string.max_bytes", "must be at most 36 bytes"},
		{&triggersv1.CreateTriggerRequest{}, "trigger.qty_scaled", "int64.gt", "int64.gt", "must be greater than 0"},
		// A field with both bounds names the rule of both.
		{&triggersv1.CreateTriggerRequest{}, "trigger.ladder.range.levels", "int32.gte", "int32.gte_lte", "must be greater than or equal to 2 and less than or equal to 100"},
		{&triggersv1.CreateTriggerRequest{}, "trigger.trailing_stop.max_slippage_bps", "int32.gt", "int32.gt_lte", "must be greater than 0 and less than or equal to 10000"},
		{&triggersv1.CreateOcoRequest{}, "oco.client_list_id", "string.max_len", "string.max_len", "must be at most 36 characters"},
		{&triggersv1.BatchCancelTriggersRequest{}, "trigger_ids[3]", "fixed64.gt", "fixed64.gt", "must be greater than 0"},
		{&chainwithdrawv1.CreateTradingWithdrawRequest{}, "payload", "required", "required", "value is required"},
		{&chainwithdrawv1.CreateTradingWithdrawRequest{}, "payload.action", "enum.defined_only", "enum.defined_only", "value must be one of the defined enum values"},
		{&chainwithdrawv1.CreateTradingWithdrawRequest{}, "payload_signature", "bytes.min_len", "bytes.min_len", "must be at least 1 bytes"},
		{&transferv1.BatchCreateInternalTransfersRequest{}, "legs", "repeated.min_items", "repeated.min_items", "must contain at least 1 item(s)"},
		{&transferv1.GetInternalTransferBatchRequest{}, "", "message.oneof", "message.oneof", "one of request_id, idempotency_key must be set"},
		// Custom CEL rules: the contract's message, on the request, on an
		// item and on a message field.
		{&orderv1.CancelOrderRequest{}, "", "cancel_order.key_required", "cancel_order.key_required", "exactly one of order_id or client_order_id must be set"},
		{&orderv1.BatchCancelOrdersRequest{}, "items[2]", "batch_cancel_item.key_required", "batch_cancel_item.key_required", "exactly one of order_id or client_order_id must be set"},
		{&orderv1.ModifyOrderRequest{}, "new_attached_risk", "risk_policy.oco_requires_tp_and_one_stop", "risk_policy.oco_requires_tp_and_one_stop", "oco requires take_profit and exactly one stop leg (stop_loss or trailing_stop)"},
	} {
		ruleID, text, ok := Violation(tc.msg, tc.path, tc.rule)
		if !ok || ruleID != tc.ruleID || text != tc.text {
			t.Errorf("%T %s %s = (%q, %q, %v), want (%q, %q)", tc.msg, tc.path, tc.rule, ruleID, text, ok, tc.ruleID, tc.text)
		}
	}
}

// A rule the field does not have names no violation.
func TestViolationOfAnAbsentRuleIsNone(t *testing.T) {
	for _, tc := range []struct {
		msg        proto.Message
		path, rule string
	}{
		{&orderv1.CreateOrderRequest{}, "order.symbol_id", "required"},
		{&orderv1.CreateOrderRequest{}, "order.client_order_id", "string.min_len"},
		{&orderv1.ModifyOrderRequest{}, "no_such_field", "required"},
		{&orderv1.ModifyOrderRequest{}, "symbol_id", "uint32.lt"},
		{&orderv1.ModifyOrderRequest{}, "symbol_id", "int64.gt"},
		// symbol_id > 0 has gt, not gte: a bound is named exactly, never
		// by a prefix of another.
		{&orderv1.ModifyOrderRequest{}, "symbol_id", "uint32.gte"},
		{&orderv1.ModifyOrderRequest{}, "symbol_id", "uint32.gt_lte"},
		{&triggersv1.CreateTriggerRequest{}, "trigger.ladder.range.levels", "int32.lt"},
		{&orderv1.ModifyOrderRequest{}, "", "no_such_rule"},
	} {
		if ruleID, text, ok := Violation(tc.msg, tc.path, tc.rule); ok {
			t.Errorf("%T %s %s = (%q, %q), want none", tc.msg, tc.path, tc.rule, ruleID, text)
		}
	}
}

// A refused string names its first broken rule, in protovalidate's order:
// length in characters, then in bytes, then the pattern.
func TestStringViolationNamesTheFirstBrokenRule(t *testing.T) {
	for _, tc := range []struct {
		msg          proto.Message
		path, value  string
		ruleID, text string
	}{
		{&orderv1.ModifyOrderRequest{}, "request_id", "", "string.min_len", "must be at least 1 characters"},
		{&orderv1.ModifyOrderRequest{}, "request_id", "a b", "string.pattern", "does not match regex pattern `^[A-Za-z0-9._:/-]+$`"},
		{&orderv1.ModifyOrderRequest{}, "request_id", string(make([]byte, 65)), "string.max_len", "must be at most 64 characters"},
		// A batch cancel item's client order ID may be empty; a batch
		// replace item's may not, and its length is checked first.
		{&orderv1.BatchCancelOrdersRequest{}, "items[0].client_order_id", "a b", "string.pattern", "does not match regex pattern `^[A-Za-z0-9._:/-]*$`"},
		{&orderv1.BatchReplaceOrdersRequest{}, "items[0].client_order_id", "a b", "string.pattern", "does not match regex pattern `^[A-Za-z0-9._:/-]+$`"},
		{&orderv1.BatchReplaceOrdersRequest{}, "items[0].client_order_id", "", "string.min_len", "must be at least 1 characters"},
		{&triggersv1.CreateTriggerRequest{}, "trigger.client_trigger_id", "ééééééééééééééééééé", "string.max_bytes", "must be at most 36 bytes"},
	} {
		ruleID, text, ok := StringViolation(tc.msg, tc.path, tc.value)
		if !ok || ruleID != tc.ruleID || text != tc.text {
			t.Errorf("%T %s %q = (%q, %q, %v), want (%q, %q)", tc.msg, tc.path, tc.value, ruleID, text, ok, tc.ruleID, tc.text)
		}
	}
	if _, _, ok := StringViolation(&orderv1.ModifyOrderRequest{}, "request_id", "ok-1"); ok {
		t.Error("a request_id that keeps its rules names a violation")
	}
}

// Lookup names a violation only when every request of the packages agrees on
// it.
func TestLookupNeedsEveryRequestToAgree(t *testing.T) {
	orders := []string{"orders.v1", "triggers.v1"}
	if ruleID, text, ok := Lookup(orders, "symbol_ids", "repeated.max_items"); !ok || ruleID != "repeated.max_items" || text != "must contain no more than 100 item(s)" {
		t.Errorf("symbol_ids = (%q, %q, %v)", ruleID, text, ok)
	}
	// 50 items in a batch replace or cancel, 20 in a batch create.
	if _, _, ok := Lookup(orders, "items", "repeated.max_items"); ok {
		t.Error("items repeated.max_items differs between the batch requests, yet named one violation")
	}
	// 39 characters in a batch read, 128 in a transfer read.
	if _, _, ok := Lookup([]string{"transfer.v1"}, "request_id", "string.max_len"); ok {
		t.Error("request_id string.max_len differs between the transfer reads, yet named one violation")
	}
	if ruleID, text, ok := LookupString(orders, "request_id", "a b"); !ok || ruleID != "string.pattern" || text != "does not match regex pattern `^[A-Za-z0-9._:/-]+$`" {
		t.Errorf("request_id = (%q, %q, %v)", ruleID, text, ok)
	}
}

// Lookup never lends a request's rule to another: a rule names a violation
// only when every request of the packages with a field at path carries it,
// so the request a refusal names carries the rule too.
func TestLookupNeverLendsARuleToARequestWithoutIt(t *testing.T) {
	orders := []string{"orders.v1", "triggers.v1"}
	for _, tc := range []struct {
		packages   []string
		path, rule string
		without    string
	}{
		// ModifyOrder, BatchReplaceOrders, CancelAllAfter, GetUserTrades and
		// ListTriggers have symbol_id > 0; CancelOrder, GetOpenOrders,
		// GetOrderHistory, ModifyTrigger and ResumeTrigger have a symbol_id
		// without it.
		{orders, "symbol_id", "uint32.gt", "CancelOrderRequest"},
		{orders, "key", "required", "CancelOrderRequest"},
		{[]string{"transfer.v1"}, "idempotency_key", "string.min_len", "GetInternalTransferBatchRequest"},
		{[]string{"transfer.v1"}, "request_id", "string.pattern", "GetInternalTransferRequest"},
	} {
		if ruleID, text, ok := Lookup(tc.packages, tc.path, tc.rule); ok {
			t.Errorf("%s %s = (%q, %q), yet %s has %s without the rule", tc.path, tc.rule, ruleID, text, tc.without, tc.path)
		}
	}
}

// timestampField is a message whose field "at", a timestamp, carries rules.
func timestampField(t *testing.T, name string, rules *validate.TimestampRules) proto.Message {
	t.Helper()
	field := &validate.FieldRules{}
	field.SetTimestamp(rules)
	options := &descriptorpb.FieldOptions{}
	proto.SetExtension(options, validate.E_Field, field)
	file, err := protodesc.NewFile(&descriptorpb.FileDescriptorProto{
		Name:       proto.String("protorule_test/" + name + ".proto"),
		Package:    proto.String("protorule_test"),
		Dependency: []string{"google/protobuf/timestamp.proto", "buf/validate/validate.proto"},
		Syntax:     proto.String("proto3"),
		MessageType: []*descriptorpb.DescriptorProto{{
			Name: proto.String(name),
			Field: []*descriptorpb.FieldDescriptorProto{{
				Name:     proto.String("at"),
				Number:   proto.Int32(1),
				Label:    descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL.Enum(),
				Type:     descriptorpb.FieldDescriptorProto_TYPE_MESSAGE.Enum(),
				TypeName: proto.String(".google.protobuf.Timestamp"),
				Options:  options,
			}},
		}},
	}, protoregistry.GlobalFiles)
	if err != nil {
		t.Fatal(err)
	}
	return dynamicpb.NewMessage(file.Messages().Get(0))
}

// A timestamp's gt_now and lt_now are rules of their own, as
// protovalidate's predefined CEL rules report them: "must be greater than
// now" and "must be less than now", never a bound of "true", and never
// joined with the other side's bound.
func TestTimestampNowRulesAreTheirOwn(t *testing.T) {
	gtNow := &validate.TimestampRules{}
	gtNow.SetGtNow(true)
	ltNow := &validate.TimestampRules{}
	ltNow.SetLtNow(true)
	gtNowAndLt := &validate.TimestampRules{}
	gtNowAndLt.SetGtNow(true)
	gtNowAndLt.SetLt(timestamppb.New(time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC)))
	for _, tc := range []struct {
		name         string
		rules        *validate.TimestampRules
		rule         string
		ruleID, text string
	}{
		{"AtGtNow", gtNow, "timestamp.gt_now", "timestamp.gt_now", "must be greater than now"},
		{"AtLtNow", ltNow, "timestamp.lt_now", "timestamp.lt_now", "must be less than now"},
		{"AtGtNowAndLt", gtNowAndLt, "timestamp.gt_now", "timestamp.gt_now", "must be greater than now"},
	} {
		ruleID, text, ok := Violation(timestampField(t, tc.name, tc.rules), "at", tc.rule)
		if !ok || ruleID != tc.ruleID || text != tc.text {
			t.Errorf("%s %s = (%q, %q, %v), want (%q, %q)", tc.name, tc.rule, ruleID, text, ok, tc.ruleID, tc.text)
		}
	}
	// lt beside gt_now is a message-valued bound: it names none, and never
	// one joined with gt_now.
	if ruleID, text, ok := Violation(timestampField(t, "AtGtNowLt", gtNowAndLt), "at", "timestamp.lt"); ok {
		t.Errorf("timestamp.lt beside gt_now = (%q, %q), want none", ruleID, text)
	}
	// A now rule the field does not carry names none.
	if ruleID, text, ok := Violation(timestampField(t, "AtGtNowOnly", gtNow), "at", "timestamp.lt_now"); ok {
		t.Errorf("timestamp.lt_now on a gt_now field = (%q, %q), want none", ruleID, text)
	}
}

// An item is named by one bracket pair around a non-empty run of digits:
// "items[0]]", "items[x]" and "items[]" name nothing, on a request whose
// items field does exist.
func TestOnlyADigitIndexNamesAnItem(t *testing.T) {
	orders := []string{"orders.v1", "triggers.v1"}
	for _, path := range []string{"items[0]].client_order_id", "items[x].client_order_id", "items[].client_order_id", "items[0][1].client_order_id", "items0].client_order_id"} {
		if ruleID, text, ok := Violation(&orderv1.BatchReplaceOrdersRequest{}, path, "string.min_len"); ok {
			t.Errorf("Violation %q = (%q, %q), want none", path, ruleID, text)
		}
		if ruleID, text, ok := StringViolation(&orderv1.BatchReplaceOrdersRequest{}, path, "a b"); ok {
			t.Errorf("StringViolation %q = (%q, %q), want none", path, ruleID, text)
		}
		if ruleID, text, ok := Lookup(orders, path, "string.min_len"); ok {
			t.Errorf("Lookup %q = (%q, %q), want none", path, ruleID, text)
		}
	}
	// The well-formed path still names the item's violation.
	if _, _, ok := StringViolation(&orderv1.BatchReplaceOrdersRequest{}, "items[12].client_order_id", "a b"); !ok {
		t.Error("items[12].client_order_id named no violation")
	}
}

// A timestamp's or duration's bound is a message, which the SDK does not
// render as protovalidate's CEL formats it: it names no violation.
func TestAMessageValuedBoundNamesNone(t *testing.T) {
	// expire_at has gt_now and lte.
	if ruleID, text, ok := Violation(&orderv1.LimitGtd{}, "expire_at", "timestamp.lte"); ok {
		t.Errorf("timestamp.lte = (%q, %q), want none", ruleID, text)
	}
	if ruleID, text, ok := Violation(&orderv1.LimitGtd{}, "expire_at", "timestamp.gt_now"); !ok || ruleID != "timestamp.gt_now" || text != "must be greater than now" {
		t.Errorf("timestamp.gt_now = (%q, %q, %v)", ruleID, text, ok)
	}
}

// A path segment that is not a field name or an indexed field name, such as
// "x]", names nothing: never a panic.
func TestMalformedPathsNameNothing(t *testing.T) {
	orders := []string{"orders.v1", "triggers.v1"}
	for _, path := range []string{"x]", "]", "symbol_ids]", "items]", "items[0]]", "trigger.levels]", "request_id]"} {
		if ruleID, text, ok := Violation(&orderv1.ModifyOrderRequest{}, path, "required"); ok {
			t.Errorf("Violation %q = (%q, %q), want none", path, ruleID, text)
		}
		if ruleID, text, ok := StringViolation(&orderv1.ModifyOrderRequest{}, path, "a b"); ok {
			t.Errorf("StringViolation %q = (%q, %q), want none", path, ruleID, text)
		}
		if ruleID, text, ok := Lookup(orders, path, "repeated.max_items"); ok {
			t.Errorf("Lookup %q = (%q, %q), want none", path, ruleID, text)
		}
		if ruleID, text, ok := LookupString(orders, path, "a b"); ok {
			t.Errorf("LookupString %q = (%q, %q), want none", path, ruleID, text)
		}
	}
}
