package codecs

import (
	"testing"

	orderv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/orders/v1"
	"github.com/Fabric-Labs/polyester-sdk-go/models"
)

// A modify, a batch replace item and a cancel answer a field's mistake with
// the field's precise code and the violation the API's request validation
// reports: a new price or quantity that is not positive BAD_PRICE or BAD_QTY
// (int64.gt), an order ID of 0 INVALID_ORDER_ID (fixed64.gt), and an
// attached leg's value its leg code at new_attached_risk.... A batch item
// names its field under its index.
func TestModifyReplaceAndCancelFieldsCarryTheirCodes(t *testing.T) {
	byClientID := models.OrderKeyByClientID("a")
	zeroID := models.OrderKeyByID(ordID(0))
	qty0 := models.QtyFromDecimal("0")
	modify := func(key models.OrderKey, newPrice *models.PriceInput, newQty *models.QtyInput, risk *models.AttachedRiskInput) encodedRefusal {
		return encode(ModifyOrderToProto("BTC-USDT", 1, key, nil, nil, newPrice, newQty, risk, false, nil, nil, 8))
	}
	replace := func(bad models.BatchReplaceItem) encodedRefusal {
		if !bad.Key.IsSet() {
			bad.Key = models.OrderKeyByClientID("b")
		}
		return encode(BatchReplaceOrdersToProto([]models.BatchReplaceItem{{Key: byClientID, NewPrice: refPrice("1")}, bad}, 1, nil, nil, 8, "BTC-USDT"))
	}
	cancel := func(key models.OrderKey) encodedRefusal {
		req := &orderv1.CancelOrderRequest{}
		if err := ApplyOrderKeyToCancel(req, key); err != nil {
			return encodedRefusal{err: err}
		}
		return encodedRefusal{encoded: true}
	}
	tp := func(trigger string, limit *models.PriceInput) *models.AttachedRiskInput {
		return &models.AttachedRiskInput{TakeProfit: &models.RiskLegInput{TriggerPrice: models.PriceFromDecimal(trigger), LimitPrice: limit}}
	}
	trailing := func(in models.TrailingStopInput) *models.AttachedRiskInput {
		return &models.AttachedRiskInput{TrailingStop: &in}
	}
	const (
		badPrice  = orderv1.ErrorCode_ERROR_CODE_BAD_PRICE
		badQty    = orderv1.ErrorCode_ERROR_CODE_BAD_QTY
		badID     = orderv1.ErrorCode_ERROR_CODE_INVALID_ORDER_ID
		zeroIDMsg = "order_id must be a non-zero \"ord_\" public ID"
	)
	legs := []struct {
		name  string
		risk  *models.AttachedRiskInput
		code  orderv1.ErrorCode
		msg   string
		field string
		rule  string
	}{
		{name: "take profit trigger price 0", risk: tp("0", nil), code: orderv1.ErrorCode_ERROR_CODE_TRIGGER_PRICE_INVALID,
			msg: "take_profit.trigger_price must be positive", field: "take_profit.trigger_price_ticks", rule: "int64.gt"},
		{name: "stop-loss trigger price 0", risk: &models.AttachedRiskInput{StopLoss: &models.RiskLegInput{TriggerPrice: models.PriceFromDecimal("0")}}, code: orderv1.ErrorCode_ERROR_CODE_TRIGGER_PRICE_INVALID,
			msg: "stop_loss.trigger_price must be positive", field: "stop_loss.trigger_price_ticks", rule: "int64.gt"},
		{name: "take profit child price 0", risk: tp("2", refPrice("0")), code: badPrice,
			msg: "take_profit.limit_price must be positive", field: "take_profit.child.limit_gtc.price_ticks", rule: "int64.gt"},
		{name: "trailing distance ticks 0", risk: trailing(models.TrailingStopInput{DistanceTicks: refI64(0)}), code: orderv1.ErrorCode_ERROR_CODE_TRAILING_DISTANCE_INVALID,
			msg: "trailing_stop.distance_ticks must be positive", field: "trailing_stop.trailing_distance_ticks", rule: "int64.gt"},
		{name: "trailing distance bps 10001", risk: trailing(models.TrailingStopInput{DistanceBps: refI32(10_001)}), code: orderv1.ErrorCode_ERROR_CODE_TRAILING_DISTANCE_INVALID,
			msg: "trailing_stop.distance_bps must be between 1 and 10000", field: "trailing_stop.trailing_distance_bps", rule: "int32.gt_lte"},
		{name: "trailing cap ticks 0", risk: trailing(models.TrailingStopInput{DistanceBps: refI32(100), MaxSlippageTicks: refI64(0)}), code: orderv1.ErrorCode_ERROR_CODE_SLIPPAGE_TICKS_INVALID,
			msg: "trailing_stop.max_slippage_ticks must be positive", field: "trailing_stop.max_slippage_ticks", rule: "int64.gt"},
		{name: "trailing cap bps 0", risk: trailing(models.TrailingStopInput{DistanceBps: refI32(100), MaxSlippageBps: refI32(0)}), code: orderv1.ErrorCode_ERROR_CODE_SLIPPAGE_BPS_INVALID,
			msg: "trailing_stop.max_slippage_bps must be between 1 and 9999", field: "trailing_stop.max_slippage_bps", rule: "int32.gt_lte"},
		{name: "trailing cap bps 10001", risk: trailing(models.TrailingStopInput{DistanceBps: refI32(100), MaxSlippageBps: refI32(10_001)}), code: orderv1.ErrorCode_ERROR_CODE_MAX_SLIPPAGE_INVALID,
			msg: "trailing_stop.max_slippage_bps must be between 1 and 9999", field: "trailing_stop.max_slippage_bps", rule: "int32.gt_lte"},
	}
	cases := []refusedCase{
		{name: "modify new_price 0", got: modify(byClientID, refPrice("0"), nil, nil), code: badPrice, msg: "new_price must be positive", path: "new_price_ticks", rule: "int64.gt"},
		{name: "modify new_qty 0", got: modify(byClientID, nil, &qty0, nil), code: badQty, msg: "new_qty must be positive", path: "new_qty_scaled", rule: "int64.gt"},
		{name: "batch replace item new_price 0", got: replace(models.BatchReplaceItem{NewPrice: refPrice("0")}), code: badPrice, msg: "new_price must be positive", path: "items[1].new_price_ticks", rule: "int64.gt"},
		{name: "batch replace item new_qty 0", got: replace(models.BatchReplaceItem{NewQty: &qty0}), code: badQty, msg: "new_qty must be positive", path: "items[1].new_qty_scaled", rule: "int64.gt"},
		{name: "modify order ID 0", got: modify(zeroID, refPrice("1"), nil, nil), code: badID, msg: zeroIDMsg, path: "order_id", rule: "fixed64.gt"},
		{name: "cancel order ID 0", got: cancel(zeroID), code: badID, msg: zeroIDMsg, path: "order_id", rule: "fixed64.gt"},
		{name: "batch replace item order ID 0", got: replace(models.BatchReplaceItem{Key: zeroID, NewPrice: refPrice("1")}), code: badID, msg: zeroIDMsg, path: "items[1].order_id", rule: "fixed64.gt"},
	}
	for _, leg := range legs {
		cases = append(cases,
			refusedCase{name: "modify " + leg.name, got: modify(byClientID, nil, nil, leg.risk), code: leg.code,
				msg: "new_attached_risk." + leg.msg, path: "new_attached_risk." + leg.field, rule: leg.rule},
			refusedCase{name: "batch replace item " + leg.name, got: replace(models.BatchReplaceItem{NewAttachedRisk: leg.risk}), code: leg.code,
				msg: "new_attached_risk." + leg.msg, path: "items[1].new_attached_risk." + leg.field, rule: leg.rule},
		)
	}
	requireRefusedCases(t, cases)
}

