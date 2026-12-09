package codecs

import (
	"fmt"
	"strings"
	"testing"

	orderv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/orders/v1"
	"github.com/Fabric-Labs/polyester-sdk-go/models"
)

// encodedRefusal is a refusal made before sending: the request the codec
// encoded, which must be none, and its error.
type encodedRefusal struct {
	encoded bool
	err     error
}

func encode[T any](req *T, err error) encodedRefusal {
	return encodedRefusal{encoded: req != nil, err: err}
}

// refusedCase is one request refused before sending, with the code, message
// and field violation (rule "" for none) it must carry.
type refusedCase struct {
	name       string
	got        encodedRefusal
	code       orderv1.ErrorCode
	msg        string
	path, rule string
	scope      string
}

func requireRefusedCases(t *testing.T, cases []refusedCase) {
	t.Helper()
	for _, tc := range cases {
		if tc.got.encoded {
			t.Errorf("%s: a request was encoded, want none", tc.name)
		}
		requireLocalRefusal(t, localRefusal{name: tc.name, err: tc.got.err, code: tc.code, msg: tc.msg, path: tc.path, rule: tc.rule, scope: tc.scope})
	}
}

const (
	validationError = orderv1.ErrorCode_ERROR_CODE_VALIDATION_ERROR
	invalidOrderID  = orderv1.ErrorCode_ERROR_CODE_INVALID_ORDER_ID

	noSide        = "orders.create requires side 'buy' or 'sell'"
	noSize        = "orders.create requires exactly one of qty, max_quote_debit_scaled or quote_proceeds_scaled"
	noOrderType   = "orders.create requires order_type 'limit' or 'market'"
	uniqueTargets = "batch_replace_orders.unique_targets"
	noTarget      = "no order (no key, or an order_id of 0)"
)

// sameTarget is the refusal message of a batch replace whose items first and
// second both target target.
func sameTarget(first, second int, target string) string {
	return fmt.Sprintf("each batch_replace item must target a different order: items[%d] and items[%d] both target %s", first, second, target)
}

