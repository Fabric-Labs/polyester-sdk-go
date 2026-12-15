package codecs

import (
	"fmt"
	"testing"

	orderv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/orders/v1"
	"github.com/Fabric-Labs/polyester-sdk-go/models"
)

// A quantity finer than the pair's scale, a price finer than a tick and an
// attached leg's price finer than a tick are refused before sending with the
// code and violation the API answers for a value off the pair's grid:
// QTY_STEP_SIZE / step_size and PRICE_TICK_SIZE / tick_size at the proto
// field. A batch item names the field under its index, keeping the message.
// An iceberg display finer than the scale keeps its code alone, as the
// account cell answers it on the wire. The message is the SDK's own.
func TestGridRefusalsNameTheirField(t *testing.T) {
	one := uint32(1)
	limitBuy := models.CreateOrderRequest{Symbol: refStr("BTC-USDT"), SymbolID: &one, Side: "buy", OrderType: "limit", Price: refPrice("60000"), Qty: models.QtyFromDecimal("0.001")}
	marketSell := with(limitBuy, func(r *models.CreateOrderRequest) { r.Side, r.OrderType, r.Price = "sell", "market", nil })
	const (
		stepSize = orderv1.ErrorCode_ERROR_CODE_QTY_STEP_SIZE
		tickSize = orderv1.ErrorCode_ERROR_CODE_PRICE_TICK_SIZE
		qtyMsg   = "qty supports at most 8 decimal places: 0.000000001"
		priceMsg = "price supports at most 9 decimal places: 1.0000000001"
	)
	fineQty := func(r *models.CreateOrderRequest) { r.Qty = models.QtyFromDecimal("0.000000001") }
	finePrice := func(r *models.CreateOrderRequest) { r.Price = refPrice("1.0000000001") }
	leg := func(price string) *models.RiskLegInput {
		return &models.RiskLegInput{TriggerPrice: models.PriceFromDecimal(price)}
	}
	orders := []struct {
		name       string
		req        models.CreateOrderRequest
		code       orderv1.ErrorCode
		msg        string
		path, rule string
	}{
		{name: "qty past the scale", req: with(limitBuy, fineQty), code: stepSize, msg: qtyMsg, path: "base_qty_scaled", rule: "step_size"},
		{name: "GTC price past the tick", req: with(limitBuy, finePrice), code: tickSize, msg: priceMsg, path: "limit_gtc.price_ticks", rule: "tick_size"},
		{name: "IOC price past the tick", req: with(limitBuy, func(r *models.CreateOrderRequest) { finePrice(r); r.TIF = refStr("ioc") }),
			code: tickSize, msg: priceMsg, path: "limit_ioc.price_ticks", rule: "tick_size"},
		{name: "take profit trigger price past the tick", req: with(limitBuy, func(r *models.CreateOrderRequest) {
			r.AttachedRisk = &models.AttachedRiskInput{TakeProfit: leg("70000.0000000001")}
		}), code: tickSize, msg: "attached_risk.take_profit.trigger_price supports at most 9 decimal places: 70000.0000000001", path: "attached_risk.take_profit.trigger_price_ticks", rule: "tick_size"},
		{name: "stop loss child price past the tick", req: with(limitBuy, func(r *models.CreateOrderRequest) {
			r.AttachedRisk = &models.AttachedRiskInput{StopLoss: &models.RiskLegInput{TriggerPrice: models.PriceFromDecimal("50000"), LimitPrice: refPrice("49000.0000000001")}}
		}), code: tickSize, msg: "attached_risk.stop_loss.limit_price supports at most 9 decimal places: 49000.0000000001", path: "attached_risk.stop_loss.child.limit_gtc.price_ticks", rule: "tick_size"},
		{name: "trailing activation price past the tick", req: with(marketSell, func(r *models.CreateOrderRequest) {
			r.AttachedRisk = &models.AttachedRiskInput{TrailingStop: &models.TrailingStopInput{DistanceBps: refI32(100), ActivationPrice: refPrice("50000.0000000001"), LimitPrice: refPrice("70000")}}
		}), code: tickSize, msg: "attached_risk.trailing_stop.activation_price supports at most 9 decimal places: 50000.0000000001", path: "attached_risk.trailing_stop.activation_price_ticks", rule: "tick_size"},
		{name: "trailing maximum past the tick", req: with(marketSell, func(r *models.CreateOrderRequest) {
			r.AttachedRisk = &models.AttachedRiskInput{TrailingStop: &models.TrailingStopInput{DistanceBps: refI32(100), LimitPrice: refPrice("70000.0000000001")}}
		}), code: tickSize, msg: "attached_risk.trailing_stop.limit_price supports at most 9 decimal places: 70000.0000000001", path: "attached_risk.trailing_stop.limit_price_ticks", rule: "tick_size"},
		{name: "display past the scale", req: with(limitBuy, func(r *models.CreateOrderRequest) { r.DisplayQty = refQty(models.QtyFromDecimal("0.000000001")) }),
			code: orderv1.ErrorCode_ERROR_CODE_ICEBERG_DISPLAY_INVALID, msg: "display_qty supports at most 8 decimal places: 0.000000001"},
	}
	var cases []refusedCase
	for _, tc := range orders {
		path, itemPath := "", ""
		if tc.path != "" {
			path, itemPath = "order."+tc.path, "items[1]."+tc.path
		}
		msg := tc.msg
		itemMsg := msg
		if tc.path == "" {
			itemMsg = "items[1]: " + msg
		}
		cases = append(cases,
			refusedCase{name: "create " + tc.name, got: encode(OrderIntentToProto(tc.req, 8, 2)), code: tc.code, msg: msg, path: path, rule: tc.rule},
			refusedCase{name: "preview " + tc.name, got: encode(PreviewOrderToProto(tc.req, 8, 2)), code: tc.code, msg: msg, path: path, rule: tc.rule},
			refusedCase{name: "batch create item " + tc.name, got: encode(BatchCreateOrdersToProto([]models.CreateOrderRequest{limitBuy, tc.req}, nil, nil, 8, 2)),
				code: tc.code, msg: itemMsg, path: itemPath, rule: tc.rule},
		)
	}

	byClientID := models.OrderKeyByClientID("a")
	modify := func(newPrice *models.PriceInput, newQty *models.QtyInput, risk *models.AttachedRiskInput) encodedRefusal {
		return encode(ModifyOrderToProto("BTC-USDT", 1, byClientID, nil, nil, newPrice, newQty, risk, false, nil, nil, 8))
	}
	replace := func(bad models.BatchReplaceItem) encodedRefusal {
		bad.Key = models.OrderKeyByClientID("b")
		return encode(BatchReplaceOrdersToProto([]models.BatchReplaceItem{{Key: byClientID, NewPrice: refPrice("1")}, bad}, 1, nil, nil, 8, "BTC-USDT"))
	}
	fineNewQty := refQty(models.QtyFromDecimal("0.000000001"))
	fineRisk := &models.AttachedRiskInput{TakeProfit: leg("2.0000000001")}
	cases = append(cases,
		refusedCase{name: "modify new_price past the tick", got: modify(refPrice("1.0000000001"), nil, nil),
			code: tickSize, msg: "new_price supports at most 9 decimal places: 1.0000000001", path: "new_price_ticks", rule: "tick_size"},
		refusedCase{name: "modify new_qty past the scale", got: modify(nil, fineNewQty, nil),
			code: stepSize, msg: "new_qty supports at most 8 decimal places: 0.000000001", path: "new_qty_scaled", rule: "step_size"},
		refusedCase{name: "modify new risk leg past the tick", got: modify(nil, nil, fineRisk),
			code: tickSize, msg: "new_attached_risk.take_profit.trigger_price supports at most 9 decimal places: 2.0000000001", path: "new_attached_risk.take_profit.trigger_price_ticks", rule: "tick_size"},
		refusedCase{name: "batch replace item new_price past the tick", got: replace(models.BatchReplaceItem{NewPrice: refPrice("1.0000000001")}),
			code: tickSize, msg: "new_price supports at most 9 decimal places: 1.0000000001", path: "items[1].new_price_ticks", rule: "tick_size"},
		refusedCase{name: "batch replace item new_qty past the scale", got: replace(models.BatchReplaceItem{NewQty: fineNewQty}),
			code: stepSize, msg: "new_qty supports at most 8 decimal places: 0.000000001", path: "items[1].new_qty_scaled", rule: "step_size"},
		refusedCase{name: "batch replace item new risk leg past the tick", got: replace(models.BatchReplaceItem{NewAttachedRisk: fineRisk}),
			code: tickSize, msg: "new_attached_risk.take_profit.trigger_price supports at most 9 decimal places: 2.0000000001", path: "items[1].new_attached_risk.take_profit.trigger_price_ticks", rule: "tick_size"},
	)
	requireRefusedCases(t, cases)
}