// With several mistakes, a modify or batch replace answers the first that
// carries a precise code, as the API's request validation does: a mistake
// only ERROR_CODE_VALIDATION_ERROR names (no change, no key, a malformed
// request ID, an OCO without its legs, a symbol ID of 0, two items with one
// target) answers only when no precise one follows. A mistake that can't be
// put on the wire answers where it is met.
func TestModifyAndBatchReplaceAnswerTheFirstPreciseMistake(t *testing.T) {
	byClientID := models.OrderKeyByClientID("a")
	zeroID := models.OrderKeyByID(ordID(0))
	badRequestID := refStr("a b")
	ocoShape := &models.AttachedRiskInput{OCO: true, TakeProfit: &models.RiskLegInput{TriggerPrice: models.PriceFromDecimal("2")}}
	modify := func(key models.OrderKey, requestID *string, newPrice *models.PriceInput, risk *models.AttachedRiskInput, behavior *string) encodedRefusal {
		return encode(ModifyOrderToProto("BTC-USDT", 1, key, nil, requestID, newPrice, nil, risk, false, behavior, nil, 8))
	}
	replace := func(symbolID uint32, requestID *string, items ...models.BatchReplaceItem) encodedRefusal {
		return encode(BatchReplaceOrdersToProto(items, symbolID, nil, requestID, 8, "BTC-USDT"))
	}
	const (
		validationError = orderv1.ErrorCode_ERROR_CODE_VALIDATION_ERROR
		badPrice        = orderv1.ErrorCode_ERROR_CODE_BAD_PRICE
		badRequestIDMsg = "request_id contains invalid characters; allowed: A-Z a-z 0-9 . _ : / -"
		noChange        = "modify requires new_price, new_qty, new_attached_risk, and/or clear_attached_risk"
		ocoMsg          = "new_attached_risk.oco requires take_profit and exactly one stop leg (stop_loss or trailing_stop)"
	)
	requireRefusedCases(t, []refusedCase{
		{name: "modify malformed request ID and new_price 0", got: modify(byClientID, badRequestID, refPrice("0"), nil, nil),
			code: badPrice, msg: "new_price must be positive", path: "new_price_ticks", rule: "int64.gt"},
		{name: "modify no change and order ID 0", got: modify(zeroID, nil, nil, nil, nil),
			code: orderv1.ErrorCode_ERROR_CODE_INVALID_ORDER_ID, msg: "order_id must be a non-zero \"ord_\" public ID", path: "order_id", rule: "fixed64.gt"},
		{name: "modify no change and malformed client order ID key", got: modify(models.OrderKeyByClientID("a b"), nil, nil, nil, nil),
			code: orderv1.ErrorCode_ERROR_CODE_INVALID_CLIENT_ORDER_ID, msg: "client_order_id contains invalid characters; allowed: A-Z a-z 0-9 . _ : / -", path: "client_order_id", rule: "string.pattern"},
		{name: "modify OCO shape and take profit trigger price 0", got: modify(byClientID, nil, nil, &models.AttachedRiskInput{OCO: true, TakeProfit: &models.RiskLegInput{TriggerPrice: models.PriceFromDecimal("0")}}, nil),
			code: orderv1.ErrorCode_ERROR_CODE_TRIGGER_PRICE_INVALID, msg: "new_attached_risk.take_profit.trigger_price must be positive", path: "new_attached_risk.take_profit.trigger_price_ticks", rule: "int64.gt"},
		// With no precise mistake the first answers, as before.
		{name: "modify no change and malformed request ID", got: modify(byClientID, badRequestID, nil, nil, nil),
			code: validationError, msg: noChange, path: "", rule: "modify_order.patch_required"},
		{name: "modify OCO shape alone", got: modify(byClientID, nil, nil, ocoShape, nil),
			code: validationError, msg: ocoMsg, path: "new_attached_risk", rule: "risk_policy.oco_requires_tp_and_one_stop"},
		// A label the contract has no value for can't be put on the wire: it
		// answers where it is met, after a mistake already held.
		{name: "modify OCO shape and behavior label", got: modify(byClientID, nil, nil, ocoShape, refStr("x")),
			code: validationError, msg: ocoMsg, path: "new_attached_risk", rule: "risk_policy.oco_requires_tp_and_one_stop"},
		{name: "batch replace malformed request ID and item new_price 0", got: replace(1, badRequestID, models.BatchReplaceItem{Key: byClientID, NewPrice: refPrice("0")}),
			code: badPrice, msg: "new_price must be positive", path: "items[0].new_price_ticks", rule: "int64.gt"},
		{name: "batch replace symbol ID 0 and item new_price 0", got: replace(0, nil, models.BatchReplaceItem{Key: byClientID, NewPrice: refPrice("0")}),
			code: badPrice, msg: "new_price must be positive", path: "items[0].new_price_ticks", rule: "int64.gt"},
		{name: "batch replace items with one target and a later item's new_price 0", got: replace(1, nil,
			models.BatchReplaceItem{Key: byClientID, NewPrice: refPrice("1")}, models.BatchReplaceItem{Key: byClientID, NewPrice: refPrice("0")}),
			code: badPrice, msg: "new_price must be positive", path: "items[1].new_price_ticks", rule: "int64.gt"},
		// A value off the pair's grid is the handler's, after a shape mistake.
		{name: "modify malformed request ID and new_price past the tick", got: modify(byClientID, badRequestID, refPrice("1.0000000001"), nil, nil),
			code: validationError, msg: badRequestIDMsg, path: "request_id", rule: "string.pattern"},
		{name: "batch replace malformed request ID and item new_price past the tick", got: replace(1, badRequestID, models.BatchReplaceItem{Key: byClientID, NewPrice: refPrice("1.0000000001")}),
			code: validationError, msg: badRequestIDMsg, path: "request_id", rule: "string.pattern"},
		{name: "batch replace malformed request ID alone", got: replace(1, badRequestID, models.BatchReplaceItem{Key: byClientID, NewPrice: refPrice("1")}),
			code: validationError, msg: badRequestIDMsg, path: "request_id", rule: "string.pattern"},
	})
}

// A batch cancel item's order ID, unlike a cancel's, is no oneof field: the
// contract ignores it at 0, so an order ID of 0 is no key, and the item's key
// rule refuses it: ERROR_CODE_VALIDATION_ERROR at items[i] /
// batch_cancel_item.key_required (no field for the item alone). The message
// is the SDK's.
func TestBatchCancelItemOrderID0IsNoKey(t *testing.T) {
	zeroID := models.BatchCancelItem{Key: models.OrderKeyByID(ordID(0))}
	const (
		validationError = orderv1.ErrorCode_ERROR_CODE_VALIDATION_ERROR
		msg             = "order_id must be a non-zero \"ord_\" public ID"
		rule            = "batch_cancel_item.key_required"
	)
	requireRefusedCases(t, []refusedCase{
		{name: "batch cancel item order ID 0", got: encode(BatchCancelOrdersToProto([]models.BatchCancelItem{{Key: models.OrderKeyByClientID("a")}, zeroID}, nil, nil)),
			code: validationError, msg: msg, path: "items[1]", rule: rule},
		{name: "batch cancel item alone order ID 0", got: encode(BatchCancelItemToProto(zeroID)),
			code: validationError, msg: msg, rule: rule},
	})
}
