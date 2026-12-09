package codecs

import (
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
}

func requireRefusedCases(t *testing.T, cases []refusedCase) {
	t.Helper()
	for _, tc := range cases {
		if tc.got.encoded {
			t.Errorf("%s: a request was encoded, want none", tc.name)
		}
		requireLocalRefusal(t, localRefusal{name: tc.name, err: tc.got.err, code: tc.code, msg: tc.msg, path: tc.path, rule: tc.rule})
	}
}

const (
	validationError = orderv1.ErrorCode_ERROR_CODE_VALIDATION_ERROR
	invalidOrderID  = orderv1.ErrorCode_ERROR_CODE_INVALID_ORDER_ID
)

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
		{name: "oco symbol_id 0", got: encode(CreateOcoToProto(0, models.CreateOcoInput{Symbol: "BTC-USDT", Side: "sell", Qty: models.QtyFromDecimal("0.001")}, nil, 8)),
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
		{name: "cancel order_id 0", got: cancelKey(models.OrderKeyByID(FormatID(0))),
			code: invalidOrderID, msg: zeroOrderID},
		{name: "batch cancel item without a key", got: batchCancel(nil, models.BatchCancelItem{Key: byID}, models.BatchCancelItem{}),
			code: validationError, msg: batchCancelNoKey, path: "items[1]", rule: batchCancelKeyRule},
		{name: "batch cancel item order_id 0", got: batchCancel(nil, models.BatchCancelItem{Key: models.OrderKeyByID(FormatID(0))}),
			code: invalidOrderID, msg: zeroOrderID},
		{name: "batch cancel item alone without a key", got: encode(BatchCancelItemToProto(models.BatchCancelItem{})),
			code: validationError, msg: batchCancelNoKey, rule: batchCancelKeyRule},
		{name: "batch replace item without a key", got: replace(1, nil, models.BatchReplaceItem{NewPrice: refPrice("1")}),
			code: validationError, msg: batchReplaceNoKey, path: "items[0].key", rule: "required"},
		{name: "batch replace item order_id 0", got: replace(1, nil, models.BatchReplaceItem{Key: byID, NewPrice: refPrice("1")}, models.BatchReplaceItem{Key: models.OrderKeyByID(FormatID(0)), NewPrice: refPrice("1")}),
			code: invalidOrderID, msg: zeroOrderID},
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
		{name: "batch replace item without a patch", got: replace(1, nil, models.BatchReplaceItem{Key: byID, NewPrice: refPrice("1")}, models.BatchReplaceItem{Key: byID}),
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
		{name: "batch cancel order_id not base58", got: encode(BatchCancelOrdersToProto([]models.BatchCancelItem{{Key: models.OrderKeyByID("a b")}}, nil, nil)), code: orderID, msg: notBase58},
		{name: "batch replace order_id not canonical", got: replace(models.BatchReplaceItem{Key: models.OrderKeyByID("1" + FormatID(7)), NewPrice: refPrice("1")}), code: orderID, msg: notCanonical},

		// A client order ID's format names its field.
		// An order key's or a new client order ID's refusal names the field
		// and the protovalidate rule the API answers on these calls.
		{name: "get key client order id", got: getKey(models.OrderKeyByClientID("a b")), code: clientOrderID, msg: badChars, path: "client_order_id", rule: "string.pattern"},
		{name: "cancel key client order id", got: cancelKey(models.OrderKeyByClientID(tooLongID)), code: clientOrderID, msg: tooLong, path: "client_order_id", rule: "string.max_len"},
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
			code: clientOrderID, msg: badChars, path: "client_order_id", rule: "string.pattern"},
		{name: "batch replace item key client order id", got: replace(models.BatchReplaceItem{Key: models.OrderKeyByClientID(tooLongID), NewPrice: refPrice("1")}),
			code: clientOrderID, msg: tooLong, path: "items[0].client_order_id", rule: "string.max_len"},
		{name: "batch replace item new client order id", got: replace(models.BatchReplaceItem{Key: byID, NewPrice: refPrice("1")}, models.BatchReplaceItem{Key: byID, NewPrice: refPrice("1"), NewClientOrderID: &tooLongID}),
			code: clientOrderID, msg: newTooLong, path: "items[1].new_client_order_id", rule: "string.max_len"},
		{name: "batch replace item alone new client order id", got: encode(BatchReplaceItemToProto(models.BatchReplaceItem{Key: byID, NewPrice: refPrice("1"), NewClientOrderID: &tooLongID}, 8)),
			code: clientOrderID, msg: newTooLong, path: "new_client_order_id", rule: "string.max_len"},
		{name: "get order_id 0", got: getKey(models.OrderKeyByID(FormatID(0))), code: orderID, msg: "order_id must be a non-zero public ID"},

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
		}, nil, nil, 8, 2)), msg: `batch_create contains duplicate client_order_id "c1"`},
	})
}
