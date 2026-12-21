package codecs

import (
	"testing"

	orderv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/orders/v1"
	"github.com/Fabric-Labs/polyester-sdk-go/models"
)

// The API checks a request's sub-account in its handler: after the request's
// schema, before the handler's own checks. A sub-account of 0 keeps its
// refusal when it is the only mistake, and is refused in that place when the
// request has another: after a schema mistake, before a handler mistake. On
// CreateOrder, whose schema the API checks only for an order, it comes first.
// A TWAP's or POV's shape, which the API checks before the schema, comes
// before it.
func TestSubAccountZeroIsRefusedWhereTheAPIChecksIt(t *testing.T) {
	one := uint32(1)
	zeroSub := refStr(accID(0))
	bad := refStr("a b")
	byID := models.OrderKeyByID(ordID(7))
	limitBuy := models.CreateOrderRequest{Symbol: refStr("BTC-USDT"), SymbolID: &one, Side: "buy", OrderType: "limit", Price: refPrice("60000"), Qty: models.QtyFromDecimal("0.001"), SubAccountID: zeroSub}
	marketSell := with(limitBuy, func(r *models.CreateOrderRequest) { r.Side, r.OrderType, r.Price = "sell", "market", nil })
	modify := func(newPrice *models.PriceInput, risk *models.AttachedRiskInput) encodedRefusal {
		return encode(ModifyOrderToProto("BTC-USDT", 1, byID, zeroSub, nil, newPrice, nil, risk, false, nil, nil, 8))
	}
	trigger := func(kind, side string, qty models.QtyInput, limitPrice *models.PriceInput, opts CreateTriggerOptions) encodedRefusal {
		var triggerPrice *models.PriceInput
		if kind == "stop_loss" || kind == "take_profit" {
			triggerPrice = refPrice("60000")
		}
		orderType := ""
		if triggerPrice != nil {
			orderType = "market"
		}
		return encode(CreateTriggerToProto(1, "BTC-USDT", kind, triggerPrice, side, qty, orderType, limitPrice, "", "", zeroSub, nil, false, 8, opts))
	}
	oco := func(edit func(*models.CreateOcoInput)) encodedRefusal {
		in := models.CreateOcoInput{
			Symbol: "BTC-USDT", Side: "sell", Qty: models.QtyFromDecimal("0.001"),
			TakeProfit: models.RiskLegInput{TriggerPrice: models.PriceFromDecimal("70000")},
			StopLoss:   models.RiskLegInput{TriggerPrice: models.PriceFromDecimal("50000")},
		}
		edit(&in)
		return encode(CreateOcoToProto(1, in, zeroSub, 8))
	}
	trailingBuy := &models.AttachedRiskInput{TrailingStop: &models.TrailingStopInput{DistanceBps: refI32(100), LimitPrice: refPrice("0")}}
	const (
		zeroSubMsg   = "sub_account_id must be a non-zero \"acc_\" public ID"
		badRequestID = "request_id contains invalid characters; allowed: A-Z a-z 0-9 . _ : / -"
		triggerQty   = orderv1.ErrorCode_ERROR_CODE_TRIGGER_QTY_INVALID
	)
	requireRefusedCases(t, []refusedCase{
		// The only mistake: the refusal is unchanged.
		{name: "modify sub-account 0 alone", got: modify(refPrice("1"), nil), msg: zeroSubMsg},
		{name: "cancel all sub-account 0 alone", got: encode(CancelAllOrdersToProto(zeroSub, nil, nil, false, nil)), msg: zeroSubMsg},
		{name: "trigger cancel all sub-account 0 alone", got: encode(CancelAllTriggersToProto(zeroSub, nil, nil, nil, false, nil)), msg: zeroSubMsg},
		{name: "trigger batch cancel sub-account 0 alone", got: encode(BatchCancelTriggersToProto([]string{trgID(2)}, zeroSub, nil)),
			code: orderv1.ErrorCode_ERROR_CODE_INVALID_ARGUMENT, msg: zeroSubMsg},

		// Create: the sub-account first.
		{name: "create sub-account 0 and qty 0", got: encode(CreateOrderToProto(with(limitBuy, func(r *models.CreateOrderRequest) { r.Qty = models.QtyFromDecimal("0") }), 8, 2)),
			msg: zeroSubMsg},
		{name: "create sub-account 0 and side label", got: encode(CreateOrderToProto(with(limitBuy, func(r *models.CreateOrderRequest) { r.Side = "hold" }), 8, 2)),
			msg: zeroSubMsg},
		{name: "batch create request_id and sub-account 0", got: encode(BatchCreateOrdersToProto([]models.CreateOrderRequest{with(limitBuy, func(r *models.CreateOrderRequest) { r.SubAccountID = nil })}, zeroSub, bad, 8, 2)),
			code: validationError, msg: badRequestID, path: "request_id", rule: "format"},
		{name: "batch create sub-account 0 and item qty 0", got: encode(BatchCreateOrdersToProto([]models.CreateOrderRequest{with(limitBuy, func(r *models.CreateOrderRequest) { r.SubAccountID, r.Qty = nil, models.QtyFromDecimal("0") })}, zeroSub, nil, 8, 2)),
			msg: zeroSubMsg},

		// Preview: the sub-account first, as on a create.
		{name: "preview sub-account 0 and qty 0", got: encode(PreviewOrderToProto(with(limitBuy, func(r *models.CreateOrderRequest) { r.Qty = models.QtyFromDecimal("0") }), 8, 2)),
			msg: zeroSubMsg},
		{name: "preview sub-account 0 and no size", got: encode(PreviewOrderToProto(with(limitBuy, func(r *models.CreateOrderRequest) { r.Qty = models.QtyInput{} }), 8, 2)),
			msg: zeroSubMsg},
		{name: "preview sub-account 0 and sell slippage 10000", got: encode(PreviewOrderToProto(with(marketSell, func(r *models.CreateOrderRequest) { r.MaxSlippageBps = refI32(10_000) }), 8, 2)),
			msg: zeroSubMsg},

		// Modify and batch replace: the schema, then the sub-account, then a
		// handler mistake.
		{name: "modify sub-account 0 and new_price 0", got: modify(refPrice("0"), nil),
			code: orderv1.ErrorCode_ERROR_CODE_BAD_PRICE, msg: "new_price must be positive", path: "new_price_ticks", rule: "int64.gt"},
		// A value off the pair's grid is the modify handler's to refuse,
		// after the sub-account.
		{name: "modify sub-account 0 and new_price finer than a tick", got: modify(refPrice("1.0000000001"), nil),
			msg: zeroSubMsg},
		{name: "modify sub-account 0 and trailing limit 0", got: modify(nil, trailingBuy),
			msg: zeroSubMsg},
		{name: "batch replace sub-account 0 and item without a patch", got: encode(BatchReplaceOrdersToProto([]models.BatchReplaceItem{{Key: byID}}, 1, zeroSub, nil, 8, "BTC-USDT")),
			code: validationError, msg: "each batch item requires new_price, new_qty, new_attached_risk, and/or clear_attached_risk", path: "items[0]", rule: "batch_replace_item.patch_required"},
		{name: "batch replace sub-account 0 and item trailing limit 0", got: encode(BatchReplaceOrdersToProto([]models.BatchReplaceItem{{Key: byID, NewAttachedRisk: trailingBuy}}, 1, zeroSub, nil, 8, "BTC-USDT")),
			msg: zeroSubMsg},

		// Cancels: the sub-account after every field.
		{name: "batch cancel sub-account 0 and request_id", got: encode(BatchCancelOrdersToProto([]models.BatchCancelItem{{Key: byID}}, zeroSub, bad)),
			code: validationError, msg: badRequestID, path: "request_id", rule: "string.pattern"},
		{name: "batch cancel sub-account 0 and item without a key", got: encode(BatchCancelOrdersToProto([]models.BatchCancelItem{{}}, zeroSub, nil)),
			code: validationError, msg: "each batch cancel item requires an OrderKey (OrderKeyByID or OrderKeyByClientID)", path: "items[0]", rule: "batch_cancel_item.key_required"},
		{name: "cancel all sub-account 0 and request_id", got: encode(CancelAllOrdersToProto(zeroSub, nil, nil, false, bad)),
			code: validationError, msg: badRequestID, path: "request_id", rule: "string.pattern"},
		{name: "cancel all after sub-account 0 and request_id", got: encode(CancelAllAfterToProto(zeroSub, 30, nil, nil, bad)),
			code: validationError, msg: badRequestID, path: "request_id", rule: "string.pattern"},
		{name: "trigger cancel all sub-account 0 and request_id", got: encode(CancelAllTriggersToProto(zeroSub, nil, nil, nil, false, bad)),
			code: validationError, msg: badRequestID, path: "request_id", rule: "string.pattern"},
		{name: "trigger cancel all sub-account 0 and six trigger types", got: encode(CancelAllTriggersToProto(zeroSub, nil, nil, []string{"stop_loss", "take_profit", "trailing_stop", "twap", "ladder", "pov"}, false, nil)),
			code: validationError, msg: "triggers.cancel_all accepts at most 5 trigger_types", path: "trigger_types", rule: "repeated.max_items"},

		// Triggers: the schema, then the sub-account, then a handler mistake;
		// a POV's shape before all of them.
		{name: "trigger create sub-account 0 and qty 0", got: trigger("stop_loss", "sell", models.QtyFromDecimal("0"), nil, CreateTriggerOptions{}),
			code: triggerQty, msg: "qty must be positive"},
		{name: "trigger create sub-account 0 and buy trailing stop without a limit", got: trigger("trailing_stop", "buy", models.QtyFromDecimal("0.001"), nil, CreateTriggerOptions{TrailingDistanceBps: refI32(100)}),
			msg: zeroSubMsg},
		{name: "trigger create sub-account 0 and sell slippage 10000", got: trigger("stop_loss", "sell", models.QtyFromDecimal("0.001"), nil, CreateTriggerOptions{MaxSlippageBps: refI32(10_000)}),
			msg: zeroSubMsg},
		{name: "trigger create sub-account 0 and a sell's base fee", got: trigger("stop_loss", "sell", models.QtyFromDecimal("0.001"), nil, CreateTriggerOptions{FeeAsset: refStr("base")}),
			msg: zeroSubMsg},
		{name: "trigger create pov sub-account 0 and a sell's base fee", got: trigger("pov", "sell", models.QtyFromDecimal("0.001"), refPrice("60000"), CreateTriggerOptions{FeeAsset: refStr("base"), PovParticipationRateBps: refI32(1_000), PovDurationMs: refI64(60_000)}),
			code: orderv1.ErrorCode_ERROR_CODE_FEE_ASSET_NOT_ALLOWED, msg: "fee_asset=base is only valid for buy triggers; a sell pays its fee in quote", path: "trigger.fee_asset", rule: "sell_quote_only"},
		{name: "oco sub-account 0 and qty 0", got: oco(func(in *models.CreateOcoInput) { in.Qty = models.QtyFromDecimal("0") }),
			code: triggerQty, msg: "qty must be positive", path: "oco.qty_scaled", rule: "int64.gt"},
		{name: "oco sub-account 0 and stp decrement", got: oco(func(in *models.CreateOcoInput) { in.SelfTradePreventionMode = refStr("decrement") }),
			msg: zeroSubMsg},
		{name: "oco sub-account 0 and leg mark price", got: oco(func(in *models.CreateOcoInput) { in.StopLoss.TriggerPriceSource = "mark" }),
			msg: zeroSubMsg},
		{name: "trigger modify sub-account 0 and trigger price 0", got: encode(ModifyTriggerToProto(trgID(2), 1, "BTC-USDT", zeroSub, ModifyTriggerOptions{TriggerPrice: refPrice("0")})),
			code: orderv1.ErrorCode_ERROR_CODE_TRIGGER_PRICE_INVALID, msg: "trigger_price must be positive", path: "trigger_price_ticks", rule: "int64.gt"},
		{name: "trigger modify sub-account 0 and nothing to change", got: encode(ModifyTriggerToProto(trgID(2), 1, "BTC-USDT", zeroSub, ModifyTriggerOptions{})),
			msg: zeroSubMsg},
	})
}
