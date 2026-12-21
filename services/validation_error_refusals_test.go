package services

import (
	"context"
	"errors"
	"net/http"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/Fabric-Labs/polyester-sdk-go/codecs"
	sdkerrors "github.com/Fabric-Labs/polyester-sdk-go/errors"
	orderv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/orders/v1"
	"github.com/Fabric-Labs/polyester-sdk-go/internal/hardening"
	"github.com/Fabric-Labs/polyester-sdk-go/models"
	"github.com/Fabric-Labs/polyester-sdk-go/publicid"
)

// serviceRefusal is one call the SDK refuses before sending, with the code,
// message and field violation (rule "" for none) it must carry.
type serviceRefusal struct {
	name       string
	call       func() error
	code       orderv1.ErrorCode
	msg        string
	path, rule string
	// scope names the request whose violation text differs from another's
	// at path (see apiViolationText).
	scope string
}

const (
	noSide        = "orders.create requires side 'buy' or 'sell'"
	noSize        = "orders.create requires exactly one of qty, max_quote_debit_scaled or quote_proceeds_scaled"
	noOrderType   = "orders.create requires order_type 'limit' or 'market'"
	uniqueTargets = "batch_replace_orders.unique_targets"
)

// order is a valid limit buy of 0.001 BTC-USDT at 60000, changed by edit
// when it is not nil.
func order(edit func(*models.CreateOrderRequest)) models.CreateOrderRequest {
	symbol := "BTC-USDT"
	price := models.PriceFromDecimal("60000")
	req := models.CreateOrderRequest{Symbol: &symbol, Side: "buy", OrderType: "limit", Price: &price, Qty: models.QtyFromDecimal("0.001")}
	if edit != nil {
		edit(&req)
	}
	return req
}

// newUnreachableServices is an orders and a triggers service whose API
// counts every request it receives in sent and answers none.
func newUnreachableServices(t *testing.T) (*OrdersService, *TriggersService, *atomic.Int64) {
	t.Helper()
	sent := &atomic.Int64{}
	srv := hardening.NewTestServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		sent.Add(1)
		w.WriteHeader(http.StatusInternalServerError)
	}))
	orders, triggers := newServicesFor(t, srv, "binary")
	return orders, triggers, sent
}

func requireServiceRefusals(t *testing.T, sent *atomic.Int64, cases []serviceRefusal) {
	t.Helper()
	for _, tc := range cases {
		before := sent.Load()
		err := tc.call()
		if n := sent.Load() - before; n != 0 {
			t.Errorf("%s: sent %d requests, want none", tc.name, n)
		}
		var validation *sdkerrors.ValidationError
		if !errors.As(err, &validation) {
			t.Errorf("%s: err = %T %v, want a *ValidationError", tc.name, err, err)
			continue
		}
		wantCode := ""
		if tc.code != orderv1.ErrorCode_ERROR_CODE_UNSPECIFIED {
			wantCode = tc.code.String()
		}
		if validation.Code != wantCode || validation.Msg != tc.msg {
			t.Errorf("%s: (Code, Msg) = (%q, %q), want (%q, %q)", tc.name, validation.Code, validation.Msg, wantCode, tc.msg)
		}
		var want []sdkerrors.FieldViolation
		if tc.path != "" || tc.rule != "" {
			want = []sdkerrors.FieldViolation{{FieldPath: tc.path, RuleID: tc.rule, Message: apiViolationText(t, tc.scope, tc.path, tc.rule, tc.msg)}}
		}
		if !reflect.DeepEqual(validation.Violations, want) {
			t.Errorf("%s: Violations = %+v, want %+v", tc.name, validation.Violations, want)
		}
		if want != nil && !reflect.DeepEqual(validation.Metadata, sdkerrors.ViolationMetadata(want)) {
			t.Errorf("%s: Metadata = %v, want the violation's", tc.name, validation.Metadata)
		}
	}
}

