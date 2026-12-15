package codecs

import (
	stderrors "errors"
	"reflect"
	"strings"
	"testing"

	"github.com/Fabric-Labs/polyester-sdk-go/errors"
	"github.com/Fabric-Labs/polyester-sdk-go/models"
)

// A refusal of a whole batch replace request, the SDK's own check before
// sending included, names a batch item's field under its index (items[i]),
// as the contract's FieldViolation.field_path says and as the Rust SDK names
// it. A modify has no items and names the field alone.
func TestBatchReplaceRefusalNamesTheItemIndex(t *testing.T) {
	valid := models.BatchReplaceItem{Key: models.OrderKeyByID(ordID(100)), NewPrice: ptr(models.PriceFromDecimal("185"))}
	belowActivation := &models.AttachedRiskInput{TrailingStop: &models.TrailingStopInput{
		DistanceBps:     ptr(int32(150)),
		ActivationPrice: ptr(models.PriceFromDecimal("190")),
		LimitPrice:      ptr(models.PriceFromDecimal("185.5")),
	}}
	bad := models.BatchReplaceItem{Key: models.OrderKeyByID(ordID(101)), NewAttachedRisk: belowActivation}
	_, err := BatchReplaceOrdersToProto([]models.BatchReplaceItem{valid, bad}, 3, nil, ptr("batch-1"), 6)
	violations := errors.Violations(err)
	if len(violations) != 1 || violations[0].FieldPath != "items[1].new_attached_risk.trailing_stop.limit_price_ticks" ||
		violations[0].RuleID != "buy_at_least_activation" {
		t.Fatalf("batch replace violations=%#v (err %v)", violations, err)
	}
	if !strings.Contains(err.Error(), "new_attached_risk.trailing_stop.limit_price must be at least activation_price") {
		t.Fatalf("batch replace err=%v", err)
	}

	both := models.BatchReplaceItem{Key: models.OrderKeyByID(ordID(101)), NewAttachedRisk: belowActivation, ClearAttachedRisk: true}
	_, err = BatchReplaceOrdersToProto([]models.BatchReplaceItem{valid, both}, 3, nil, ptr("batch-1"), 6)
	var validation *errors.ValidationError
	if !stderrors.As(err, &validation) || validation.Msg != "items[1]: set new_attached_risk or clear_attached_risk, not both" {
		t.Fatalf("set and clear err=%v", err)
	}

	// A modify names the field alone.
	_, err = ModifyOrderToProto("SOL-USDT", 3, models.OrderKeyByID(ordID(100)), nil, nil, nil, nil, belowActivation, false, nil, nil, 6)
	if v := errors.Violations(err); len(v) != 1 || v[0].FieldPath != "new_attached_risk.trailing_stop.limit_price_ticks" {
		t.Fatalf("modify violations=%#v", v)
	}
}

// An empty new attached risk on a batch item is refused with its index and
// the same hint a modify gives: clearing risk is ClearAttachedRisk.
func TestBatchReplaceEmptyRiskKeepsTheClearHint(t *testing.T) {
	valid := models.BatchReplaceItem{Key: models.OrderKeyByID(ordID(100)), NewPrice: ptr(models.PriceFromDecimal("185"))}
	empty := models.BatchReplaceItem{Key: models.OrderKeyByID(ordID(101)), NewAttachedRisk: &models.AttachedRiskInput{}}
	_, err := BatchReplaceOrdersToProto([]models.BatchReplaceItem{valid, empty}, 3, nil, ptr("batch-1"), 6)
	var validation *errors.ValidationError
	const want = "items[1]: new_attached_risk requires take_profit and/or a stop leg; to remove the order's attached risk, set ClearAttachedRisk instead"
	if !stderrors.As(err, &validation) || validation.Msg != want {
		t.Fatalf("empty risk err=%v", err)
	}
}