// A mistake only the contract's request schema covers is refused with the
// code, field path and rule ID the API answers for it: the create handler's
// on create and batch create, protovalidate's on every other call.
func TestSchemaRefusalsCarryTheAPIsValidationError(t *testing.T) {
	zero := uint32(0)
	one := uint32(1)
	byID := models.OrderKeyByID(FormatID(7))
	limitBuy := models.CreateOrderRequest{Symbol: refStr("BTC-USDT"), SymbolID: &one, Side: "buy", OrderType: "limit", Price: refPrice("60000"), Qty: models.QtyFromDecimal("0.001")}
	ocoTakeProfitOnly := func() *models.AttachedRiskInput {
		return &models.AttachedRiskInput{OCO: true, TakeProfit: &models.RiskLegInput{TriggerPrice: models.PriceFromDecimal("70000")}}
	}
	modify := func(symbolID uint32, key models.OrderKey, requestID *string, newPrice *models.PriceInput, newQty *models.QtyInput, risk *models.AttachedRiskInput) encodedRefusal {
		return encode(ModifyOrderToProto("BTC-USDT", symbolID, key, nil, requestID, newPrice, newQty, risk, false, nil, nil, 8))
	}
	replace := func(symbolID uint32, requestID *string, items ...models.BatchReplaceItem) encodedRefusal {
		return encode(BatchReplaceOrdersToProto(items, symbolID, nil, requestID, 8, "BTC-USDT"))
	}
	batchCreate := func(requestID *string, items ...models.CreateOrderRequest) encodedRefusal {
		return encode(BatchCreateOrdersToProto(items, nil, requestID, 8, 2))
	}
	batchCancel := func(requestID *string, items ...models.BatchCancelItem) encodedRefusal {
		return encode(BatchCancelOrdersToProto(items, nil, requestID))
	}
	cancelKey := func(key models.OrderKey) encodedRefusal {
		req := &orderv1.CancelOrderRequest{}
		if err := ApplyOrderKeyToCancel(req, key); err != nil {
			return encodedRefusal{err: err}
		}
		return encodedRefusal{encoded: true}
	}
	sixTypes := []string{"stop_loss", "take_profit", "trailing_stop", "twap", "ladder", "pov"}
	long := strings.Repeat("r", 65)
	const (
		quoteBudgetSide    = "max_quote_debit_scaled is only valid for buy orders"
		quoteProceedsSide  = "quote_proceeds_scaled is only valid for sell orders"
		quoteBudgetTIF     = "max_quote_debit_scaled is only valid for buy market or limit IOC orders"
		quoteProceedsTIF   = "quote_proceeds_scaled is only valid for sell market or limit IOC orders"
		ocoShape           = " requires take_profit and exactly one stop leg (stop_loss or trailing_stop)"
		ocoRule            = "risk_policy.oco_requires_tp_and_one_stop"
		badRequestID       = "request_id contains invalid characters; allowed: A-Z a-z 0-9 . _ : / -"
		longRequestID      = "request_id must be 1 to 64 characters"
		zeroOrderID        = "order_id must be a non-zero public ID"
		zeroTriggerID      = "trigger_id must be a non-zero public ID"
		modifyNoKey        = "modify requires an OrderKey (OrderKeyByID or OrderKeyByClientID)"
		cancelNoKey        = "cancel requires an OrderKey (OrderKeyByID or OrderKeyByClientID)"
		batchCancelNoKey   = "each batch cancel item requires an OrderKey (OrderKeyByID or OrderKeyByClientID)"
		batchReplaceNoKey  = "each batch item requires an OrderKey (OrderKeyByID or OrderKeyByClientID)"
		modifyNoPatch      = "modify requires new_price, new_qty, new_attached_risk, and/or clear_attached_risk"
		batchItemNoPatch   = "each batch item requires new_price, new_qty, new_attached_risk, and/or clear_attached_risk"
		cancelKeyRule      = "cancel_order.key_required"
		batchCancelKeyRule = "batch_cancel_item.key_required"
	)
	byID2 := models.OrderKeyByID(FormatID(8))
	requireRefusedCases(t, []refusedCase{
		// K1: a symbol_id of 0.
		{name: "create symbol_id 0", got: encode(OrderIntentToProto(models.CreateOrderRequest{SymbolID: &zero, Side: "buy", OrderType: "market", Qty: models.QtyFromDecimal("1")}, 8, 2)),
			code: validationError, msg: "orders.create requires a resolved non-zero symbol_id", path: "order.symbol_id", rule: "required"},
		{name: "batch create item symbol_id 0", got: batchCreate(nil, limitBuy, models.CreateOrderRequest{SymbolID: &zero, Side: "buy", OrderType: "market", Qty: models.QtyFromDecimal("1")}),
			code: validationError, msg: "orders.create requires a resolved non-zero symbol_id", path: "items[1].symbol_id", rule: "required"},
		{name: "modify symbol_id 0", got: modify(0, byID, nil, refPrice("1"), nil, nil),
			code: validationError, msg: "modify requires a resolved non-zero symbol_id", path: "symbol_id", rule: "uint32.gt"},
		{name: "batch replace symbol_id 0", got: replace(0, nil, models.BatchReplaceItem{Key: byID, NewPrice: refPrice("1")}),
			code: validationError, msg: "batch_replace requires a resolved symbol_id", path: "symbol_id", rule: "uint32.gt"},
		{name: "trigger create symbol_id 0", got: encode(CreateTriggerToProto(0, "BTC-USDT", "stop_loss", refPrice("60000"), "sell", models.QtyFromDecimal("0.001"), "market", nil, "", "", nil, nil, false, 8, CreateTriggerOptions{})),
			code: validationError, msg: "triggers.create requires a resolved non-zero symbol_id", path: "trigger.symbol_id", rule: "uint32.gt"},
		{name: "oco symbol_id 0", got: encode(CreateOcoToProto(0, models.CreateOcoInput{Symbol: "BTC-USDT", Side: "sell", Qty: models.QtyFromDecimal("0.001"),
			TakeProfit: models.RiskLegInput{TriggerPrice: models.PriceFromDecimal("70000")}, StopLoss: models.RiskLegInput{TriggerPrice: models.PriceFromDecimal("50000")}}, nil, 8)),
			code: validationError, msg: "triggers.create_oco requires a resolved non-zero symbol_id", path: "oco.symbol_id", rule: "uint32.gt"},

		// K7: quote sizing on the wrong side or time in force.
		{name: "quote budget on a sell", got: encode(OrderIntentToProto(with(limitBuy, func(r *models.CreateOrderRequest) {
			r.Side, r.OrderType, r.Price, r.Qty, r.MaxQuoteDebitScaled = "sell", "market", nil, models.QtyInput{}, models.QtyFromQuoteDecimal("10")
		}), 8, 2)), code: validationError, msg: quoteBudgetSide, path: "order.max_quote_debit_scaled", rule: "buy_only"},
		{name: "quote proceeds on a buy", got: encode(OrderIntentToProto(with(limitBuy, func(r *models.CreateOrderRequest) {
			r.OrderType, r.Price, r.Qty, r.QuoteProceedsScaled = "market", nil, models.QtyInput{}, models.QtyFromQuoteDecimal("10")
		}), 8, 2)), code: validationError, msg: quoteProceedsSide, path: "order.quote_proceeds_scaled", rule: "sell_only"},
		{name: "quote budget on a limit GTC buy", got: encode(OrderIntentToProto(with(limitBuy, func(r *models.CreateOrderRequest) {
			r.Qty, r.MaxQuoteDebitScaled = models.QtyInput{}, models.QtyFromQuoteDecimal("10")
		}), 8, 2)), code: validationError, msg: quoteBudgetTIF, path: "order.max_quote_debit_scaled", rule: "ioc_only"},
		{name: "quote proceeds on a limit GTC sell", got: encode(OrderIntentToProto(with(limitBuy, func(r *models.CreateOrderRequest) {
			r.Side, r.Qty, r.QuoteProceedsScaled = "sell", models.QtyInput{}, models.QtyFromQuoteDecimal("10")
		}), 8, 2)), code: validationError, msg: quoteProceedsTIF, path: "order.quote_proceeds_scaled", rule: "ioc_only"},
		{name: "batch create item quote budget on a sell", got: batchCreate(nil, with(limitBuy, func(r *models.CreateOrderRequest) {
			r.Side, r.OrderType, r.Price, r.Qty, r.MaxQuoteDebitScaled = "sell", "market", nil, models.QtyInput{}, models.QtyFromQuoteDecimal("10")
		})), code: validationError, msg: quoteBudgetSide, path: "items[0].max_quote_debit_scaled", rule: "buy_only"},

		// An order without a size or an order type: CreateOrder's sizing and
		// execution oneofs left unset.
		{name: "create without a size", got: encode(OrderIntentToProto(with(limitBuy, func(r *models.CreateOrderRequest) { r.Qty = models.QtyInput{} }), 8, 2)),
			code: validationError, msg: noSize, path: "order.sizing", rule: "required"},
		{name: "create without an order type", got: encode(OrderIntentToProto(with(limitBuy, func(r *models.CreateOrderRequest) { r.OrderType, r.Price = "", nil }), 8, 2)),
			code: validationError, msg: noOrderType, path: "order.execution", rule: "required"},
		{name: "preview without a size", got: encode(PreviewOrderToProto(with(limitBuy, func(r *models.CreateOrderRequest) { r.Qty = models.QtyInput{} }), 8, 2)),
			code: validationError, msg: noSize, path: "order.sizing", rule: "required"},
		{name: "preview without an order type", got: encode(PreviewOrderToProto(with(limitBuy, func(r *models.CreateOrderRequest) { r.OrderType = "" }), 8, 2)),
			code: validationError, msg: noOrderType, path: "order.execution", rule: "required"},
		{name: "batch create item without a size", got: batchCreate(nil, limitBuy, with(limitBuy, func(r *models.CreateOrderRequest) { r.Qty = models.QtyInput{} })),
			code: validationError, msg: noSize, path: "items[1].sizing", rule: "required"},
		{name: "batch create item without an order type", got: batchCreate(nil, with(limitBuy, func(r *models.CreateOrderRequest) { r.OrderType = "" })),
			code: validationError, msg: noOrderType, path: "items[0].execution", rule: "required"},

		// A batch replace naming one order twice: the request's message rule
		// over the targets it puts on the wire, an order ID or a trimmed
		// client order ID, which runs before any field rule.
		{name: "batch replace same order_id twice", got: replace(1, nil, models.BatchReplaceItem{Key: byID, NewPrice: refPrice("1")}, models.BatchReplaceItem{Key: byID, NewQty: refQty(models.QtyFromDecimal("1"))}),
			code: validationError, msg: sameTarget(0, 1, `order_id "`+FormatID(7)+`"`), rule: uniqueTargets},
		{name: "batch replace same client order id twice", got: replace(1, nil, models.BatchReplaceItem{Key: byID, NewPrice: refPrice("1")}, models.BatchReplaceItem{Key: models.OrderKeyByClientID("c1"), NewPrice: refPrice("1")}, models.BatchReplaceItem{Key: models.OrderKeyByClientID("c1"), NewPrice: refPrice("2")}),
			code: validationError, msg: sameTarget(1, 2, `client_order_id "c1"`), rule: uniqueTargets},
		{name: "batch replace same client order id, once padded", got: replace(1, nil, models.BatchReplaceItem{Key: models.OrderKeyByClientID(" c1"), NewPrice: refPrice("1")}, models.BatchReplaceItem{Key: models.OrderKeyByClientID("c1"), NewPrice: refPrice("1")}),
			code: validationError, msg: sameTarget(0, 1, `client_order_id "c1"`), rule: uniqueTargets},
		{name: "batch replace two items without a key", got: replace(1, nil, models.BatchReplaceItem{NewPrice: refPrice("1")}, models.BatchReplaceItem{NewPrice: refPrice("1")}),
			code: validationError, msg: sameTarget(0, 1, noTarget), rule: uniqueTargets},
		{name: "batch replace order_id 0 and an item without a key", got: replace(1, nil, models.BatchReplaceItem{Key: models.OrderKeyByID(FormatID(0)), NewPrice: refPrice("1")}, models.BatchReplaceItem{NewPrice: refPrice("1")}),
			code: validationError, msg: sameTarget(0, 1, noTarget), rule: uniqueTargets},

		// K32: an OCO without a take profit and exactly one stop leg.
		{name: "create oco shape", got: encode(OrderIntentToProto(with(limitBuy, func(r *models.CreateOrderRequest) { r.AttachedRisk = ocoTakeProfitOnly() }), 8, 2)),
			code: validationError, msg: "attached_risk.oco" + ocoShape, path: "order.attached_risk.oco", rule: "oco_legs"},
		{name: "batch create item oco shape", got: batchCreate(nil, limitBuy, with(limitBuy, func(r *models.CreateOrderRequest) { r.AttachedRisk = ocoTakeProfitOnly() })),
			code: validationError, msg: "attached_risk.oco" + ocoShape, path: "items[1].attached_risk.oco", rule: "oco_legs"},
		{name: "modify oco shape", got: modify(1, byID, nil, nil, nil, ocoTakeProfitOnly()),
			code: validationError, msg: "new_attached_risk.oco" + ocoShape, path: "new_attached_risk", rule: ocoRule},
		{name: "batch replace item oco shape", got: replace(1, nil, models.BatchReplaceItem{Key: byID, NewAttachedRisk: ocoTakeProfitOnly()}),
			code: validationError, msg: "items[0].new_attached_risk.oco" + ocoShape, path: "items[0].new_attached_risk", rule: ocoRule},
		{name: "batch replace item alone oco shape", got: encode(BatchReplaceItemToProto(models.BatchReplaceItem{Key: byID, NewAttachedRisk: ocoTakeProfitOnly()}, 8)),
			code: validationError, msg: "new_attached_risk.oco" + ocoShape, path: "new_attached_risk", rule: ocoRule},

		// M1 and C1: an order key left out. An order ID of 0 is no valid
		// order identifier: ERROR_CODE_INVALID_ORDER_ID, the contract's code.
		{name: "modify without a key", got: modify(1, models.OrderKey{}, nil, refPrice("1"), nil, nil),
			code: validationError, msg: modifyNoKey, path: "key", rule: "required"},
		{name: "modify order_id 0", got: modify(1, models.OrderKeyByID(FormatID(0)), nil, refPrice("1"), nil, nil),
			code: invalidOrderID, msg: zeroOrderID},
		{name: "cancel without a key", got: cancelKey(models.OrderKey{}),
			code: validationError, msg: cancelNoKey, rule: cancelKeyRule},
		{name: "cancel with an empty client order ID key", got: cancelKey(models.OrderKeyByClientID("")),
			code: validationError, msg: cancelNoKey, rule: cancelKeyRule},
		{name: "cancel order_id 0", got: cancelKey(models.OrderKeyByID(FormatID(0))),
			code: invalidOrderID, msg: zeroOrderID},
		{name: "batch cancel item without a key", got: batchCancel(nil, models.BatchCancelItem{Key: byID}, models.BatchCancelItem{}),
			code: validationError, msg: batchCancelNoKey, path: "items[1]", rule: batchCancelKeyRule},
		{name: "batch cancel item order_id 0", got: batchCancel(nil, models.BatchCancelItem{Key: models.OrderKeyByID(FormatID(0))}),
			code: invalidOrderID, msg: "items[0]: " + zeroOrderID},
		{name: "batch cancel item alone without a key", got: encode(BatchCancelItemToProto(models.BatchCancelItem{})),
			code: validationError, msg: batchCancelNoKey, rule: batchCancelKeyRule},
		{name: "batch replace item without a key", got: replace(1, nil, models.BatchReplaceItem{NewPrice: refPrice("1")}),
			code: validationError, msg: batchReplaceNoKey, path: "items[0].key", rule: "required"},
		{name: "batch replace item order_id 0", got: replace(1, nil, models.BatchReplaceItem{Key: byID, NewPrice: refPrice("1")}, models.BatchReplaceItem{Key: models.OrderKeyByID(FormatID(0)), NewPrice: refPrice("1")}),
			code: invalidOrderID, msg: "items[1]: " + zeroOrderID},
		{name: "batch replace item alone without a key", got: encode(BatchReplaceItemToProto(models.BatchReplaceItem{NewPrice: refPrice("1")}, 8)),
			code: validationError, msg: batchReplaceNoKey, path: "key", rule: "required"},

		// M3 and M4: a new price or quantity of 0.
		{name: "modify new_price 0", got: modify(1, byID, nil, refPrice("0"), nil, nil),
			code: validationError, msg: "new_price must be positive", path: "new_price_ticks", rule: "int64.gt"},
		{name: "modify new_price 0 ticks", got: modify(1, byID, nil, refTicks(0), nil, nil),
			code: validationError, msg: "new_price must be positive", path: "new_price_ticks", rule: "int64.gt"},
		{name: "modify new_qty 0", got: modify(1, byID, nil, nil, refQty(models.QtyFromDecimal("0")), nil),
			code: validationError, msg: "new_qty must be positive", path: "new_qty_scaled", rule: "int64.gt"},
		{name: "modify new_qty 0 scaled", got: modify(1, byID, nil, nil, refQty(models.QtyFromScaledInt(0)), nil),
			code: validationError, msg: "new_qty must be positive", path: "new_qty_scaled", rule: "int64.gt"},
		{name: "batch replace item new_price 0", got: replace(1, nil, models.BatchReplaceItem{Key: byID, NewPrice: refPrice("0")}),
			code: validationError, msg: "new_price must be positive", path: "items[0].new_price_ticks", rule: "int64.gt"},
		{name: "batch replace item new_qty 0", got: replace(1, nil, models.BatchReplaceItem{Key: byID, NewQty: refQty(models.QtyFromDecimal("0"))}),
			code: validationError, msg: "new_qty must be positive", path: "items[0].new_qty_scaled", rule: "int64.gt"},
		{name: "batch replace item alone new_price 0", got: encode(BatchReplaceItemToProto(models.BatchReplaceItem{Key: byID, NewPrice: refPrice("0")}, 8)),
			code: validationError, msg: "new_price must be positive", path: "new_price_ticks", rule: "int64.gt"},

		// M5: nothing to change.
		{name: "modify without a patch", got: modify(1, byID, nil, nil, nil, nil),
			code: validationError, msg: modifyNoPatch, rule: "modify_order.patch_required"},
		{name: "batch replace item without a patch", got: replace(1, nil, models.BatchReplaceItem{Key: byID, NewPrice: refPrice("1")}, models.BatchReplaceItem{Key: byID2}),
			code: validationError, msg: batchItemNoPatch, path: "items[1]", rule: "batch_replace_item.patch_required"},
		{name: "batch replace item alone without a patch", got: encode(BatchReplaceItemToProto(models.BatchReplaceItem{Key: byID}, 8)),
			code: validationError, msg: batchItemNoPatch, rule: "batch_replace_item.patch_required"},

		// M7: a request_id the contract's pattern or length refuses.
		{name: "modify request_id character", got: modify(1, byID, refStr("a b"), refPrice("1"), nil, nil),
			code: validationError, msg: badRequestID, path: "request_id", rule: "string.pattern"},
		{name: "modify request_id too long", got: modify(1, byID, &long, refPrice("1"), nil, nil),
			code: validationError, msg: longRequestID, path: "request_id", rule: "string.max_len"},
		{name: "batch create request_id", got: batchCreate(refStr("a b"), limitBuy),
			code: validationError, msg: badRequestID, path: "request_id", rule: "format"},
		{name: "batch create request_id too long", got: batchCreate(&long, limitBuy),
			code: validationError, msg: longRequestID, path: "request_id", rule: "format"},
		{name: "batch cancel request_id", got: batchCancel(refStr("a b"), models.BatchCancelItem{Key: byID}),
			code: validationError, msg: badRequestID, path: "request_id", rule: "string.pattern"},
		{name: "batch replace request_id", got: replace(1, &long, models.BatchReplaceItem{Key: byID, NewPrice: refPrice("1")}),
			code: validationError, msg: longRequestID, path: "request_id", rule: "string.max_len"},
		{name: "cancel all request_id", got: encode(CancelAllOrdersToProto(nil, nil, nil, false, refStr("a b"))),
			code: validationError, msg: badRequestID, path: "request_id", rule: "string.pattern"},
		{name: "cancel all after request_id", got: encode(CancelAllAfterToProto(nil, 30, nil, nil, refStr("a b"))),
			code: validationError, msg: badRequestID, path: "request_id", rule: "string.pattern"},
		{name: "trigger batch cancel request_id", got: encode(BatchCancelTriggersToProto([]string{FormatID(2)}, nil, &long)),
			code: validationError, msg: longRequestID, path: "request_id", rule: "string.max_len"},
		{name: "trigger cancel all request_id empty", got: encode(CancelAllTriggersToProto(nil, nil, nil, nil, false, refStr(""))),
			code: validationError, msg: longRequestID, path: "request_id", rule: "string.min_len"},
		{name: "trigger cancel all request_id padded", got: encode(CancelAllTriggersToProto(nil, nil, nil, nil, false, refStr(" r1"))),
			code: validationError, msg: "request_id must not have surrounding spaces", path: "request_id", rule: "string.pattern"},

		// M9: a batch of no items.
		{name: "batch create of no items", got: batchCreate(nil),
			code: validationError, msg: "batch_create requires at least one item", path: "items", rule: "min_items"},
		{name: "batch cancel of no items", got: batchCancel(nil),
			code: validationError, msg: "batch_cancel requires at least one item", path: "items", rule: "repeated.min_items"},
		{name: "batch replace of no items", got: replace(1, nil),
			code: validationError, msg: "batch_replace requires at least one item", path: "items", rule: "repeated.min_items"},
		{name: "trigger batch cancel of no IDs", got: encode(BatchCancelTriggersToProto(nil, nil, nil)),
			code: validationError, msg: "triggers.batch_cancel requires at least one item", path: "trigger_ids", rule: "repeated.min_items"},

		// T19: a trigger ID of 0 on a trigger write.
		{name: "trigger modify trigger_id 0", got: encode(ModifyTriggerToProto(FormatID(0), 1, "BTC-USDT", nil, ModifyTriggerOptions{TriggerPrice: refPrice("1")})),
			code: validationError, msg: zeroTriggerID, path: "trigger_id", rule: "fixed64.gt"},
		{name: "trigger batch cancel trigger_id 0", got: encode(BatchCancelTriggersToProto([]string{FormatID(2), FormatID(0)}, nil, nil)),
			code: validationError, msg: zeroTriggerID, path: "trigger_ids[1]", rule: "fixed64.gt"},

		// T21: more trigger types than a trigger cancel-all takes.
		{name: "trigger cancel all six trigger types", got: encode(CancelAllTriggersToProto(nil, nil, nil, sixTypes, false, nil)),
			code: validationError, msg: "triggers.cancel_all accepts at most 5 trigger_types", path: "trigger_types", rule: "repeated.max_items"},
	})
}