// The API checks the pair's grid after its one order check (a create, a
// preview, a batch create item) or after the request's schema and the
// sub-account (a modify, a batch replace): a mistake those check answers
// first. Within the grid, the limit price comes first, then the attached
// legs' prices, then the quantity's step.
func TestGridRefusalsAnswerAfterTheOrderCheck(t *testing.T) {
	one := uint32(1)
	limitBuy := models.CreateOrderRequest{Symbol: refStr("BTC-USDT"), SymbolID: &one, Side: "buy", OrderType: "limit", Price: refPrice("60000"), Qty: models.QtyFromDecimal("0.001")}
	marketSell := with(limitBuy, func(r *models.CreateOrderRequest) { r.Side, r.OrderType, r.Price = "sell", "market", nil })
	badID := "bad id!"
	zeroSub := accID(0)
	const (
		badChars = "client_order_id contains invalid characters; allowed: A-Z a-z 0-9 . _ : / -"
		priceMsg = "price supports at most 9 decimal places: 1.0000000001"
	)
	fineQty := models.QtyFromDecimal("0.000000001")
	requireRefusedCases(t, []refusedCase{
		{name: "qty past the scale and client order ID", got: encode(OrderIntentToProto(with(limitBuy, func(r *models.CreateOrderRequest) { r.Qty, r.ClientOrderID = fineQty, &badID }), 8, 2)),
			code: orderv1.ErrorCode_ERROR_CODE_INVALID_CLIENT_ORDER_ID, msg: badChars, path: "order.client_order_id", rule: "format"},
		{name: "qty past the scale and limit price 0", got: encode(OrderIntentToProto(with(limitBuy, func(r *models.CreateOrderRequest) { r.Qty, r.Price = fineQty, refPrice("0") }), 8, 2)),
			code: orderv1.ErrorCode_ERROR_CODE_BAD_PRICE, msg: "price must be positive", path: "order.limit_gtc.price_ticks", rule: "positive"},
		{name: "price past the tick and no size", got: encode(OrderIntentToProto(with(limitBuy, func(r *models.CreateOrderRequest) { r.Price, r.Qty = refPrice("1.0000000001"), models.QtyInput{} }), 8, 2)),
			code: orderv1.ErrorCode_ERROR_CODE_VALIDATION_ERROR, msg: "orders.create requires exactly one of qty, max_quote_debit_scaled or quote_proceeds_scaled", path: "order.sizing", rule: "required"},
		{name: "qty past the scale and price past the tick", got: encode(OrderIntentToProto(with(limitBuy, func(r *models.CreateOrderRequest) { r.Qty, r.Price = fineQty, refPrice("1.0000000001") }), 8, 2)),
			code: orderv1.ErrorCode_ERROR_CODE_PRICE_TICK_SIZE, msg: priceMsg, path: "order.limit_gtc.price_ticks", rule: "tick_size"},
		{name: "qty past the scale and take profit past the tick", got: encode(OrderIntentToProto(with(limitBuy, func(r *models.CreateOrderRequest) {
			r.Qty, r.AttachedRisk = fineQty, &models.AttachedRiskInput{TakeProfit: &models.RiskLegInput{TriggerPrice: models.PriceFromDecimal("70000.0000000001")}}
		}), 8, 2)), code: orderv1.ErrorCode_ERROR_CODE_PRICE_TICK_SIZE, msg: "attached_risk.take_profit.trigger_price supports at most 9 decimal places: 70000.0000000001",
			path: "order.attached_risk.take_profit.trigger_price_ticks", rule: "tick_size"},
		{name: "qty past the scale and a sell's slippage cap of 10000", got: encode(OrderIntentToProto(with(marketSell, func(r *models.CreateOrderRequest) { r.Qty, r.MaxSlippageBps = fineQty, refI32(10_000) }), 8, 2)),
			code: orderv1.ErrorCode_ERROR_CODE_QTY_STEP_SIZE, msg: "qty supports at most 8 decimal places: 0.000000001", path: "order.base_qty_scaled", rule: "step_size"},
		{name: "preview sub-account 0 and qty past the scale", got: encode(PreviewOrderToProto(with(limitBuy, func(r *models.CreateOrderRequest) { r.Qty, r.SubAccountID = fineQty, &zeroSub }), 8, 2)),
			msg: "sub_account_id must be a non-zero \"acc_\" public ID"},
		{name: "modify new_price past the tick and new client order ID", got: encode(ModifyOrderToProto("BTC-USDT", 1, models.OrderKeyByClientID("a"), nil, nil, refPrice("1.0000000001"), nil, nil, false, nil, refStr("aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"), 8)),
			code: orderv1.ErrorCode_ERROR_CODE_INVALID_CLIENT_ORDER_ID, msg: "new_client_order_id must be 1 to 36 characters", path: "new_client_order_id", rule: "string.max_len"},
		{name: "modify trailing maximum below activation and new client order ID", got: encode(ModifyOrderToProto("BTC-USDT", 1, models.OrderKeyByClientID("a"), nil, nil, nil, nil,
			&models.AttachedRiskInput{TrailingStop: &models.TrailingStopInput{DistanceBps: refI32(100), ActivationPrice: refPrice("3"), LimitPrice: refPrice("2")}}, false, nil, refStr("aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"), 8)),
			code: orderv1.ErrorCode_ERROR_CODE_INVALID_CLIENT_ORDER_ID, msg: "new_client_order_id must be 1 to 36 characters", path: "new_client_order_id", rule: "string.max_len"},
		{name: "modify sub-account 0 and new_price past the tick", got: encode(ModifyOrderToProto("BTC-USDT", 1, models.OrderKeyByClientID("a"), &zeroSub, nil, refPrice("1.0000000001"), nil, nil, false, nil, nil, 8)),
			msg: "sub_account_id must be a non-zero \"acc_\" public ID"},
		{name: "batch replace item new_price past the tick and a later item's new price 0", got: encode(BatchReplaceOrdersToProto([]models.BatchReplaceItem{
			{Key: models.OrderKeyByClientID("a"), NewPrice: refPrice("1.0000000001")},
			{Key: models.OrderKeyByClientID("b"), NewPrice: refPrice("0")},
		}, 1, nil, nil, 8, "BTC-USDT")), code: orderv1.ErrorCode_ERROR_CODE_BAD_PRICE, msg: "new_price must be positive", path: "items[1].new_price_ticks", rule: "int64.gt"},
	})
}