// Each refused call carries the API's code, message, field path and rule ID,
// and sends nothing.
func TestServiceRefusalsCarryTheAPIsCodeAndSendNothing(t *testing.T) {
	orders, triggers, sent := newUnreachableServices(t)
	ctx := context.Background()
	byID := models.OrderKeyByID(publicid.Format(publicid.Order, 7))
	zeroID := publicid.Format(publicid.Order, 0)
	price := func(v string) *models.PriceInput {
		p := models.PriceFromDecimal(v)
		return &p
	}
	str := func(v string) *string { return &v }
	ids := make([]uint32, 101)
	for i := range ids {
		ids[i] = uint32(i + 1)
	}
	allTypes := []string{"stop_loss", "take_profit", "trailing_stop", "twap", "ladder", "pov"}
	const (
		validation  = orderv1.ErrorCode_ERROR_CODE_VALIDATION_ERROR
		zeroTrigger = "trigger_id must be a non-zero \"trg_\" public ID"
		badReqID    = "request_id contains invalid characters; allowed: A-Z a-z 0-9 . _ : / -"
	)
	requireServiceRefusals(t, sent, []serviceRefusal{
		{name: "orders.modify without a patch", call: func() error {
			_, err := orders.ModifyWith(ctx, nil, ModifyParams{Symbol: "BTC-USDT", Key: byID})
			return err
		}, code: validation, msg: "modify requires new_price, new_qty, new_attached_risk, and/or clear_attached_risk", rule: "modify_order.patch_required"},
		{name: "orders.modify new_price 0", call: func() error {
			_, err := orders.ModifyWith(ctx, nil, ModifyParams{Symbol: "BTC-USDT", Key: byID, NewPrice: price("0")})
			return err
		}, code: orderv1.ErrorCode_ERROR_CODE_BAD_PRICE, msg: "new_price must be positive", path: "new_price_ticks", rule: "int64.gt"},
		{name: "orders.modify order_id 0", call: func() error {
			_, err := orders.ModifyWith(ctx, nil, ModifyParams{Symbol: "BTC-USDT", Key: models.OrderKeyByID(zeroID), NewPrice: price("1")})
			return err
		}, code: orderv1.ErrorCode_ERROR_CODE_INVALID_ORDER_ID, msg: "order_id must be a non-zero \"ord_\" public ID", path: "order_id", rule: "fixed64.gt"},
		{name: "orders.modify order_id not base58", call: func() error {
			_, err := orders.ModifyWith(ctx, nil, ModifyParams{Symbol: "BTC-USDT", Key: models.OrderKeyByID("ord_0"), NewPrice: price("1")})
			return err
		}, code: orderv1.ErrorCode_ERROR_CODE_INVALID_ORDER_ID, msg: "order_id must be a \"ord_\" public ID in canonical base58, as the API writes it (no spaces, no leading 1)"},
		{name: "orders.cancel without a key", call: func() error {
			_, err := orders.Cancel(ctx, nil, models.OrderKey{}, nil, nil, nil)
			return err
		}, code: validation, msg: "cancel requires an OrderKey (OrderKeyByID or OrderKeyByClientID)", rule: "cancel_order.key_required"},
		{name: "orders.batch_cancel of no items", call: func() error {
			_, err := orders.BatchCancel(ctx, nil, nil, nil, nil)
			return err
		}, code: validation, msg: "batch_cancel requires at least one item", path: "items", rule: "repeated.min_items"},
		{name: "orders.batch_replace item without a key", call: func() error {
			_, err := orders.BatchReplace(ctx, nil, []models.BatchReplaceItem{{NewPrice: price("1")}}, "BTC-USDT", nil, nil)
			return err
		}, code: validation, msg: "each batch item requires an OrderKey (OrderKeyByID or OrderKeyByClientID)", path: "items[0].key", rule: "required"},
		// An order without a side, a size or an order type, as CreateOrder
		// answers it; a preview and a batch create item share its checks.
		{name: "orders.create without a side", call: func() error {
			_, err := orders.Create(ctx, order(func(r *models.CreateOrderRequest) { r.Side = "" }), nil)
			return err
		}, code: orderv1.ErrorCode_ERROR_CODE_INVALID_SIDE, msg: noSide, path: "order.side", rule: "required"},
		{name: "orders.create without a size", call: func() error {
			_, err := orders.Create(ctx, order(func(r *models.CreateOrderRequest) { r.Qty = models.QtyInput{} }), nil)
			return err
		}, code: validation, msg: noSize, path: "order.sizing", rule: "required"},
		{name: "orders.create without an order type", call: func() error {
			_, err := orders.Create(ctx, order(func(r *models.CreateOrderRequest) { r.OrderType = "" }), nil)
			return err
		}, code: validation, msg: noOrderType, path: "order.execution", rule: "required"},
		{name: "orders.create order type label", call: func() error {
			_, err := orders.Create(ctx, order(func(r *models.CreateOrderRequest) { r.OrderType = "stop" }), nil)
			return err
		}, code: orderv1.ErrorCode_ERROR_CODE_INVALID_ORDER_TYPE, msg: "order_type must be 'limit' or 'market'"},
		{name: "orders.preview without a side", call: func() error {
			_, err := orders.Preview(ctx, order(func(r *models.CreateOrderRequest) { r.Side = "" }), nil)
			return err
		}, code: orderv1.ErrorCode_ERROR_CODE_INVALID_SIDE, msg: noSide, path: "order.side", rule: "required"},
		{name: "orders.preview without a size", call: func() error {
			_, err := orders.Preview(ctx, order(func(r *models.CreateOrderRequest) { r.Qty = models.QtyInput{} }), nil)
			return err
		}, code: validation, msg: noSize, path: "order.sizing", rule: "required"},
		{name: "orders.preview without an order type", call: func() error {
			_, err := orders.Preview(ctx, order(func(r *models.CreateOrderRequest) { r.OrderType = "" }), nil)
			return err
		}, code: validation, msg: noOrderType, path: "order.execution", rule: "required"},
		// A batch create item without a side is sent, for the API to answer
		// on the item; one with a price and no order type can't be.
		{name: "orders.batch_create item with a price and no order type", call: func() error {
			_, err := orders.BatchCreate(ctx, nil, []models.CreateOrderRequest{order(nil), order(func(r *models.CreateOrderRequest) { r.OrderType = "" })}, nil, nil, nil)
			return err
		}, code: validation, msg: noOrderType, path: "items[1].execution", rule: "required"},
		{name: "orders.batch_replace same order twice", call: func() error {
			_, err := orders.BatchReplace(ctx, nil, []models.BatchReplaceItem{{Key: byID, NewPrice: price("1")}, {Key: byID, NewPrice: price("2")}}, "BTC-USDT", nil, nil)
			return err
		}, code: validation, msg: `each batch_replace item must target a different order: items[0] and items[1] both target order_id "` + publicid.Format(publicid.Order, 7) + `"`, rule: uniqueTargets},
		{name: "orders.batch_create request_id", call: func() error {
			one := uint32(1)
			_, err := orders.BatchCreate(ctx, nil, []models.CreateOrderRequest{{SymbolID: &one, Side: "buy", OrderType: "market", Qty: models.QtyFromDecimal("0.001")}}, nil, nil, str("a b"))
			return err
		}, code: validation, msg: badReqID, path: "request_id", rule: "format"},
		{name: "orders.cancel_all request_id", call: func() error {
			_, err := orders.CancelAllWith(ctx, nil, CancelAllParams{RequestID: str(" r1")})
			return err
		}, code: validation, msg: "request_id must not have surrounding spaces", path: "request_id", rule: "string.pattern"},
		{name: "orders.cancel_all over 100 symbols", call: func() error {
			_, err := orders.CancelAllWith(ctx, nil, CancelAllParams{SymbolIDs: ids})
			return err
		}, code: orderv1.ErrorCode_ERROR_CODE_CANCEL_SCOPE_TOO_LARGE, msg: "orders.cancel_all accepts at most 100 symbol_ids", path: "symbol_ids", rule: "repeated.max_items"},
		{name: "orders.cancel_all_after timeout", call: func() error {
			_, err := orders.CancelAllAfterWith(ctx, nil, CancelAllAfterParams{TimeoutSec: 5})
			return err
		}, code: orderv1.ErrorCode_ERROR_CODE_CANCEL_ALL_AFTER_TIMEOUT_INVALID, msg: "cancel_all_after timeout_sec must be 0 or between 10 and 120; received 5", path: "timeout_sec", rule: "cancel_all_after.timeout_range"},
		{name: "orders.cancel_all_after request_id", call: func() error {
			_, err := orders.CancelAllAfterWith(ctx, nil, CancelAllAfterParams{TimeoutSec: 30, RequestID: str("a b")})
			return err
		}, code: validation, msg: badReqID, path: "request_id", rule: "string.pattern"},
		{name: "triggers.cancel trigger_id 0", call: func() error {
			_, err := triggers.Cancel(ctx, nil, publicid.Format(publicid.Trigger, 0), nil)
			return err
		}, code: validation, msg: zeroTrigger, path: "trigger_id", rule: "fixed64.gt"},
		{name: "triggers.pause trigger_id 0", call: func() error {
			_, err := triggers.Pause(ctx, nil, publicid.Format(publicid.Trigger, 0), nil)
			return err
		}, code: validation, msg: zeroTrigger, path: "trigger_id", rule: "fixed64.gt"},
		{name: "triggers.resume trigger_id 0", call: func() error {
			_, err := triggers.Resume(ctx, nil, publicid.Format(publicid.Trigger, 0), nil, nil, nil)
			return err
		}, code: validation, msg: zeroTrigger, path: "trigger_id", rule: "fixed64.gt"},
		{name: "triggers.modify trigger_id 0", call: func() error {
			_, err := triggers.Modify(ctx, nil, publicid.Format(publicid.Trigger, 0), nil, nil, nil, codecs.ModifyTriggerOptions{TriggerPrice: price("1")})
			return err
		}, code: validation, msg: zeroTrigger, path: "trigger_id", rule: "fixed64.gt"},
		{name: "triggers.batch_cancel trigger_id 0", call: func() error {
			_, err := triggers.BatchCancel(ctx, nil, []string{publicid.Format(publicid.Trigger, 0)}, nil, nil)
			return err
		}, code: validation, msg: zeroTrigger, path: "trigger_ids[0]", rule: "fixed64.gt"},
		{name: "triggers.batch_cancel of no IDs", call: func() error {
			_, err := triggers.BatchCancel(ctx, nil, nil, nil, nil)
			return err
		}, code: validation, msg: "triggers.batch_cancel requires at least one item", path: "trigger_ids", rule: "repeated.min_items"},
		{name: "triggers.cancel_all request_id", call: func() error {
			_, err := triggers.CancelAll(ctx, nil, CancelAllTriggersParams{RequestID: str("")})
			return err
		}, code: validation, msg: "request_id must be 1 to 64 characters", path: "request_id", rule: "string.min_len"},
		{name: "triggers.cancel_all six trigger types", call: func() error {
			_, err := triggers.CancelAll(ctx, nil, CancelAllTriggersParams{TriggerTypes: allTypes})
			return err
		}, code: validation, msg: "triggers.cancel_all accepts at most 5 trigger_types", path: "trigger_types", rule: "repeated.max_items"},
		{name: "triggers.cancel_all over 100 symbols", call: func() error {
			_, err := triggers.CancelAll(ctx, nil, CancelAllTriggersParams{SymbolIDs: ids})
			return err
		}, code: orderv1.ErrorCode_ERROR_CODE_CANCEL_SCOPE_TOO_LARGE, msg: "triggers.cancel_all accepts at most 100 symbol_ids", path: "symbol_ids", rule: "repeated.max_items"},

		// A contract code wins: an order key's order ID of 0 is no valid
		// order identifier, and a client order ID keeps its code, on the
		// order read too.
		{name: "orders.get order_id 0", call: func() error {
			_, err := orders.Get(ctx, nil, models.OrderKeyByID(zeroID), nil, false, false)
			return err
		}, code: orderv1.ErrorCode_ERROR_CODE_INVALID_ORDER_ID, msg: "order_id must be a non-zero \"ord_\" public ID"},
		{name: "orders.cancel key blank client order id", call: func() error {
			_, err := orders.Cancel(ctx, nil, models.OrderKeyByClientID("   "), nil, nil, nil)
			return err
		}, code: orderv1.ErrorCode_ERROR_CODE_INVALID_CLIENT_ORDER_ID, msg: "client_order_id must be 1 to 36 characters", rule: "cancel_order.key_required"},
		{name: "orders.cancel order_id 0", call: func() error {
			_, err := orders.Cancel(ctx, nil, models.OrderKeyByID(zeroID), nil, nil, nil)
			return err
		}, code: orderv1.ErrorCode_ERROR_CODE_INVALID_ORDER_ID, msg: "order_id must be a non-zero \"ord_\" public ID", path: "order_id", rule: "fixed64.gt"},
		{name: "orders.get client order id", call: func() error {
			_, err := orders.Get(ctx, nil, models.OrderKeyByClientID(strings.Repeat("a", 37)), nil, false, false)
			return err
		}, code: orderv1.ErrorCode_ERROR_CODE_INVALID_CLIENT_ORDER_ID, msg: "client_order_id must be 1 to 36 characters", path: "client_order_id", rule: "string.max_len"},
		// The trigger reads answer a schema refusal with no orders
		// ErrorDetail: their refusals keep no code.
		{name: "triggers.get trigger_id 0", call: func() error {
			_, err := triggers.Get(ctx, nil, publicid.Format(publicid.Trigger, 0), nil)
			return err
		}, msg: zeroTrigger},
		{name: "triggers.list_events trigger_id 0", call: func() error {
			_, err := triggers.ListEvents(ctx, nil, publicid.Format(publicid.Trigger, 0), nil, 0, nil, nil)
			return err
		}, msg: zeroTrigger},
		{name: "triggers.list limit above 1000", call: func() error {
			_, err := triggers.List(ctx, nil, nil, nil, nil, 1001, nil)
			return err
		}, msg: "limit 1001 exceeds 1000"},
	})
}