// with returns a copy of req changed by edit.
func with(req models.CreateOrderRequest, edit func(*models.CreateOrderRequest)) models.CreateOrderRequest {
	edit(&req)
	return req
}

// Refusals of an order key's malformed order ID, the field violations of a
// batch create item named under its index, and the refusals that keep their
// code and gain the field violation the API names.
func TestOrderKeyAndBatchItemRefusalsNameTheAPIsField(t *testing.T) {
	one := uint32(1)
	byID := models.OrderKeyByID(FormatID(7))
	limitBuy := models.CreateOrderRequest{Symbol: refStr("BTC-USDT"), SymbolID: &one, Side: "buy", OrderType: "limit", Price: refPrice("60000"), Qty: models.QtyFromDecimal("0.001")}
	marketBuy := with(limitBuy, func(r *models.CreateOrderRequest) { r.OrderType, r.Price = "market", nil })
	batchCreate := func(items ...models.CreateOrderRequest) encodedRefusal {
		return encode(BatchCreateOrdersToProto(items, nil, nil, 8, 2))
	}
	getKey := func(key models.OrderKey) encodedRefusal {
		req := &orderv1.GetOrderRequest{}
		if err := ApplyOrderKeyToGet(req, key); err != nil {
			return encodedRefusal{err: err}
		}
		return encodedRefusal{encoded: true}
	}
	cancelKey := func(key models.OrderKey) encodedRefusal {
		req := &orderv1.CancelOrderRequest{}
		if err := ApplyOrderKeyToCancel(req, key); err != nil {
			return encodedRefusal{err: err}
		}
		return encodedRefusal{encoded: true}
	}
	modify := func(key models.OrderKey, newClientOrderID *string) encodedRefusal {
		return encode(ModifyOrderToProto("BTC-USDT", 1, key, nil, nil, refPrice("1"), nil, nil, false, nil, newClientOrderID, 8))
	}
	replace := func(items ...models.BatchReplaceItem) encodedRefusal {
		return encode(BatchReplaceOrdersToProto(items, 1, nil, nil, 8, "BTC-USDT"))
	}
	const (
		orderID       = orderv1.ErrorCode_ERROR_CODE_INVALID_ORDER_ID
		clientOrderID = orderv1.ErrorCode_ERROR_CODE_INVALID_CLIENT_ORDER_ID
		notBase58     = "order_id must be a base58 public ID, without spaces; pass an integer ID through FormatID"
		notCanonical  = "order_id must be a public ID in canonical form, as the SDK writes it (no leading 1)"
		overflow      = "order_id exceeds uint64 range"
		badChars      = "client_order_id contains invalid characters; allowed: A-Z a-z 0-9 . _ : / -"
		tooLong       = "client_order_id must be 1 to 36 characters"
		newTooLong    = "new_client_order_id must be 1 to 36 characters"
	)
	tooLongID := strings.Repeat("a", 37)
	requireRefusedCases(t, []refusedCase{
		// A malformed order ID: ERROR_CODE_INVALID_ORDER_ID, no field.
		{name: "modify order_id not base58", got: modify(models.OrderKeyByID("0OIl"), nil), code: orderID, msg: notBase58},
		{name: "cancel order_id not canonical", got: cancelKey(models.OrderKeyByID("1" + FormatID(7))), code: orderID, msg: notCanonical},
		{name: "get order_id overflow", got: getKey(models.OrderKeyByID(strings.Repeat("z", 12))), code: orderID, msg: overflow},
		{name: "batch cancel order_id not base58", got: encode(BatchCancelOrdersToProto([]models.BatchCancelItem{{Key: models.OrderKeyByID("a b")}}, nil, nil)), code: orderID, msg: "items[0]: " + notBase58},
		{name: "batch replace order_id not canonical", got: replace(models.BatchReplaceItem{Key: models.OrderKeyByID("1" + FormatID(7)), NewPrice: refPrice("1")}), code: orderID, msg: "items[0]: " + notCanonical},

		// A client order ID's format names its field.
		// An order key's or a new client order ID's refusal names the field
		// and the protovalidate rule the API answers on these calls.
		{name: "get key client order id", got: getKey(models.OrderKeyByClientID("a b")), code: clientOrderID, msg: badChars, path: "client_order_id", rule: "string.pattern"},
		{name: "cancel key client order id", got: cancelKey(models.OrderKeyByClientID(tooLongID)), code: clientOrderID, msg: tooLong, path: "client_order_id", rule: "string.max_len"},
		// A cancel's client order ID is sent trimmed: a blank one is empty on
		// the wire, which the request's key rule refuses first, as a batch
		// cancel item's.
		{name: "cancel key blank client order id", got: cancelKey(models.OrderKeyByClientID("   ")), code: clientOrderID, msg: tooLong, rule: "cancel_order.key_required"},
		{name: "modify key client order id", got: modify(models.OrderKeyByClientID("a b"), nil), code: clientOrderID, msg: badChars, path: "client_order_id", rule: "string.pattern"},
		{name: "modify key blank client order id", got: modify(models.OrderKeyByClientID("  "), nil), code: clientOrderID, msg: tooLong, path: "client_order_id", rule: "string.min_len"},
		{name: "modify new client order id", got: modify(byID, &tooLongID), code: clientOrderID, msg: newTooLong, path: "new_client_order_id", rule: "string.max_len"},
		{name: "batch cancel item key client order id", got: encode(BatchCancelOrdersToProto([]models.BatchCancelItem{{Key: byID}, {Key: models.OrderKeyByClientID("a b")}}, nil, nil)),
			code: clientOrderID, msg: badChars, path: "items[1].client_order_id", rule: "string.pattern"},
		// A batch cancel item's client order ID is ignored when empty, so
		// the item's own key rule refuses a blank one.
		{name: "batch cancel item key blank client order id", got: encode(BatchCancelOrdersToProto([]models.BatchCancelItem{{Key: models.OrderKeyByClientID("  ")}}, nil, nil)),
			code: clientOrderID, msg: tooLong, path: "items[0]", rule: "batch_cancel_item.key_required"},
		{name: "batch cancel item alone key client order id", got: encode(BatchCancelItemToProto(models.BatchCancelItem{Key: models.OrderKeyByClientID("a b")})),
			code: clientOrderID, msg: badChars, path: "client_order_id", rule: "string.pattern", scope: "batch_cancel_item"},
		{name: "batch replace item key client order id", got: replace(models.BatchReplaceItem{Key: models.OrderKeyByClientID(tooLongID), NewPrice: refPrice("1")}),
			code: clientOrderID, msg: tooLong, path: "items[0].client_order_id", rule: "string.max_len"},
		{name: "batch replace item new client order id", got: replace(models.BatchReplaceItem{Key: byID, NewPrice: refPrice("1")}, models.BatchReplaceItem{Key: models.OrderKeyByID(FormatID(8)), NewPrice: refPrice("1"), NewClientOrderID: &tooLongID}),
			code: clientOrderID, msg: newTooLong, path: "items[1].new_client_order_id", rule: "string.max_len"},
		{name: "batch replace item alone new client order id", got: encode(BatchReplaceItemToProto(models.BatchReplaceItem{Key: byID, NewPrice: refPrice("1"), NewClientOrderID: &tooLongID}, 8)),
			code: clientOrderID, msg: newTooLong, path: "new_client_order_id", rule: "string.max_len"},
		{name: "get order_id 0", got: getKey(models.OrderKeyByID(FormatID(0))), code: orderID, msg: "order_id must be a non-zero public ID"},

		// An order without a side: CreateOrder's side check, which answers
		// the contract's code. An unknown side label can't be put on the
		// wire and keeps its refusal with no field.
		{name: "create without a side", got: encode(OrderIntentToProto(with(limitBuy, func(r *models.CreateOrderRequest) { r.Side = "" }), 8, 2)),
			code: orderv1.ErrorCode_ERROR_CODE_INVALID_SIDE, msg: noSide, path: "order.side", rule: "defined"},
		{name: "preview without a side", got: encode(PreviewOrderToProto(with(limitBuy, func(r *models.CreateOrderRequest) { r.Side = "" }), 8, 2)),
			code: orderv1.ErrorCode_ERROR_CODE_INVALID_SIDE, msg: noSide, path: "order.side", rule: "defined"},
		{name: "batch create item without a side", got: batchCreate(limitBuy, with(limitBuy, func(r *models.CreateOrderRequest) { r.Side = "" })),
			code: orderv1.ErrorCode_ERROR_CODE_INVALID_SIDE, msg: noSide, path: "items[1].side", rule: "defined"},
		{name: "create side label", got: encode(OrderIntentToProto(with(limitBuy, func(r *models.CreateOrderRequest) { r.Side = "hold" }), 8, 2)),
			code: orderv1.ErrorCode_ERROR_CODE_INVALID_SIDE, msg: "side must be 'buy' or 'sell'"},
		{name: "create order type label", got: encode(OrderIntentToProto(with(limitBuy, func(r *models.CreateOrderRequest) { r.OrderType = "stop" }), 8, 2)),
			code: orderv1.ErrorCode_ERROR_CODE_INVALID_ORDER_TYPE, msg: "order_type must be 'limit' or 'market'"},

		// A batch create item's field violation is named under its index.
		{name: "batch create item client order id", got: batchCreate(limitBuy, with(limitBuy, func(r *models.CreateOrderRequest) { r.ClientOrderID = &tooLongID })),
			code: clientOrderID, msg: tooLong, path: "items[1].client_order_id", rule: "format"},
		{name: "batch create item market slippage", got: batchCreate(with(marketBuy, func(r *models.CreateOrderRequest) { r.MaxSlippageBps = refI32(0) })),
			code: orderv1.ErrorCode_ERROR_CODE_MAX_SLIPPAGE_INVALID, msg: "max_slippage_bps must be between 1 and 10000", path: "items[0].market_ioc.max_slippage_bps", rule: "range"},
		{name: "batch create item limit without price", got: batchCreate(limitBuy, with(limitBuy, func(r *models.CreateOrderRequest) { r.Price = nil })),
			code: orderv1.ErrorCode_ERROR_CODE_BAD_PRICE, msg: "limit orders require price", path: "items[1].limit_gtc.price_ticks", rule: "positive"},
		{name: "batch create item qty 0", got: batchCreate(with(limitBuy, func(r *models.CreateOrderRequest) { r.Qty = models.QtyFromDecimal("0") })),
			code: orderv1.ErrorCode_ERROR_CODE_BAD_QTY, msg: "qty must be positive", path: "items[0].base_qty_scaled", rule: "positive"},
		{name: "batch create item peg", got: batchCreate(with(marketBuy, func(r *models.CreateOrderRequest) { r.Peg = &models.OrderPeg{Reference: "best_bid"} })),
			code: orderv1.ErrorCode_ERROR_CODE_INVALID_PEG, msg: "peg is only valid for limit orders", path: "items[0].peg", rule: "combination"},
		{name: "batch create item gtd expiry", got: batchCreate(with(limitBuy, func(r *models.CreateOrderRequest) { r.TIF = refStr("gtd") })),
			code: orderv1.ErrorCode_ERROR_CODE_INVALID_TIME_IN_FORCE, msg: "tif='gtd' requires expires_at", path: "items[0].limit_gtd.expire_at", rule: "timestamp"},
		{name: "batch create item trailing limit", got: batchCreate(with(limitBuy, func(r *models.CreateOrderRequest) {
			r.AttachedRisk = &models.AttachedRiskInput{TrailingStop: &models.TrailingStopInput{DistanceBps: refI32(100), LimitPrice: refPrice("70000")}}
		})), code: orderv1.ErrorCode_ERROR_CODE_TRAILING_CHILD_NOT_MARKET, msg: "attached_risk.trailing_stop.limit_price must be unset when the parent order buys",
			path: "items[0].attached_risk.trailing_stop.limit_price_ticks", rule: "sell_unset"},
	})
}

