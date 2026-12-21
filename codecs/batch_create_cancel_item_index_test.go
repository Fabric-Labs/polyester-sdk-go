package codecs

import (
	stderrors "errors"
	"reflect"
	"testing"

	"github.com/Fabric-Labs/polyester-sdk-go/errors"
	"github.com/Fabric-Labs/polyester-sdk-go/models"
)

// A batch create or batch cancel refusal made before sending names the item
// it refuses: in its violation's path (items[i]....) when it names a field,
// else before its message ("items[1]: ..."). The code is kept. One item
// encoded alone names no index. A batch create item is refused only for what
// can't reach the API as an item; the API answers the rest on the item.
func TestBatchCreateAndCancelItemRefusalsNameTheItemIndex(t *testing.T) {
	one := uint32(1)
	str := func(v string) *string { return &v }
	price := func(v string) *models.PriceInput { p := models.PriceFromDecimal(v); return &p }
	order := func(edit func(*models.CreateOrderRequest)) models.CreateOrderRequest {
		r := models.CreateOrderRequest{SymbolID: &one, Side: "buy", OrderType: "limit", Qty: models.QtyFromDecimal("1"), Price: price("1"), TIF: str("gtc")}
		edit(&r)
		return r
	}
	keep := func(*models.CreateOrderRequest) {}
	create := func(edit func(*models.CreateOrderRequest)) error {
		_, err := BatchCreateOrdersToProto([]models.CreateOrderRequest{order(keep), order(edit)}, nil, nil, 8, 8)
		return err
	}
	cancel := func(key models.OrderKey) error {
		_, err := BatchCancelOrdersToProto([]models.BatchCancelItem{{Key: models.OrderKeyByID(ordID(7))}, {Key: key}}, nil, nil)
		return err
	}
	for _, tc := range []struct {
		name       string
		err        error
		code, msg  string
		path, rule string
	}{
		{name: "create price malformed", err: create(func(r *models.CreateOrderRequest) { r.Price = price("abc") }),
			msg: "items[1]: price must be a valid decimal string"},
		{name: "create price finer than a tick", err: create(func(r *models.CreateOrderRequest) { r.Price = price("1.0000000001") }),
			code: "ERROR_CODE_PRICE_TICK_SIZE", msg: "price supports at most 9 decimal places: 1.0000000001", path: "items[1].limit_gtc.price_ticks", rule: "tick_size"},
		{name: "create qty malformed", err: create(func(r *models.CreateOrderRequest) { r.Qty = models.QtyFromDecimal("abc") }),
			msg: "items[1]: qty must be a valid decimal string"},
		{name: "create qty finer than the scale", err: create(func(r *models.CreateOrderRequest) { r.Qty = models.QtyFromDecimal("1.000000001") }),
			code: "ERROR_CODE_QTY_STEP_SIZE", msg: "qty supports at most 8 decimal places: 1.000000001", path: "items[1].base_qty_scaled", rule: "step_size"},
		{name: "create side label", err: create(func(r *models.CreateOrderRequest) { r.Side = "up" }),
			code: "ERROR_CODE_INVALID_SIDE", msg: "side must be 'buy' or 'sell'", path: "items[1].side", rule: "defined"},
		{name: "create order type label", err: create(func(r *models.CreateOrderRequest) { r.OrderType = "weird" }),
			code: "ERROR_CODE_INVALID_ORDER_TYPE", msg: "items[1]: order_type must be 'limit' or 'market'"},
		{name: "create tif label", err: create(func(r *models.CreateOrderRequest) { r.TIF = str("zzz") }),
			code: "ERROR_CODE_INVALID_TIME_IN_FORCE", msg: "items[1]: tif must be one of 'gtc', 'ioc', 'fok', or 'gtd'"},
		{name: "create market gtc", err: create(func(r *models.CreateOrderRequest) { r.OrderType, r.Price = "market", nil }),
			code: "ERROR_CODE_INVALID_TIME_IN_FORCE", msg: "items[1]: tif='gtc' is only valid for limit orders"},
		{name: "create attached risk with both stop legs", err: create(func(r *models.CreateOrderRequest) {
			r.AttachedRisk = &models.AttachedRiskInput{
				StopLoss:     &models.RiskLegInput{TriggerPrice: models.PriceFromDecimal("1")},
				TrailingStop: &models.TrailingStopInput{DistanceBps: func(v int32) *int32 { return &v }(100)},
			}
		}), msg: "items[1]: attached_risk allows at most one of stop_loss or trailing_stop"},
		{name: "create item sub-account", err: create(func(r *models.CreateOrderRequest) { r.SubAccountID = str("2") }),
			msg: "items[1]: batch_create item sub_account_id is unsupported; use the batch-level subAccountID"},
		// An order ID of 0 is no key: the item's key rule names the item.
		{name: "cancel order ID 0", err: cancel(models.OrderKeyByID(ordID(0))),
			code: "ERROR_CODE_VALIDATION_ERROR", msg: "order_id must be a non-zero \"ord_\" public ID", path: "items[1]", rule: "batch_cancel_item.key_required"},
		{name: "cancel order ID not base58", err: cancel(models.OrderKeyByID("ord_0OIl")),
			code: "ERROR_CODE_INVALID_ORDER_ID", msg: "items[1]: order_id must be a \"ord_\" public ID in canonical base58, as the API writes it (no spaces, no leading 1)"},
		{name: "cancel order ID not canonical", err: cancel(models.OrderKeyByID("ord_1" + FormatID(7))),
			code: "ERROR_CODE_INVALID_ORDER_ID", msg: "items[1]: order_id must be a \"ord_\" public ID in canonical base58, as the API writes it (no spaces, no leading 1)"},
		// Refusals that name a field keep their message: the path names the item.
		{name: "create execution fields without an order type", err: create(func(r *models.CreateOrderRequest) { r.OrderType = "" }),
			code: "ERROR_CODE_VALIDATION_ERROR", msg: "orders.create requires order_type 'limit' or 'market'", path: "items[1].execution", rule: "required"},
		{name: "cancel client order ID key malformed", err: cancel(models.OrderKeyByClientID("a b")),
			code: "ERROR_CODE_INVALID_CLIENT_ORDER_ID", msg: "client_order_id contains invalid characters; allowed: A-Z a-z 0-9 . _ : / -", path: "items[1].client_order_id", rule: "string.pattern"},
	} {
		var validation *errors.ValidationError
		if !stderrors.As(tc.err, &validation) {
			t.Errorf("%s: err = %T %v, want a *ValidationError", tc.name, tc.err, tc.err)
			continue
		}
		if validation.Code != tc.code || validation.Msg != tc.msg {
			t.Errorf("%s: (Code, Msg) = (%q, %q), want (%q, %q)", tc.name, validation.Code, validation.Msg, tc.code, tc.msg)
		}
		var want []errors.FieldViolation
		if tc.rule != "" {
			want = []errors.FieldViolation{{FieldPath: tc.path, RuleID: tc.rule, Message: apiViolationText(t, "", tc.path, tc.rule, tc.msg)}}
		}
		if !reflect.DeepEqual(validation.Violations, want) {
			t.Errorf("%s: Violations = %+v, want %+v", tc.name, validation.Violations, want)
		}
	}
	// One item alone names no index.
	var validation *errors.ValidationError
	if _, err := OrderIntentToProto(order(func(r *models.CreateOrderRequest) { r.Price = price("abc") }), 8, 8); !stderrors.As(err, &validation) || validation.Msg != "price must be a valid decimal string" {
		t.Errorf("one order alone: err = %v, want the unprefixed refusal", err)
	}
	if _, err := BatchCancelItemToProto(models.BatchCancelItem{Key: models.OrderKeyByID(ordID(0))}); !stderrors.As(err, &validation) || validation.Msg != "order_id must be a non-zero \"ord_\" public ID" {
		t.Errorf("one cancel item alone: err = %v, want the unprefixed refusal", err)
	}
}