// A batch replace's handler checks each item's shape before its values
// against the pair's grid, and a shape mistake (a trailing stop's maximum
// below its activation price) refuses the whole request, where a value off
// the grid rejects its item alone. So any item's shape mistake answers before
// any item's value off the grid, within an item and across items; among
// values off the grid, the first item's answers.
func TestBatchReplaceAnswersAnItemsShapeBeforeAnyGrid(t *testing.T) {
	belowActivation := &models.AttachedRiskInput{TrailingStop: &models.TrailingStopInput{DistanceBps: refI32(100), ActivationPrice: refPrice("3"), LimitPrice: refPrice("2")}}
	replace := func(items ...models.BatchReplaceItem) encodedRefusal {
		for i := range items {
			items[i].Key = models.OrderKeyByClientID(string(rune('a' + i)))
		}
		return encode(BatchReplaceOrdersToProto(items, 1, nil, nil, 8, "BTC-USDT"))
	}
	fineQty := models.QtyFromDecimal("0.000000001")
	shape := func(item int) (orderv1.ErrorCode, string, string, string) {
		field := fmt.Sprintf("items[%d].new_attached_risk.trailing_stop", item)
		return orderv1.ErrorCode_ERROR_CODE_BAD_PRICE, "new_attached_risk.trailing_stop.limit_price must be at least activation_price", field + ".limit_price_ticks", "buy_at_least_activation"
	}
	shapeCase := func(name string, got encodedRefusal, item int) refusedCase {
		code, msg, path, rule := shape(item)
		return refusedCase{name: name, got: got, code: code, msg: msg, path: path, rule: rule}
	}
	requireRefusedCases(t, []refusedCase{
		shapeCase("one item's new_price past the tick and its maximum below activation",
			replace(models.BatchReplaceItem{NewPrice: refPrice("1.0000000001"), NewAttachedRisk: belowActivation}), 0),
		shapeCase("one item's new_qty past the scale and its maximum below activation",
			replace(models.BatchReplaceItem{NewQty: &fineQty, NewAttachedRisk: belowActivation}), 0),
		shapeCase("one item's take profit past the tick and its maximum below activation",
			replace(models.BatchReplaceItem{NewAttachedRisk: &models.AttachedRiskInput{
				TakeProfit:   &models.RiskLegInput{TriggerPrice: models.PriceFromDecimal("2.0000000001")},
				TrailingStop: belowActivation.TrailingStop,
			}}), 0),
		shapeCase("item 0's new_price past the tick and item 1's maximum below activation",
			replace(models.BatchReplaceItem{NewPrice: refPrice("1.0000000001")}, models.BatchReplaceItem{NewAttachedRisk: belowActivation}), 1),
		shapeCase("item 0's maximum below activation and item 1's new_price past the tick",
			replace(models.BatchReplaceItem{NewAttachedRisk: belowActivation}, models.BatchReplaceItem{NewPrice: refPrice("1.0000000001")}), 0),
		shapeCase("item 0's and item 1's maximum below activation",
			replace(models.BatchReplaceItem{NewAttachedRisk: belowActivation}, models.BatchReplaceItem{NewAttachedRisk: belowActivation}), 0),
		{name: "item 0's new_price past the tick and item 1's new_qty past the scale",
			got:  replace(models.BatchReplaceItem{NewPrice: refPrice("1.0000000001")}, models.BatchReplaceItem{NewQty: &fineQty}),
			code: orderv1.ErrorCode_ERROR_CODE_PRICE_TICK_SIZE, msg: "new_price supports at most 9 decimal places: 1.0000000001", path: "items[0].new_price_ticks", rule: "tick_size"},
	})
}
