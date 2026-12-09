package codecs

import (
	"testing"

	orderv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/orders/v1"
	"github.com/Fabric-Labs/polyester-sdk-go/models"
)

// A batch item's refusal names the item as the API names its field, the
// same on every batch call: a refusal that names no field reads
// "items[i]: " before the message a single request gives, and one that names
// a field keeps that message, with its violation's path under the item
// (items[i].<field>). A batch replace item's attached risk is refused as a
// modify's new_attached_risk is, named under its item.
func TestBatchItemRefusalsNameTheItem(t *testing.T) {
	one := uint32(1)
	limitBuy := models.CreateOrderRequest{Symbol: refStr("BTC-USDT"), SymbolID: &one, Side: "buy", OrderType: "limit", Price: refPrice("60000"), Qty: models.QtyFromDecimal("0.001")}
	create := func(edit func(*models.CreateOrderRequest)) encodedRefusal {
		bad := limitBuy
		edit(&bad)
		return encode(BatchCreateOrdersToProto([]models.CreateOrderRequest{limitBuy, bad}, nil, nil, 8, 2))
	}
	replace := func(bad models.BatchReplaceItem) encodedRefusal {
		bad.Key = models.OrderKeyByClientID("b")
		return encode(BatchReplaceOrdersToProto([]models.BatchReplaceItem{{Key: models.OrderKeyByClientID("a"), NewPrice: refPrice("1")}, bad}, 1, nil, nil, 8, "BTC-USDT"))
	}
	risk := func(in models.AttachedRiskInput) models.BatchReplaceItem {
		return models.BatchReplaceItem{NewAttachedRisk: &in}
	}
	tp := func(price string) *models.RiskLegInput {
		return &models.RiskLegInput{TriggerPrice: models.PriceFromDecimal(price)}
	}
	newQty := models.QtyFromDecimal("0.000000001")
	requireRefusedCases(t, []refusedCase{
		// A tick or step refusal names a field: its path under the item.
		{name: "batch create qty past the scale", got: create(func(r *models.CreateOrderRequest) { r.Qty = models.QtyFromDecimal("0.000000001") }),
			code: orderv1.ErrorCode_ERROR_CODE_QTY_STEP_SIZE, msg: "qty supports at most 8 decimal places: 0.000000001", path: "items[1].base_qty_scaled", rule: "step_size"},
		{name: "batch create price past the tick", got: create(func(r *models.CreateOrderRequest) { r.Price = refPrice("1.0000000001") }),
			code: orderv1.ErrorCode_ERROR_CODE_PRICE_TICK_SIZE, msg: "price supports at most 9 decimal places: 1.0000000001", path: "items[1].limit_gtc.price_ticks", rule: "tick_size"},
		{name: "batch create attached leg price past the tick", got: create(func(r *models.CreateOrderRequest) {
			r.AttachedRisk = &models.AttachedRiskInput{TakeProfit: tp("70000.0000000001")}
		}), code: orderv1.ErrorCode_ERROR_CODE_PRICE_TICK_SIZE, msg: "attached_risk.take_profit.trigger_price supports at most 9 decimal places: 70000.0000000001", path: "items[1].attached_risk.take_profit.trigger_price_ticks", rule: "tick_size"},
		{name: "batch replace new_price past the tick", got: replace(models.BatchReplaceItem{NewPrice: refPrice("1.0000000001")}),
			code: orderv1.ErrorCode_ERROR_CODE_PRICE_TICK_SIZE, msg: "new_price supports at most 9 decimal places: 1.0000000001", path: "items[1].new_price_ticks", rule: "tick_size"},
		{name: "batch replace new_qty past the scale", got: replace(models.BatchReplaceItem{NewQty: &newQty}),
			code: orderv1.ErrorCode_ERROR_CODE_QTY_STEP_SIZE, msg: "new_qty supports at most 8 decimal places: 0.000000001", path: "items[1].new_qty_scaled", rule: "step_size"},

		// A batch replace item's attached risk: a refusal that names no field.
		{name: "batch replace leg price past the tick", got: replace(risk(models.AttachedRiskInput{TakeProfit: tp("2.0000000001")})),
			code: orderv1.ErrorCode_ERROR_CODE_PRICE_TICK_SIZE, msg: "new_attached_risk.take_profit.trigger_price supports at most 9 decimal places: 2.0000000001", path: "items[1].new_attached_risk.take_profit.trigger_price_ticks", rule: "tick_size"},
		{name: "batch replace leg trigger price 0", got: replace(risk(models.AttachedRiskInput{TakeProfit: tp("0")})),
			code: orderv1.ErrorCode_ERROR_CODE_TRIGGER_PRICE_INVALID, msg: "new_attached_risk.take_profit.trigger_price must be positive",
			path: "items[1].new_attached_risk.take_profit.trigger_price_ticks", rule: "int64.gt"},
		{name: "batch replace leg price source label", got: replace(risk(models.AttachedRiskInput{TakeProfit: &models.RiskLegInput{TriggerPrice: models.PriceFromDecimal("2"), TriggerPriceSource: "book"}})),
			code: orderv1.ErrorCode_ERROR_CODE_TRIGGER_PRICE_SOURCE_UNSUPPORTED, msg: "items[1]: new_attached_risk.take_profit.trigger_price_source must be last, index, or mark"},
		{name: "batch replace trailing distance 0", got: replace(risk(models.AttachedRiskInput{TrailingStop: &models.TrailingStopInput{DistanceTicks: refI64(0)}})),
			code: orderv1.ErrorCode_ERROR_CODE_TRAILING_DISTANCE_INVALID, msg: "new_attached_risk.trailing_stop.distance_ticks must be positive",
			path: "items[1].new_attached_risk.trailing_stop.trailing_distance_ticks", rule: "int64.gt"},
		{name: "batch replace trailing slippage caps in both units", got: replace(risk(models.AttachedRiskInput{TrailingStop: &models.TrailingStopInput{DistanceBps: refI32(100), MaxSlippageTicks: refI64(1), MaxSlippageBps: refI32(1)}})),
			code: orderv1.ErrorCode_ERROR_CODE_SLIPPAGE_BOUNDS_CONFLICT, msg: "items[1]: new_attached_risk.trailing_stop allows at most one of max_slippage_ticks or max_slippage_bps"},
		{name: "batch replace trailing activation price 0", got: replace(risk(models.AttachedRiskInput{TrailingStop: &models.TrailingStopInput{DistanceBps: refI32(100), ActivationPrice: refPrice("0")}})),
			code: orderv1.ErrorCode_ERROR_CODE_TRIGGER_ACTIVATION_PRICE_INVALID, msg: "items[1]: new_attached_risk.trailing_stop.activation_price must be positive"},
		{name: "batch replace new risk and clear", got: replace(models.BatchReplaceItem{NewAttachedRisk: &models.AttachedRiskInput{TakeProfit: tp("2")}, ClearAttachedRisk: true}),
			msg: "items[1]: set new_attached_risk or clear_attached_risk, not both"},
		{name: "batch replace empty new risk", got: replace(risk(models.AttachedRiskInput{})),
			msg: "items[1]: new_attached_risk requires take_profit and/or a stop leg; to remove the order's attached risk, set ClearAttachedRisk instead"},

		// A batch replace item's attached risk: a refusal that names a field
		// keeps a modify's message, its violation under the item.
		{name: "batch replace oco shape", got: replace(risk(models.AttachedRiskInput{OCO: true, TakeProfit: tp("2")})),
			code: orderv1.ErrorCode_ERROR_CODE_VALIDATION_ERROR, msg: "new_attached_risk.oco requires take_profit and exactly one stop leg (stop_loss or trailing_stop)",
			path: "items[1].new_attached_risk", rule: "risk_policy.oco_requires_tp_and_one_stop"},
		{name: "batch replace trailing maximum below activation", got: replace(risk(models.AttachedRiskInput{TrailingStop: &models.TrailingStopInput{DistanceBps: refI32(100), ActivationPrice: refPrice("3"), LimitPrice: refPrice("2")}})),
			code: orderv1.ErrorCode_ERROR_CODE_BAD_PRICE, msg: "new_attached_risk.trailing_stop.limit_price must be at least activation_price",
			path: "items[1].new_attached_risk.trailing_stop.limit_price_ticks", rule: "buy_at_least_activation"},
		{name: "batch replace trailing maximum 0", got: replace(risk(models.AttachedRiskInput{TrailingStop: &models.TrailingStopInput{DistanceBps: refI32(100), LimitPrice: refPrice("0")}})),
			code: orderv1.ErrorCode_ERROR_CODE_TRIGGER_BUY_REQUIRES_LIMIT,
			msg:  "new_attached_risk.trailing_stop.limit_price must be positive: it is the maximum price the buy-back pays, required when the parent order sells; leave it unset when the parent order buys",
			path: "items[1].new_attached_risk.trailing_stop.limit_price_ticks", rule: "buy_required"},
	})
}