// Refusals the API answers with no orders ErrorCode, or does not make, keep
// no code.
func TestRefusalsTheAPIAnswersWithoutACodeStayUncoded(t *testing.T) {
	one := uint32(1)
	limitBuy := models.CreateOrderRequest{Symbol: refStr("BTC-USDT"), SymbolID: &one, Side: "buy", OrderType: "limit", Price: refPrice("60000"), Qty: models.QtyFromDecimal("0.001")}
	getKey := func(key models.OrderKey) encodedRefusal {
		req := &orderv1.GetOrderRequest{}
		if err := ApplyOrderKeyToGet(req, key); err != nil {
			return encodedRefusal{err: err}
		}
		return encodedRefusal{encoded: true}
	}
	requireRefusedCases(t, []refusedCase{
		// GetOrder is answered by the orders read service, whose schema
		// refusals carry no orders ErrorDetail.
		{name: "get without a key", got: getKey(models.OrderKey{}), msg: "get requires an OrderKey (OrderKeyByID or OrderKeyByClientID)"},
		// A display quantity of 0 is a plain order to the API.
		{name: "display 0", got: encode(OrderIntentToProto(with(limitBuy, func(r *models.CreateOrderRequest) { r.DisplayQty = refQty(models.QtyFromDecimal("0")) }), 8, 2)),
			msg: "display_qty must be positive"},
		// The API refuses only the later item; the SDK refuses the batch.
		{name: "batch create duplicate client order id", got: encode(BatchCreateOrdersToProto([]models.CreateOrderRequest{
			with(limitBuy, func(r *models.CreateOrderRequest) { r.ClientOrderID = refStr("c1") }),
			with(limitBuy, func(r *models.CreateOrderRequest) { r.ClientOrderID = refStr("c1") }),
		}, nil, nil, 8, 2)), msg: `items[1]: batch_create contains duplicate client_order_id "c1"`},
	})
}