// A call with two mistakes gets the refusal of the mistake the API meets
// first, with that mistake's own code, and nothing is sent. A symbol name is
// checked where the API checks the symbol ID it names.
func TestServiceTwoMistakeRefusalsTakeTheFirstMistakeInTheAPIsOrder(t *testing.T) {
	orders, triggers, sent := newUnreachableServices(t)
	ctx := context.Background()
	zeroID := publicid.Format(publicid.Order, 0)
	unknown := "DOGE-USDT"
	str := func(v string) *string { return &v }
	ids := make([]uint32, 101)
	for i := range ids {
		ids[i] = uint32(i + 1)
	}
	byID := models.OrderKeyByID(publicid.Format(publicid.Order, 7))
	one := models.PriceFromDecimal("1")
	sameOrder := `each batch_replace item must target a different order: items[0] and items[1] both target order_id "` + publicid.Format(publicid.Order, 7) + `"`
	const unknownMsg = "Unknown symbol 'DOGE-USDT'; leave Config.SkipCatalogHydration unset and call Client.WaitForCatalogs(ctx), or pass a symbol_id where the call takes one"
	unknownSymbol := orderv1.ErrorCode_ERROR_CODE_UNKNOWN_SYMBOL
	requireServiceRefusals(t, sent, []serviceRefusal{
		{name: "orders.cancel without a key and unknown symbol", call: func() error {
			_, err := orders.Cancel(ctx, nil, models.OrderKey{}, &unknown, nil, nil)
			return err
		}, code: orderv1.ErrorCode_ERROR_CODE_VALIDATION_ERROR, msg: "cancel requires an OrderKey (OrderKeyByID or OrderKeyByClientID)", rule: "cancel_order.key_required"},
		{name: "orders.modify order_id 0 and request_id", call: func() error {
			p := models.PriceFromDecimal("1")
			_, err := orders.ModifyWith(ctx, nil, ModifyParams{Symbol: "BTC-USDT", Key: models.OrderKeyByID(zeroID), RequestID: str("a b"), NewPrice: &p})
			return err
		}, code: orderv1.ErrorCode_ERROR_CODE_INVALID_ORDER_ID, msg: "order_id must be a non-zero \"ord_\" public ID", path: "order_id", rule: "fixed64.gt"},
		{name: "orders.cancel_all request_id and over 100 symbols", call: func() error {
			_, err := orders.CancelAllWith(ctx, nil, CancelAllParams{RequestID: str(" r1"), SymbolIDs: ids})
			return err
		}, code: orderv1.ErrorCode_ERROR_CODE_CANCEL_SCOPE_TOO_LARGE, msg: "orders.cancel_all accepts at most 100 symbol_ids", path: "symbol_ids", rule: "repeated.max_items"},
		{name: "orders.cancel_all request_id and unknown symbol", call: func() error {
			_, err := orders.CancelAllWith(ctx, nil, CancelAllParams{RequestID: str(" r1"), Symbol: &unknown})
			return err
		}, code: unknownSymbol, msg: unknownMsg},
		{name: "orders.cancel_all request_id and side", call: func() error {
			_, err := orders.CancelAllWith(ctx, nil, CancelAllParams{RequestID: str(" r1"), Side: str("both")})
			return err
		}, code: orderv1.ErrorCode_ERROR_CODE_INVALID_SIDE, msg: "side must be buy or sell"},
		{name: "orders.cancel_all_after timeout and request_id", call: func() error {
			_, err := orders.CancelAllAfterWith(ctx, nil, CancelAllAfterParams{TimeoutSec: 5, RequestID: str("a b")})
			return err
		}, code: orderv1.ErrorCode_ERROR_CODE_CANCEL_ALL_AFTER_TIMEOUT_INVALID, msg: "cancel_all_after timeout_sec must be 0 or between 10 and 120; received 5", path: "timeout_sec", rule: "cancel_all_after.timeout_range"},
		{name: "orders.cancel_all_after request_id and side, with a market", call: func() error {
			_, err := orders.CancelAllAfterWith(ctx, nil, CancelAllAfterParams{TimeoutSec: 30, RequestID: str("a b"), Symbol: str("BTC-USDT"), Side: str("both")})
			return err
		}, code: orderv1.ErrorCode_ERROR_CODE_INVALID_SIDE, msg: "side must be buy or sell"},
		{name: "triggers.cancel_all request_id and over 100 symbols", call: func() error {
			_, err := triggers.CancelAll(ctx, nil, CancelAllTriggersParams{RequestID: str(""), SymbolIDs: ids})
			return err
		}, code: orderv1.ErrorCode_ERROR_CODE_CANCEL_SCOPE_TOO_LARGE, msg: "triggers.cancel_all accepts at most 100 symbol_ids", path: "symbol_ids", rule: "repeated.max_items"},
		{name: "triggers.cancel_all request_id and trigger type", call: func() error {
			_, err := triggers.CancelAll(ctx, nil, CancelAllTriggersParams{RequestID: str(""), TriggerTypes: []string{"iceberg"}})
			return err
		}, code: orderv1.ErrorCode_ERROR_CODE_VALIDATION_ERROR, msg: "request_id must be 1 to 64 characters", path: "request_id", rule: "string.min_len"},
		{name: "triggers.cancel_all side and request_id", call: func() error {
			_, err := triggers.CancelAll(ctx, nil, CancelAllTriggersParams{RequestID: str(""), Side: str("both")})
			return err
		}, code: orderv1.ErrorCode_ERROR_CODE_INVALID_SIDE, msg: "side must be buy or sell"},
		{name: "triggers.batch_cancel request_id and sub-account 0", call: func() error {
			zero := publicid.Format(publicid.Account, 0)
			_, err := triggers.BatchCancel(ctx, nil, []string{publicid.Format(publicid.Trigger, 2)}, &zero, str("a b"))
			return err
		}, code: orderv1.ErrorCode_ERROR_CODE_VALIDATION_ERROR, msg: "request_id contains invalid characters; allowed: A-Z a-z 0-9 . _ : / -", path: "request_id", rule: "string.pattern"},
		// CreateOrder checks the sizing before the execution; a batch
		// replace's targets rule comes before its fields and its handler's
		// sub-account check.
		{name: "orders.create no size and no order type", call: func() error {
			_, err := orders.Create(ctx, order(func(r *models.CreateOrderRequest) { r.Qty, r.OrderType = models.QtyInput{}, "" }), nil)
			return err
		}, code: orderv1.ErrorCode_ERROR_CODE_VALIDATION_ERROR, msg: noSize, path: "order.sizing", rule: "required"},
		{name: "orders.create no side and no size", call: func() error {
			_, err := orders.Create(ctx, order(func(r *models.CreateOrderRequest) { r.Side, r.Qty = "", models.QtyInput{} }), nil)
			return err
		}, code: orderv1.ErrorCode_ERROR_CODE_INVALID_SIDE, msg: noSide, path: "order.side", rule: "required"},
		{name: "orders.preview no size and no order type", call: func() error {
			_, err := orders.Preview(ctx, order(func(r *models.CreateOrderRequest) { r.Qty, r.OrderType = models.QtyInput{}, "" }), nil)
			return err
		}, code: orderv1.ErrorCode_ERROR_CODE_VALIDATION_ERROR, msg: noSize, path: "order.sizing", rule: "required"},
		{name: "orders.batch_replace same bad client order id twice", call: func() error {
			_, err := orders.BatchReplace(ctx, nil, []models.BatchReplaceItem{{Key: models.OrderKeyByClientID("a b"), NewPrice: &one}, {Key: models.OrderKeyByClientID("a b"), NewPrice: &one}}, "BTC-USDT", nil, nil)
			return err
			// The malformed client order ID has a precise code, which
			// answers before the targets' rule.
		}, code: orderv1.ErrorCode_ERROR_CODE_INVALID_CLIENT_ORDER_ID, msg: "client_order_id contains invalid characters; allowed: A-Z a-z 0-9 . _ : / -",
			path: "items[0].client_order_id", rule: "string.pattern", scope: "batch_replace"},
		{name: "orders.batch_replace same order twice and request_id", call: func() error {
			_, err := orders.BatchReplace(ctx, nil, []models.BatchReplaceItem{{Key: byID, NewPrice: &one}, {Key: byID, NewPrice: &one}}, "BTC-USDT", nil, str("a b"))
			return err
		}, code: orderv1.ErrorCode_ERROR_CODE_VALIDATION_ERROR, msg: sameOrder, rule: uniqueTargets},
		{name: "orders.batch_replace same order twice and sub-account 0", call: func() error {
			_, err := orders.BatchReplace(ctx, nil, []models.BatchReplaceItem{{Key: byID, NewPrice: &one}, {Key: byID, NewPrice: &one}}, "BTC-USDT", str(publicid.Format(publicid.Account, 0)), nil)
			return err
		}, code: orderv1.ErrorCode_ERROR_CODE_VALIDATION_ERROR, msg: sameOrder, rule: uniqueTargets},
		{name: "orders.batch_replace too many items naming one order", call: func() error {
			items := make([]models.BatchReplaceItem, codecs.MaxBatchReplaceItems+1)
			for i := range items {
				items[i] = models.BatchReplaceItem{Key: byID, NewPrice: &one}
			}
			_, err := orders.BatchReplace(ctx, nil, items, "BTC-USDT", nil, nil)
			return err
		}, code: orderv1.ErrorCode_ERROR_CODE_BATCH_TOO_LARGE, msg: "batch_replace accepts at most 50 items"},
		// The trigger ID (field 1) comes before the symbol it names.
		{name: "triggers.resume trigger_id 0 and unknown symbol", call: func() error {
			_, err := triggers.Resume(ctx, nil, publicid.Format(publicid.Trigger, 0), nil, &unknown, nil)
			return err
		}, code: orderv1.ErrorCode_ERROR_CODE_VALIDATION_ERROR, msg: "trigger_id must be a non-zero \"trg_\" public ID", path: "trigger_id", rule: "fixed64.gt"},
	})
}