// A batch create item sends most mistakes for the API to answer on the item,
// but a trailing stop's maximum price of 0 goes as no maximum. With a buying
// parent that is the order given: its trailing stop sells and takes no
// maximum, so 0 is sent as unset, as on a create. With a selling parent, or
// an item with no side, the wire would carry another order than the one
// given, so it is refused before sending, as an activation price of 0 is.
func TestBatchCreateItemTrailingMaximumOf0FollowsTheParentSide(t *testing.T) {
	one := uint32(1)
	limitBuy := models.CreateOrderRequest{Symbol: refStr("BTC-USDT"), SymbolID: &one, Side: "buy", OrderType: "limit", Price: refPrice("60000"), Qty: models.QtyFromDecimal("0.001")}
	batch := func(side string) (*orderv1.BatchCreateOrdersRequest, error) {
		bad := limitBuy
		bad.Side = side
		bad.AttachedRisk = &models.AttachedRiskInput{TrailingStop: &models.TrailingStopInput{DistanceBps: refI32(100), LimitPrice: refPrice("0")}}
		return BatchCreateOrdersToProto([]models.CreateOrderRequest{limitBuy, bad}, nil, nil, 8, 2)
	}
	const msg = "attached_risk.trailing_stop.limit_price of 0 would be sent as no maximum: set the maximum price the buy-back pays when the parent order sells; leave it unset when the parent order buys"
	var cases []refusedCase
	for side, name := range map[string]string{"sell": "sell", "": "no side"} {
		cases = append(cases, refusedCase{
			name: "batch create " + name + " parent's trailing maximum of 0",
			got:  encode(batch(side)),
			code: orderv1.ErrorCode_ERROR_CODE_TRIGGER_BUY_REQUIRES_LIMIT, msg: msg,
			path: "items[1].attached_risk.trailing_stop.limit_price_ticks", rule: "buy_required",
		})
	}
	requireRefusedCases(t, cases)

	t.Run("buy parent", func(t *testing.T) {
		got, err := batch("buy")
		if err != nil {
			t.Fatalf("batch create refused a buy parent's trailing maximum of 0: %v", err)
		}
		trailing := got.GetItems()[1].GetAttachedRisk().GetTrailingStop()
		if trailing == nil || trailing.GetLimitPriceTicks() != 0 {
			t.Fatalf("batch create sent trailing stop %v, want it with no maximum", trailing)
		}
	})
}