// A request with two mistakes gets the refusal of the mistake the API meets
// first, with that mistake's own code. The API validates a request's schema
// before its handler runs, and answers with its first violation: message
// rules (CEL), then oneof rules, then fields in declaration order. Its
// handler checks follow, in the handler's order (on create and batch create
// items, only the handler's). Batches are refused for too many items first,
// then for the envelope (symbol_id, request_id), then for an empty batch or
// their items in order. A mistake that can't be put on the wire (a label the
// contract has no value for, a price finer than a tick) is refused where the
// SDK meets it, with its own code.
func TestTwoMistakeRefusalsTakeTheFirstMistakeInTheAPIsOrder(t *testing.T) {
	zero := uint32(0)
	one := uint32(1)
	byID := models.OrderKeyByID(FormatID(7))
	bad := refStr("a b")
	badID := "bad id!"
	limitBuy := models.CreateOrderRequest{Symbol: refStr("BTC-USDT"), SymbolID: &one, Side: "buy", OrderType: "limit", Price: refPrice("60000"), Qty: models.QtyFromDecimal("0.001")}
	marketSell := with(limitBuy, func(r *models.CreateOrderRequest) { r.Side, r.OrderType, r.Price = "sell", "market", nil })
	create := func(req models.CreateOrderRequest) encodedRefusal { return encode(OrderIntentToProto(req, 8, 2)) }
	modify := func(symbolID uint32, key models.OrderKey, requestID *string, newPrice *models.PriceInput, risk *models.AttachedRiskInput, behavior, newClientOrderID *string) encodedRefusal {
		return encode(ModifyOrderToProto("BTC-USDT", symbolID, key, nil, requestID, newPrice, nil, risk, false, behavior, newClientOrderID, 8))
	}
	replace := func(symbolID uint32, requestID *string, items ...models.BatchReplaceItem) encodedRefusal {
		return encode(BatchReplaceOrdersToProto(items, symbolID, nil, requestID, 8, "BTC-USDT"))
	}
	ids := func(n int) []uint32 {
		out := make([]uint32, n)
		for i := range out {
			out[i] = uint32(i + 1)
		}
		return out
	}
	triggerIDs := func(n int) []string {
		out := make([]string, n)
		for i := range out {
			out[i] = FormatID(uint64(i + 1))
		}
		return out
	}
	ocoTakeProfitOnly := &models.AttachedRiskInput{OCO: true, TakeProfit: &models.RiskLegInput{TriggerPrice: models.PriceFromDecimal("70000")}}
	ocoBadSource := &models.AttachedRiskInput{OCO: true, TakeProfit: &models.RiskLegInput{TriggerPrice: models.PriceFromDecimal("70000"), TriggerPriceSource: "book"}}
	sixTypes := []string{"stop_loss", "take_profit", "trailing_stop", "twap", "ladder", "pov"}
	twice := []models.BatchReplaceItem{{Key: byID, NewPrice: refPrice("1")}, {Key: byID, NewPrice: refPrice("2")}}
	const (
		badRequestID   = "request_id contains invalid characters; allowed: A-Z a-z 0-9 . _ : / -"
		badChars       = "client_order_id contains invalid characters; allowed: A-Z a-z 0-9 . _ : / -"
		zeroOrderID    = "order_id must be a non-zero public ID"
		zeroTriggerID  = "trigger_id must be a non-zero public ID"
		sideLabel      = "side must be buy or sell"
		noPatch        = "modify requires new_price, new_qty, new_attached_risk, and/or clear_attached_risk"
		noSymbol       = "orders.create requires a resolved non-zero symbol_id"
		quoteBudgetTIF = "max_quote_debit_scaled is only valid for buy market or limit IOC orders"
		ocoShape       = ".oco requires take_profit and exactly one stop leg (stop_loss or trailing_stop)"
		ocoRule        = "risk_policy.oco_requires_tp_and_one_stop"
		scope          = orderv1.ErrorCode_ERROR_CODE_CANCEL_SCOPE_TOO_LARGE
		tooLarge       = orderv1.ErrorCode_ERROR_CODE_BATCH_TOO_LARGE
		invalidSide    = orderv1.ErrorCode_ERROR_CODE_INVALID_SIDE
		tickSize       = orderv1.ErrorCode_ERROR_CODE_PRICE_TICK_SIZE
	)
	requireRefusedCases(t, []refusedCase{
		// Cancel-all-after: its message rule (the timeout) and side (field
		// 4) before request_id (field 5).
		{name: "cancel all after timeout and request_id", got: encode(CancelAllAfterToProto(nil, 5, nil, nil, bad)),
			code: orderv1.ErrorCode_ERROR_CODE_CANCEL_ALL_AFTER_TIMEOUT_INVALID, msg: "cancel_all_after timeout_sec must be 0 or between 10 and 120; received 5", path: "timeout_sec", rule: "cancel_all_after.timeout_range"},
		{name: "cancel all after side and request_id", got: encode(CancelAllAfterToProto(nil, 30, nil, refStr("both"), bad)),
			code: invalidSide, msg: sideLabel},
		// Cancel-all: symbol_ids (field 2) and side (field 3) before
		// request_id; on triggers, request_id (field 5) before trigger_types
		// (field 6).
		{name: "cancel all scope and request_id", got: encode(CancelAllOrdersToProto(nil, ids(101), nil, false, bad)),
			code: scope, msg: "cancel_all accepts at most 100 symbol_ids", path: "symbol_ids", rule: "repeated.max_items"},
		{name: "cancel all side and request_id", got: encode(CancelAllOrdersToProto(nil, nil, refStr("both"), false, bad)),
			code: invalidSide, msg: sideLabel},
		{name: "trigger cancel all scope and request_id", got: encode(CancelAllTriggersToProto(nil, ids(101), nil, nil, false, refStr(""))),
			code: scope, msg: "triggers.cancel_all accepts at most 100 symbol_ids", path: "symbol_ids", rule: "repeated.max_items"},
		{name: "trigger cancel all side and request_id", got: encode(CancelAllTriggersToProto(nil, nil, refStr("both"), nil, false, bad)),
			code: invalidSide, msg: sideLabel},
		{name: "trigger cancel all request_id and type label", got: encode(CancelAllTriggersToProto(nil, nil, nil, []string{"iceberg"}, false, bad)),
			code: validationError, msg: badRequestID, path: "request_id", rule: "string.pattern"},
		{name: "trigger cancel all request_id and six types", got: encode(CancelAllTriggersToProto(nil, nil, nil, sixTypes, false, bad)),
			code: validationError, msg: badRequestID, path: "request_id", rule: "string.pattern"},

		// Modify: the patch rule, then the key oneof and its fields, then
		// request_id (4), new_price_ticks (5), new_attached_risk (7),
		// new_client_order_id (9), symbol_id (10).
		{name: "modify no patch and key client order id", got: modify(1, models.OrderKeyByClientID(badID), nil, nil, nil, nil, nil),
			code: validationError, msg: noPatch, rule: "modify_order.patch_required"},
		{name: "modify no patch and no key", got: modify(1, models.OrderKey{}, nil, nil, nil, nil, nil),
			code: validationError, msg: noPatch, rule: "modify_order.patch_required"},
		{name: "modify key client order id and request_id", got: modify(1, models.OrderKeyByClientID("a b"), bad, refPrice("1"), nil, nil, nil),
			code: orderv1.ErrorCode_ERROR_CODE_INVALID_CLIENT_ORDER_ID, msg: badChars, path: "client_order_id", rule: "string.pattern"},
		{name: "modify order_id 0 and request_id", got: modify(1, models.OrderKeyByID(FormatID(0)), bad, refPrice("1"), nil, nil, nil),
			code: invalidOrderID, msg: zeroOrderID},
		{name: "modify no key and request_id", got: modify(1, models.OrderKey{}, bad, refPrice("1"), nil, nil, nil),
			code: validationError, msg: "modify requires an OrderKey (OrderKeyByID or OrderKeyByClientID)", path: "key", rule: "required"},
		{name: "modify request_id and new_price 0", got: modify(1, byID, bad, refPrice("0"), nil, nil, nil),
			code: validationError, msg: badRequestID, path: "request_id", rule: "string.pattern"},
		{name: "modify new_price 0 and new client order id", got: modify(1, byID, nil, refPrice("0"), nil, nil, &badID),
			code: validationError, msg: "new_price must be positive", path: "new_price_ticks", rule: "int64.gt"},
		{name: "modify new_price 0 and behavior label", got: modify(1, byID, nil, refPrice("0"), nil, refStr("amend"), nil),
			code: validationError, msg: "new_price must be positive", path: "new_price_ticks", rule: "int64.gt"},
		{name: "modify request_id and symbol_id 0", got: modify(0, byID, bad, refPrice("1"), nil, nil, nil),
			code: validationError, msg: badRequestID, path: "request_id", rule: "string.pattern"},
		{name: "modify new_price finer than a tick and oco shape", got: modify(1, byID, nil, refPrice("1.0000000001"), ocoTakeProfitOnly, nil, nil),
			code: tickSize, msg: "new_price supports at most 9 decimal places: 1.0000000001"},
		{name: "modify oco shape and leg price source label", got: modify(1, byID, nil, nil, ocoBadSource, nil, nil),
			code: validationError, msg: "new_attached_risk" + ocoShape, path: "new_attached_risk", rule: ocoRule},

		// Create: CreateOrder's handler order (symbol_id, side, sizing,
		// client_order_id, fee asset, STP, execution, ioc_only, limit price,
		// peg, attached risk).
		{name: "create symbol_id 0 and qty 0", got: create(with(limitBuy, func(r *models.CreateOrderRequest) { r.SymbolID, r.Qty = &zero, models.QtyFromDecimal("0") })),
			code: validationError, msg: noSymbol, path: "order.symbol_id", rule: "required"},
		{name: "create symbol_id 0 and side label", got: create(with(limitBuy, func(r *models.CreateOrderRequest) { r.SymbolID, r.Side = &zero, "hold" })),
			code: validationError, msg: noSymbol, path: "order.symbol_id", rule: "required"},
		{name: "create symbol_id 0 and quote budget on a sell", got: create(with(marketSell, func(r *models.CreateOrderRequest) {
			r.SymbolID, r.Qty, r.MaxQuoteDebitScaled = &zero, models.QtyInput{}, models.QtyFromQuoteDecimal("10")
		})), code: validationError, msg: noSymbol, path: "order.symbol_id", rule: "required"},
		{name: "create quote budget 0 on a sell", got: create(with(marketSell, func(r *models.CreateOrderRequest) {
			r.Qty, r.MaxQuoteDebitScaled = models.QtyInput{}, models.QtyFromQuoteScaled(0, 2)
		})), code: orderv1.ErrorCode_ERROR_CODE_BAD_QTY, msg: "max_quote_debit_scaled must be positive", path: "order.max_quote_debit_scaled", rule: "positive"},
		{name: "create quote proceeds 0 on a buy", got: create(with(limitBuy, func(r *models.CreateOrderRequest) {
			r.OrderType, r.Price, r.Qty, r.QuoteProceedsScaled = "market", nil, models.QtyInput{}, models.QtyFromQuoteScaled(0, 2)
		})), code: orderv1.ErrorCode_ERROR_CODE_BAD_QTY, msg: "quote_proceeds_scaled must be positive", path: "order.quote_proceeds_scaled", rule: "positive"},
		{name: "create quote budget on a limit GTC and price 0", got: create(with(limitBuy, func(r *models.CreateOrderRequest) {
			r.Price, r.Qty, r.MaxQuoteDebitScaled = refPrice("0"), models.QtyInput{}, models.QtyFromQuoteDecimal("10")
		})), code: validationError, msg: quoteBudgetTIF, path: "order.max_quote_debit_scaled", rule: "ioc_only"},
		{name: "create gtd without expiry and price 0", got: create(with(limitBuy, func(r *models.CreateOrderRequest) { r.TIF, r.Price = refStr("gtd"), refPrice("0") })),
			code: orderv1.ErrorCode_ERROR_CODE_INVALID_TIME_IN_FORCE, msg: "tif='gtd' requires expires_at", path: "order.limit_gtd.expire_at", rule: "timestamp"},
		{name: "create quote budget on a limit GTC and display finer than the scale", got: create(with(limitBuy, func(r *models.CreateOrderRequest) {
			r.Qty, r.MaxQuoteDebitScaled, r.DisplayQty = models.QtyInput{}, models.QtyFromQuoteDecimal("10"), refQty(models.QtyFromDecimal("0.000000001"))
		})), code: validationError, msg: quoteBudgetTIF, path: "order.max_quote_debit_scaled", rule: "ioc_only"},
		{name: "create oco shape and leg price source label", got: create(with(limitBuy, func(r *models.CreateOrderRequest) { r.AttachedRisk = ocoBadSource })),
			code: validationError, msg: "attached_risk" + ocoShape, path: "order.attached_risk.oco", rule: "oco_legs"},
		// A missing side (the side check), size (sizing) and order type
		// (execution) are met in CreateOrder's order; an unknown order type
		// label can't be put on the wire and is refused where it is met.
		{name: "create no size and no order type", got: create(with(limitBuy, func(r *models.CreateOrderRequest) { r.Qty, r.OrderType = models.QtyInput{}, "" })),
			code: validationError, msg: noSize, path: "order.sizing", rule: "required"},
		{name: "create no side and no size", got: create(with(limitBuy, func(r *models.CreateOrderRequest) { r.Side, r.Qty = "", models.QtyInput{} })),
			code: invalidSide, msg: noSide, path: "order.side", rule: "defined"},
		{name: "create no side and no order type", got: create(with(limitBuy, func(r *models.CreateOrderRequest) { r.Side, r.OrderType = "", "" })),
			code: invalidSide, msg: noSide, path: "order.side", rule: "defined"},
		{name: "create symbol_id 0 and no side", got: create(with(limitBuy, func(r *models.CreateOrderRequest) { r.SymbolID, r.Side = &zero, "" })),
			code: validationError, msg: noSymbol, path: "order.symbol_id", rule: "required"},
		{name: "create symbol_id 0 and no size", got: create(with(limitBuy, func(r *models.CreateOrderRequest) { r.SymbolID, r.Qty = &zero, models.QtyInput{} })),
			code: validationError, msg: noSymbol, path: "order.symbol_id", rule: "required"},
		{name: "create no order type and client order id", got: create(with(limitBuy, func(r *models.CreateOrderRequest) { r.OrderType, r.ClientOrderID = "", &badID })),
			code: orderv1.ErrorCode_ERROR_CODE_INVALID_CLIENT_ORDER_ID, msg: badChars, path: "order.client_order_id", rule: "format"},
		{name: "create no order type and price finer than a tick", got: create(with(limitBuy, func(r *models.CreateOrderRequest) { r.OrderType, r.Price = "", refPrice("1.0000000001") })),
			code: validationError, msg: noOrderType, path: "order.execution", rule: "required"},
		{name: "create no order type and tif label", got: create(with(limitBuy, func(r *models.CreateOrderRequest) { r.OrderType, r.TIF = "", refStr("day") })),
			code: validationError, msg: noOrderType, path: "order.execution", rule: "required"},
		{name: "create order type label and no size", got: create(with(limitBuy, func(r *models.CreateOrderRequest) { r.OrderType, r.Qty = "stop", models.QtyInput{} })),
			code: orderv1.ErrorCode_ERROR_CODE_INVALID_ORDER_TYPE, msg: "order_type must be 'limit' or 'market'"},
		{name: "preview no size and no order type", got: encode(PreviewOrderToProto(with(limitBuy, func(r *models.CreateOrderRequest) { r.Qty, r.OrderType = models.QtyInput{}, "" }), 8, 2)),
			code: validationError, msg: noSize, path: "order.sizing", rule: "required"},
		{name: "batch create item no size and no order type", got: encode(BatchCreateOrdersToProto([]models.CreateOrderRequest{with(limitBuy, func(r *models.CreateOrderRequest) { r.Qty, r.OrderType = models.QtyInput{}, "" })}, nil, nil, 8, 2)),
			code: validationError, msg: noSize, path: "items[0].sizing", rule: "required"},

		// Batches: too many items, then the envelope, then an empty batch or
		// the items in order.
		{name: "batch create too large and request_id", got: encode(BatchCreateOrdersToProto(make([]models.CreateOrderRequest, MaxBatchCreateItems+1), nil, bad, 8, 2)),
			code: tooLarge, msg: "batch_create accepts at most 20 items"},
		{name: "batch create request_id and item qty 0", got: encode(BatchCreateOrdersToProto([]models.CreateOrderRequest{with(limitBuy, func(r *models.CreateOrderRequest) { r.Qty = models.QtyFromDecimal("0") })}, nil, &badID, 8, 2)),
			code: validationError, msg: "request_id contains invalid characters; allowed: A-Z a-z 0-9 . _ : / -", path: "request_id", rule: "format"},
		{name: "batch create request_id and item side label", got: encode(BatchCreateOrdersToProto([]models.CreateOrderRequest{with(limitBuy, func(r *models.CreateOrderRequest) { r.Side = "hold" })}, nil, bad, 8, 2)),
			code: validationError, msg: badRequestID, path: "request_id", rule: "format"},
		{name: "batch create request_id and item symbol_id 0", got: encode(BatchCreateOrdersToProto([]models.CreateOrderRequest{with(limitBuy, func(r *models.CreateOrderRequest) { r.SymbolID = &zero })}, nil, bad, 8, 2)),
			code: validationError, msg: badRequestID, path: "request_id", rule: "format"},
		{name: "batch create request_id and empty", got: encode(BatchCreateOrdersToProto(nil, nil, bad, 8, 2)),
			code: validationError, msg: badRequestID, path: "request_id", rule: "format"},
		{name: "batch create item symbol_id 0 and later item side label", got: encode(BatchCreateOrdersToProto([]models.CreateOrderRequest{
			with(limitBuy, func(r *models.CreateOrderRequest) { r.SymbolID = &zero }),
			with(limitBuy, func(r *models.CreateOrderRequest) { r.Side = "hold" }),
		}, nil, nil, 8, 2)), code: validationError, msg: noSymbol, path: "items[0].symbol_id", rule: "required"},
		{name: "batch cancel too large and request_id", got: encode(BatchCancelOrdersToProto(make([]models.BatchCancelItem, MaxBatchCancelItems+1), nil, bad)),
			code: tooLarge, msg: "batch_cancel accepts at most 50 items"},
		{name: "batch cancel request_id and empty", got: encode(BatchCancelOrdersToProto(nil, nil, bad)),
			code: validationError, msg: badRequestID, path: "request_id", rule: "string.pattern"},
		{name: "batch cancel request_id and item without a key", got: encode(BatchCancelOrdersToProto([]models.BatchCancelItem{{}}, nil, bad)),
			code: validationError, msg: badRequestID, path: "request_id", rule: "string.pattern"},
		{name: "batch cancel request_id and item key client order id", got: encode(BatchCancelOrdersToProto([]models.BatchCancelItem{{Key: models.OrderKeyByClientID(badID)}}, nil, &badID)),
			code: validationError, msg: badRequestID, path: "request_id", rule: "string.pattern"},
		{name: "batch cancel item without a key and later item order_id 0", got: encode(BatchCancelOrdersToProto([]models.BatchCancelItem{{}, {Key: models.OrderKeyByID(FormatID(0))}}, nil, nil)),
			code: validationError, msg: "each batch cancel item requires an OrderKey (OrderKeyByID or OrderKeyByClientID)", path: "items[0]", rule: "batch_cancel_item.key_required"},
		{name: "batch replace too large and request_id", got: replace(1, bad, make([]models.BatchReplaceItem, MaxBatchReplaceItems+1)...),
			code: tooLarge, msg: "batch_replace accepts at most 50 items"},
		{name: "batch replace request_id and empty", got: replace(1, bad),
			code: validationError, msg: badRequestID, path: "request_id", rule: "string.pattern"},
		{name: "batch replace symbol_id 0 and request_id", got: replace(0, bad, models.BatchReplaceItem{Key: byID, NewPrice: refPrice("1")}),
			code: validationError, msg: "batch_replace requires a resolved symbol_id", path: "symbol_id", rule: "uint32.gt"},
		{name: "batch replace request_id and item without a key", got: replace(1, bad, models.BatchReplaceItem{NewPrice: refPrice("1")}),
			code: validationError, msg: badRequestID, path: "request_id", rule: "string.pattern"},
		{name: "batch replace request_id and item key client order id", got: replace(1, &badID, models.BatchReplaceItem{Key: models.OrderKeyByClientID(badID), NewPrice: refPrice("1")}),
			code: validationError, msg: badRequestID, path: "request_id", rule: "string.pattern"},
		{name: "batch replace item without a patch or a key", got: replace(1, nil, models.BatchReplaceItem{}),
			code: validationError, msg: "each batch item requires new_price, new_qty, new_attached_risk, and/or clear_attached_risk", path: "items[0]", rule: "batch_replace_item.patch_required"},
		{name: "batch replace item alone without a patch or a key", got: encode(BatchReplaceItemToProto(models.BatchReplaceItem{}, 8)),
			code: validationError, msg: "each batch item requires new_price, new_qty, new_attached_risk, and/or clear_attached_risk", rule: "batch_replace_item.patch_required"},
		{name: "batch replace item without a key and later item price finer than a tick", got: replace(1, nil, models.BatchReplaceItem{NewPrice: refPrice("1")}, models.BatchReplaceItem{Key: byID, NewPrice: refPrice("1.0000000001")}),
			code: validationError, msg: "each batch item requires an OrderKey (OrderKeyByID or OrderKeyByClientID)", path: "items[0].key", rule: "required"},
		// Batch replace targets: the request's message rule, after too many
		// items and before its fields and its items' rules.
		{name: "batch replace too large and same target twice", got: replace(1, nil, append(make([]models.BatchReplaceItem, MaxBatchReplaceItems), twice...)...),
			code: tooLarge, msg: "batch_replace accepts at most 50 items"},
		{name: "batch replace same target twice and symbol_id 0", got: replace(0, nil, twice...),
			code: validationError, msg: sameTarget(0, 1, `order_id "`+FormatID(7)+`"`), rule: uniqueTargets},
		{name: "batch replace same target twice and request_id", got: replace(1, bad, twice...),
			code: validationError, msg: sameTarget(0, 1, `order_id "`+FormatID(7)+`"`), rule: uniqueTargets},
		{name: "batch replace same client order id with a bad character twice", got: replace(1, nil, models.BatchReplaceItem{Key: models.OrderKeyByClientID("a b"), NewPrice: refPrice("1")}, models.BatchReplaceItem{Key: models.OrderKeyByClientID("a b"), NewPrice: refPrice("1")}),
			code: validationError, msg: sameTarget(0, 1, `client_order_id "a b"`), rule: uniqueTargets},
		{name: "batch replace item without a patch and same target twice", got: replace(1, nil, models.BatchReplaceItem{Key: byID}, models.BatchReplaceItem{Key: byID, NewPrice: refPrice("1")}),
			code: validationError, msg: sameTarget(0, 1, `order_id "`+FormatID(7)+`"`), rule: uniqueTargets},
		{name: "batch replace item new_price 0 and same target twice", got: replace(1, nil, models.BatchReplaceItem{Key: byID, NewPrice: refPrice("0")}, models.BatchReplaceItem{Key: byID, NewPrice: refPrice("1")}),
			code: validationError, msg: sameTarget(0, 1, `order_id "`+FormatID(7)+`"`), rule: uniqueTargets},
		{name: "batch replace same target twice and sub-account 0", got: encode(BatchReplaceOrdersToProto(twice, 1, refStr(FormatID(0)), nil, 8, "BTC-USDT")),
			code: validationError, msg: sameTarget(0, 1, `order_id "`+FormatID(7)+`"`), rule: uniqueTargets},
		// An order ID that is no public ID can't be put on the wire: it names
		// no target, and is refused where its item is met.
		{name: "batch replace same order_id not base58 twice", got: replace(1, nil, models.BatchReplaceItem{Key: models.OrderKeyByID("a b"), NewPrice: refPrice("1")}, models.BatchReplaceItem{Key: models.OrderKeyByID("a b"), NewPrice: refPrice("1")}),
			code: invalidOrderID, msg: "items[0]: order_id must be a base58 public ID, without spaces; pass an integer ID through FormatID"},
		{name: "batch replace item order_id not base58 and later same target twice", got: replace(1, nil, models.BatchReplaceItem{Key: models.OrderKeyByID("a b"), NewPrice: refPrice("1")}, twice[0], twice[1]),
			code: validationError, msg: sameTarget(1, 2, `order_id "`+FormatID(7)+`"`), rule: uniqueTargets},
		{name: "trigger batch cancel too large and request_id", got: encode(BatchCancelTriggersToProto(triggerIDs(MaxBatchCancelTriggers+1), nil, bad)),
			code: tooLarge, msg: "triggers.batch_cancel accepts at most 50 items"},
		{name: "trigger batch cancel request_id and empty", got: encode(BatchCancelTriggersToProto(nil, nil, bad)),
			code: validationError, msg: badRequestID, path: "request_id", rule: "string.pattern"},
		{name: "trigger batch cancel request_id and trigger_id 0", got: encode(BatchCancelTriggersToProto([]string{FormatID(0)}, nil, bad)),
			code: validationError, msg: badRequestID, path: "request_id", rule: "string.pattern"},
		// The sub-account is checked by the handler, after the schema.
		{name: "trigger batch cancel trigger_id 0 and sub-account 0", got: encode(BatchCancelTriggersToProto([]string{FormatID(0)}, refStr(FormatID(0)), nil)),
			code: validationError, msg: zeroTriggerID, path: "trigger_ids[0]", rule: "fixed64.gt"},
		{name: "trigger batch cancel request_id and sub-account 0", got: encode(BatchCancelTriggersToProto([]string{FormatID(2)}, refStr(FormatID(0)), bad)),
			code: validationError, msg: badRequestID, path: "request_id", rule: "string.pattern"},

		// Triggers: trigger_id and symbol_id are field 1; a TWAP's or POV's
		// shape is checked before the schema.
		{name: "trigger modify trigger_id 0 and price finer than a tick", got: encode(ModifyTriggerToProto(FormatID(0), 1, "BTC-USDT", nil, ModifyTriggerOptions{TriggerPrice: refPrice("1.0000000001")})),
			code: validationError, msg: zeroTriggerID, path: "trigger_id", rule: "fixed64.gt"},
		{name: "trigger modify trigger_id 0 and nothing to change", got: encode(ModifyTriggerToProto(FormatID(0), 1, "BTC-USDT", nil, ModifyTriggerOptions{})),
			code: validationError, msg: zeroTriggerID, path: "trigger_id", rule: "fixed64.gt"},
		{name: "trigger create symbol_id 0 and side label", got: encode(CreateTriggerToProto(0, "BTC-USDT", "stop_loss", refPrice("60000"), "hold", models.QtyFromDecimal("0.001"), "market", nil, "", "", nil, nil, false, 8, CreateTriggerOptions{})),
			code: validationError, msg: "triggers.create requires a resolved non-zero symbol_id", path: "trigger.symbol_id", rule: "uint32.gt"},
		// The trigger type picks the strategy, the trigger's oneof, which
		// the API checks before its fields.
		{name: "trigger create symbol_id 0 and type label", got: encode(CreateTriggerToProto(0, "BTC-USDT", "iceberg", refPrice("60000"), "sell", models.QtyFromDecimal("0.001"), "market", nil, "", "", nil, nil, false, 8, CreateTriggerOptions{})),
			code: orderv1.ErrorCode_ERROR_CODE_INVALID_TRIGGER_TYPE, msg: "trigger_type must be stop_loss, take_profit, trailing_stop, twap, ladder, or pov"},
		// An option or label no field carries is checked before the
		// trigger's fields too.
		{name: "trigger create symbol_id 0 and a trailing stop's time in force", got: encode(CreateTriggerToProto(0, "BTC-USDT", "trailing_stop", nil, "sell", models.QtyFromDecimal("0.001"), "", nil, "", "gtc", nil, nil, false, 8, CreateTriggerOptions{TrailingDistanceBps: refI32(100)})),
			code: orderv1.ErrorCode_ERROR_CODE_INVALID_TIME_IN_FORCE, msg: "tif=gtc applies only to limit children; a market child or trailing_stop executes IOC"},
		{name: "trigger create twap duration and symbol_id 0", got: encode(CreateTriggerToProto(0, "BTC-USDT", "twap", nil, "buy", models.QtyFromDecimal("0.001"), "market", nil, "", "", nil, nil, false, 8, CreateTriggerOptions{TwapDurationMs: refI64(999), TwapSliceIntervalMs: refI64(100)})),
			code: orderv1.ErrorCode_ERROR_CODE_TWAP_DURATION_INVALID, msg: "twap_duration_ms 999 is outside 1000..9223372036854775807"},
		{name: "oco symbol_id 0 and side label", got: encode(CreateOcoToProto(0, models.CreateOcoInput{Symbol: "BTC-USDT", Side: "hold", Qty: models.QtyFromDecimal("0.001")}, nil, 8)),
			code: validationError, msg: "triggers.create_oco requires a resolved non-zero symbol_id", path: "oco.symbol_id", rule: "uint32.gt"},
	})
}

// Items whose targets the API's unique_targets rule tells apart are encoded:
// client order IDs are compared exactly, case included, and an order ID and a
// client order ID never name the same target.
func TestBatchReplaceTargetsTheAPITellsApartAreEncoded(t *testing.T) {
	item := func(key models.OrderKey) models.BatchReplaceItem {
		return models.BatchReplaceItem{Key: key, NewPrice: refPrice("1")}
	}
	for name, items := range map[string][]models.BatchReplaceItem{
		"client order IDs differing in case":            {item(models.OrderKeyByClientID("c1")), item(models.OrderKeyByClientID("C1"))},
		"an order ID and a client order ID spelling it": {item(models.OrderKeyByID(FormatID(7))), item(models.OrderKeyByClientID(FormatID(7)))},
		"two order IDs": {item(models.OrderKeyByID(FormatID(7))), item(models.OrderKeyByID(FormatID(8)))},
	} {
		req, err := BatchReplaceOrdersToProto(items, 1, nil, nil, 8, "BTC-USDT")
		if err != nil || len(req.GetItems()) != len(items) {
			t.Errorf("%s: (%d items, %v), want %d items encoded", name, len(req.GetItems()), err, len(items))
		}
	}
}