// A batch replace refusal made before sending names the item it refuses: in
// its violation's path (items[i]....) when it names a field, else before its
// message ("items[1]: ..."). The code is kept. One item encoded alone
// (BatchReplaceItemToProto) names no index.
func TestBatchReplaceItemRefusalsNameTheItemIndex(t *testing.T) {
	price := func(v string) *models.PriceInput { p := models.PriceFromDecimal(v); return &p }
	qty := func(v string) *models.QtyInput { q := models.QtyFromDecimal(v); return &q }
	byID := models.OrderKeyByID(ordID(8))
	valid := models.BatchReplaceItem{Key: models.OrderKeyByID(ordID(7)), NewPrice: price("1")}
	for _, tc := range []struct {
		name       string
		item       models.BatchReplaceItem
		code, msg  string
		path, rule string
	}{
		{name: "new price malformed", item: models.BatchReplaceItem{Key: byID, NewPrice: price("abc")},
			msg: "items[1]: new_price must be a valid decimal string"},
		{name: "new price finer than a tick", item: models.BatchReplaceItem{Key: byID, NewPrice: price("1.0000000001")},
			code: "ERROR_CODE_PRICE_TICK_SIZE", msg: "new_price supports at most 9 decimal places: 1.0000000001", path: "items[1].new_price_ticks", rule: "tick_size"},
		{name: "new qty malformed", item: models.BatchReplaceItem{Key: byID, NewQty: qty("abc")},
			msg: "items[1]: new_qty must be a valid decimal string"},
		{name: "new qty finer than the scale", item: models.BatchReplaceItem{Key: byID, NewQty: qty("0.000000001")},
			code: "ERROR_CODE_QTY_STEP_SIZE", msg: "new_qty supports at most 8 decimal places: 0.000000001", path: "items[1].new_qty_scaled", rule: "step_size"},
		{name: "order ID 0", item: models.BatchReplaceItem{Key: models.OrderKeyByID(ordID(0)), NewPrice: price("1")},
			code: "ERROR_CODE_INVALID_ORDER_ID", msg: "order_id must be a non-zero \"ord_\" public ID", path: "items[1].order_id", rule: "fixed64.gt"},
		{name: "order ID not base58", item: models.BatchReplaceItem{Key: models.OrderKeyByID("ord_0OIl"), NewPrice: price("1")},
			code: "ERROR_CODE_INVALID_ORDER_ID", msg: "items[1]: order_id must be a \"ord_\" public ID in canonical base58, as the API writes it (no spaces, no leading 1)"},
		// Refusals that name a field keep their message: the path names the item.
		{name: "new price 0", item: models.BatchReplaceItem{Key: byID, NewPrice: price("0")},
			code: "ERROR_CODE_BAD_PRICE", msg: "new_price must be positive", path: "items[1].new_price_ticks", rule: "int64.gt"},
		{name: "new qty 0", item: models.BatchReplaceItem{Key: byID, NewQty: qty("0")},
			code: "ERROR_CODE_BAD_QTY", msg: "new_qty must be positive", path: "items[1].new_qty_scaled", rule: "int64.gt"},
		{name: "client order ID key malformed", item: models.BatchReplaceItem{Key: models.OrderKeyByClientID("a b"), NewPrice: price("1")},
			code: "ERROR_CODE_INVALID_CLIENT_ORDER_ID", msg: "client_order_id contains invalid characters; allowed: A-Z a-z 0-9 . _ : / -", path: "items[1].client_order_id", rule: "string.pattern"},
		// An attached risk refusal that names no field names the item before
		// a modify's message.
		{name: "new attached risk with no leg", item: models.BatchReplaceItem{Key: byID, NewAttachedRisk: &models.AttachedRiskInput{}},
			msg: "items[1]: new_attached_risk requires take_profit and/or a stop leg; to remove the order's attached risk, set ClearAttachedRisk instead"},
	} {
		_, err := BatchReplaceOrdersToProto([]models.BatchReplaceItem{valid, tc.item}, 1, nil, nil, 8, "BTC-USDT")
		var validation *errors.ValidationError
		if !stderrors.As(err, &validation) {
			t.Errorf("%s: err = %T %v, want a *ValidationError", tc.name, err, err)
			continue
		}
		if validation.Code != tc.code || validation.Msg != tc.msg {
			t.Errorf("%s: (Code, Msg) = (%q, %q), want (%q, %q)", tc.name, validation.Code, validation.Msg, tc.code, tc.msg)
		}
		var want []errors.FieldViolation
		if tc.rule != "" {
			want = []errors.FieldViolation{{FieldPath: tc.path, RuleID: tc.rule, Message: apiViolationText(t, "batch_replace", tc.path, tc.rule, tc.msg)}}
		}
		if !reflect.DeepEqual(validation.Violations, want) {
			t.Errorf("%s: Violations = %+v, want %+v", tc.name, validation.Violations, want)
		}
	}
	// One item alone names no index.
	_, err := BatchReplaceItemToProto(models.BatchReplaceItem{Key: byID, NewPrice: price("abc")}, 8)
	var validation *errors.ValidationError
	if !stderrors.As(err, &validation) || validation.Msg != "new_price must be a valid decimal string" {
		t.Errorf("one item alone: err = %v, want the unprefixed refusal", err)
	}
}
