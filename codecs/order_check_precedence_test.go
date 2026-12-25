package codecs

import (
	"reflect"
	"testing"

	sdkerrors "github.com/Fabric-Labs/polyester-sdk-go/errors"
	orderv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/orders/v1"
	"github.com/Fabric-Labs/polyester-sdk-go/models"
)

// orderCheckCases are orders the API's one order check refuses, which it
// applies to a create, a preview and a batch create item alike: a mistake
// with a precise code answers before a mistake of the order's shape
// (ERROR_CODE_VALIDATION_ERROR: no size, a quote size's side or attached
// risk, no order type, ioc_only, an OCO without its legs), and a mistake the
// API checks after the order check (a sell's slippage cap of 10000, an
// attached trailing stop's cap of 10000) answers after both.
func orderCheckCases() []struct {
	name string
	req  models.CreateOrderRequest
	want refusedCase
} {
	one := uint32(1)
	limitBuy := models.CreateOrderRequest{Symbol: refStr("BTC-USDT"), SymbolID: &one, Side: "buy", OrderType: "limit", Price: refPrice("60000"), Qty: models.QtyFromDecimal("0.001")}
	marketSell := with(limitBuy, func(r *models.CreateOrderRequest) { r.Side, r.OrderType, r.Price = "sell", "market", nil })
	badID := "bad id!"
	takeProfit := func(price string) *models.RiskLegInput {
		return &models.RiskLegInput{TriggerPrice: models.PriceFromDecimal(price)}
	}
	const (
		validationError = orderv1.ErrorCode_ERROR_CODE_VALIDATION_ERROR
		badPrice        = orderv1.ErrorCode_ERROR_CODE_BAD_PRICE
		triggerPrice    = orderv1.ErrorCode_ERROR_CODE_TRIGGER_PRICE_INVALID
		badChars        = "client_order_id contains invalid characters; allowed: A-Z a-z 0-9 . _ : / -"
		tpPrice0        = "attached_risk.take_profit.trigger_price must be positive"
		tpPricePath     = "order.attached_risk.take_profit.trigger_price_ticks"
		borrowRisk      = "an order that may borrow cannot carry attached risk"
		stpLabel        = "self_trade_prevention_mode must be expire_taker, expire_maker, expire_both, or decrement"
	)
	return []struct {
		name string
		req  models.CreateOrderRequest
		want refusedCase
	}{
		// No size, then a precise mistake.
		{name: "no size and STP label", req: with(limitBuy, func(r *models.CreateOrderRequest) {
			r.Qty, r.SelfTradePreventionMode = models.QtyInput{}, refStr("none")
		}),
			want: refusedCase{code: orderv1.ErrorCode_ERROR_CODE_INVALID_STP_MODE, msg: stpLabel, path: "order.self_trade_prevention_mode", rule: "defined"}},
		{name: "no size and client order ID", req: with(limitBuy, func(r *models.CreateOrderRequest) { r.Qty, r.ClientOrderID = models.QtyInput{}, &badID }),
			want: refusedCase{code: orderv1.ErrorCode_ERROR_CODE_INVALID_CLIENT_ORDER_ID, msg: badChars, path: "order.client_order_id", rule: "format"}},
		{name: "no size and market slippage ticks 0", req: with(marketSell, func(r *models.CreateOrderRequest) { r.Qty, r.MaxSlippageTicks = models.QtyInput{}, refI64(0) }),
			want: refusedCase{code: orderv1.ErrorCode_ERROR_CODE_MAX_SLIPPAGE_INVALID, msg: "max_slippage_ticks must be positive", path: "order.market_ioc.max_slippage_ticks", rule: "positive"}},
		{name: "no size and limit price 0", req: with(limitBuy, func(r *models.CreateOrderRequest) { r.Qty, r.Price = models.QtyInput{}, refPrice("0") }),
			want: refusedCase{code: badPrice, msg: "price must be positive", path: "order.limit_gtc.price_ticks", rule: "positive"}},
		// A quote size's side or attached risk, then a precise mistake.
		{name: "quote budget on a sell and client order ID", req: with(marketSell, func(r *models.CreateOrderRequest) {
			r.Qty, r.MaxQuoteDebitScaled, r.ClientOrderID = models.QtyInput{}, models.QtyFromQuoteDecimal("10"), &badID
		}), want: refusedCase{code: orderv1.ErrorCode_ERROR_CODE_INVALID_CLIENT_ORDER_ID, msg: badChars, path: "order.client_order_id", rule: "format"}},
		{name: "quote proceeds on a buy and limit IOC price 0", req: with(limitBuy, func(r *models.CreateOrderRequest) {
			r.Qty, r.QuoteProceedsScaled, r.TIF, r.Price = models.QtyInput{}, models.QtyFromQuoteDecimal("10"), refStr("ioc"), refPrice("0")
		}), want: refusedCase{code: badPrice, msg: "price must be positive", path: "order.limit_ioc.price_ticks", rule: "positive"}},
		{name: "quote proceeds with attached risk", req: with(marketSell, func(r *models.CreateOrderRequest) {
			r.Qty, r.QuoteProceedsScaled, r.AttachedRisk = models.QtyInput{}, models.QtyFromQuoteDecimal("10"), &models.AttachedRiskInput{TakeProfit: takeProfit("50000")}
		}), want: refusedCase{code: validationError, msg: "quote_proceeds_scaled cannot carry attached_risk", path: "order.quote_proceeds_scaled", rule: "no_attached_risk"}},
		{name: "quote proceeds with attached risk and take profit trigger price 0", req: with(marketSell, func(r *models.CreateOrderRequest) {
			r.Qty, r.QuoteProceedsScaled, r.AttachedRisk = models.QtyInput{}, models.QtyFromQuoteDecimal("10"), &models.AttachedRiskInput{TakeProfit: takeProfit("0")}
		}), want: refusedCase{code: triggerPrice, msg: tpPrice0, path: tpPricePath, rule: "positive"}},
		{name: "quote proceeds on a buy with attached risk", req: with(limitBuy, func(r *models.CreateOrderRequest) {
			r.OrderType, r.Price, r.Qty, r.QuoteProceedsScaled = "market", nil, models.QtyInput{}, models.QtyFromQuoteDecimal("10")
			r.AttachedRisk = &models.AttachedRiskInput{TakeProfit: takeProfit("70000")}
		}), want: refusedCase{code: validationError, msg: "quote_proceeds_scaled is only valid for sell orders", path: "order.quote_proceeds_scaled", rule: "sell_only"}},
		// No order type, then a precise mistake.
		{name: "no order type and peg", req: with(limitBuy, func(r *models.CreateOrderRequest) { r.OrderType, r.Peg = "", &models.OrderPeg{Reference: "best_bid"} }),
			want: refusedCase{code: orderv1.ErrorCode_ERROR_CODE_INVALID_PEG, msg: "peg is only valid for limit orders", path: "order.peg", rule: "combination"}},
		{name: "no order type and take profit trigger price 0", req: with(limitBuy, func(r *models.CreateOrderRequest) {
			r.OrderType, r.AttachedRisk = "", &models.AttachedRiskInput{TakeProfit: takeProfit("0")}
		}), want: refusedCase{code: triggerPrice, msg: tpPrice0, path: tpPricePath, rule: "positive"}},
		// ioc_only, then a precise mistake.
		{name: "quote budget on a limit GTC and peg", req: with(limitBuy, func(r *models.CreateOrderRequest) {
			r.Qty, r.MaxQuoteDebitScaled, r.Peg = models.QtyInput{}, models.QtyFromQuoteDecimal("10"), &models.OrderPeg{Reference: "best_bid"}
		}), want: refusedCase{code: orderv1.ErrorCode_ERROR_CODE_INVALID_PEG, msg: "peg is only valid for orders sized by qty, not by a quote amount", path: "order.peg", rule: "combination"}},
		// An OCO without its legs, then a leg's precise mistake.
		{name: "oco shape and take profit trigger price 0", req: with(limitBuy, func(r *models.CreateOrderRequest) {
			r.AttachedRisk = &models.AttachedRiskInput{OCO: true, TakeProfit: takeProfit("0")}
		}), want: refusedCase{code: triggerPrice, msg: tpPrice0, path: tpPricePath, rule: "positive"}},
		// Attached risk on an order that may borrow, alone and with another
		// mistake.
		{name: "allow borrow with attached risk", req: with(limitBuy, func(r *models.CreateOrderRequest) {
			r.AllowBorrow, r.AttachedRisk = true, &models.AttachedRiskInput{TakeProfit: takeProfit("70000")}
		}), want: refusedCase{code: validationError, msg: borrowRisk, path: "order.allow_borrow", rule: "no_attached_risk"}},
		{name: "allow borrow with attached risk and take profit trigger price 0", req: with(limitBuy, func(r *models.CreateOrderRequest) {
			r.AllowBorrow, r.AttachedRisk = true, &models.AttachedRiskInput{TakeProfit: takeProfit("0")}
		}), want: refusedCase{code: triggerPrice, msg: tpPrice0, path: tpPricePath, rule: "positive"}},
		{name: "allow borrow with attached risk and limit price 0", req: with(limitBuy, func(r *models.CreateOrderRequest) {
			r.AllowBorrow, r.Price, r.AttachedRisk = true, refPrice("0"), &models.AttachedRiskInput{TakeProfit: takeProfit("70000")}
		}), want: refusedCase{code: badPrice, msg: "price must be positive", path: "order.limit_gtc.price_ticks", rule: "positive"}},
		{name: "allow borrow with an oco without its legs", req: with(limitBuy, func(r *models.CreateOrderRequest) {
			r.AllowBorrow, r.AttachedRisk = true, &models.AttachedRiskInput{OCO: true, TakeProfit: takeProfit("70000")}
		}), want: refusedCase{code: validationError, msg: borrowRisk, path: "order.allow_borrow", rule: "no_attached_risk"}},
		{name: "allow borrow and quote proceeds with attached risk", req: with(marketSell, func(r *models.CreateOrderRequest) {
			r.AllowBorrow, r.Qty, r.QuoteProceedsScaled, r.AttachedRisk = true, models.QtyInput{}, models.QtyFromQuoteDecimal("10"), &models.AttachedRiskInput{TakeProfit: takeProfit("50000")}
		}), want: refusedCase{code: validationError, msg: "quote_proceeds_scaled cannot carry attached_risk", path: "order.quote_proceeds_scaled", rule: "no_attached_risk"}},
		// Two shape mistakes: the first answers.
		{name: "quote budget on a sell and ioc_only", req: with(limitBuy, func(r *models.CreateOrderRequest) {
			r.Side, r.Qty, r.MaxQuoteDebitScaled = "sell", models.QtyInput{}, models.QtyFromQuoteDecimal("10")
		}), want: refusedCase{code: validationError, msg: "max_quote_debit_scaled is only valid for buy orders", path: "order.max_quote_debit_scaled", rule: "buy_only"}},
		// A mistake the API checks after the order check answers last.
		{name: "sell slippage cap 10000 and take profit trigger price 0", req: with(marketSell, func(r *models.CreateOrderRequest) {
			r.MaxSlippageBps, r.AttachedRisk = refI32(10_000), &models.AttachedRiskInput{TakeProfit: takeProfit("0")}
		}), want: refusedCase{code: triggerPrice, msg: tpPrice0, path: tpPricePath, rule: "positive"}},
		{name: "sell slippage cap 10000 and no order shape mistake", req: with(marketSell, func(r *models.CreateOrderRequest) { r.MaxSlippageBps = refI32(10_000) }),
			want: refusedCase{code: orderv1.ErrorCode_ERROR_CODE_MAX_SLIPPAGE_INVALID, msg: "max_slippage_bps must be between 1 and 9999", path: "order.market_ioc.max_slippage_bps", rule: "range"}},
		{name: "attached trailing cap 10000 and trailing price source label", req: with(marketSell, func(r *models.CreateOrderRequest) {
			r.AttachedRisk = &models.AttachedRiskInput{TrailingStop: &models.TrailingStopInput{DistanceBps: refI32(100), MaxSlippageBps: refI32(10_000), LimitPrice: refPrice("70000"), TriggerPriceSource: "book"}}
		}), want: refusedCase{code: orderv1.ErrorCode_ERROR_CODE_TRIGGER_PRICE_SOURCE_UNSUPPORTED, msg: "attached_risk.trailing_stop.trigger_price_source must be last, index, or mark", path: "order.attached_risk.trailing_stop.trigger_price_source", rule: "defined_only"}},
		// The reserved trigger prefix, which the account cell refuses after
		// the order check, answers after the order's other mistakes.
		{name: "trg client order ID and limit price 0", req: with(limitBuy, func(r *models.CreateOrderRequest) { r.ClientOrderID, r.Price = refStr("trg:mine"), refPrice("0") }),
			want: refusedCase{code: badPrice, msg: "price must be positive", path: "order.limit_gtc.price_ticks", rule: "positive"}},
		{name: "trg client order ID and no size", req: with(limitBuy, func(r *models.CreateOrderRequest) { r.ClientOrderID, r.Qty = refStr("trg:mine"), models.QtyInput{} }),
			want: refusedCase{code: validationError, msg: "orders.create requires exactly one of qty, max_quote_debit_scaled or quote_proceeds_scaled", path: "order.sizing", rule: "required"}},
		{name: "trg client order ID and sell base fee", req: with(marketSell, func(r *models.CreateOrderRequest) { r.ClientOrderID, r.FeeAsset = refStr("trg:mine"), refStr("base") }),
			want: refusedCase{code: orderv1.ErrorCode_ERROR_CODE_FEE_ASSET_NOT_ALLOWED, msg: "fee_asset=base is only valid for buy orders", path: "order.fee_asset", rule: "sell_quote_only"}},
		{name: "trg client order ID alone", req: with(limitBuy, func(r *models.CreateOrderRequest) { r.ClientOrderID = refStr("trg:mine") }),
			want: refusedCase{code: orderv1.ErrorCode_ERROR_CODE_INVALID_CLIENT_ORDER_ID, msg: "client_order_id must not start with \"trg:\": the API reserves it for the orders a trigger places"}},
		// A sell's base fee names its field.
		{name: "sell base fee", req: with(marketSell, func(r *models.CreateOrderRequest) { r.FeeAsset = refStr("base") }),
			want: refusedCase{code: orderv1.ErrorCode_ERROR_CODE_FEE_ASSET_NOT_ALLOWED, msg: "fee_asset=base is only valid for buy orders", path: "order.fee_asset", rule: "sell_quote_only"}},
		// A leg's fields in declared order: its trigger price, its child,
		// then its trigger price source.
		{name: "take profit limit child price 0 and price source label", req: with(limitBuy, func(r *models.CreateOrderRequest) {
			r.AttachedRisk = &models.AttachedRiskInput{TakeProfit: &models.RiskLegInput{TriggerPrice: models.PriceFromDecimal("70000"), LimitPrice: refPrice("0"), TriggerPriceSource: "book"}}
		}), want: refusedCase{code: badPrice, msg: "attached_risk.take_profit.limit_price must be positive", path: "order.attached_risk.take_profit.child.limit_gtc.price_ticks", rule: "positive"}},
		{name: "stop loss trigger price 0", req: with(limitBuy, func(r *models.CreateOrderRequest) {
			r.AttachedRisk = &models.AttachedRiskInput{StopLoss: &models.RiskLegInput{TriggerPrice: models.PriceFromDecimal("0")}}
		}), want: refusedCase{code: triggerPrice, msg: "attached_risk.stop_loss.trigger_price must be positive", path: "order.attached_risk.stop_loss.trigger_price_ticks", rule: "positive"}},
		// A trailing stop's: its distance, cap, activation price, trigger
		// price source, then its maximum price.
		{name: "trailing distance ticks 0", req: with(marketSell, func(r *models.CreateOrderRequest) {
			r.AttachedRisk = &models.AttachedRiskInput{TrailingStop: &models.TrailingStopInput{DistanceTicks: refI64(0), LimitPrice: refPrice("70000")}}
		}), want: refusedCase{code: orderv1.ErrorCode_ERROR_CODE_TRAILING_DISTANCE_INVALID, msg: "attached_risk.trailing_stop.distance_ticks must be positive", path: "order.attached_risk.trailing_stop.trailing_distance_ticks", rule: "positive"}},
		{name: "trailing distance bps 10001", req: with(marketSell, func(r *models.CreateOrderRequest) {
			r.AttachedRisk = &models.AttachedRiskInput{TrailingStop: &models.TrailingStopInput{DistanceBps: refI32(10_001), LimitPrice: refPrice("70000")}}
		}), want: refusedCase{code: orderv1.ErrorCode_ERROR_CODE_TRAILING_DISTANCE_INVALID, msg: "attached_risk.trailing_stop.distance_bps must be between 1 and 10000", path: "order.attached_risk.trailing_stop.trailing_distance_bps", rule: "range"}},
		{name: "trailing cap ticks 0", req: with(marketSell, func(r *models.CreateOrderRequest) {
			r.AttachedRisk = &models.AttachedRiskInput{TrailingStop: &models.TrailingStopInput{DistanceBps: refI32(100), MaxSlippageTicks: refI64(0), LimitPrice: refPrice("70000")}}
		}), want: refusedCase{code: orderv1.ErrorCode_ERROR_CODE_SLIPPAGE_TICKS_INVALID, msg: "attached_risk.trailing_stop.max_slippage_ticks must be positive", path: "order.attached_risk.trailing_stop.max_slippage_ticks", rule: "positive"}},
		{name: "trailing cap bps 0", req: with(marketSell, func(r *models.CreateOrderRequest) {
			r.AttachedRisk = &models.AttachedRiskInput{TrailingStop: &models.TrailingStopInput{DistanceBps: refI32(100), MaxSlippageBps: refI32(0), LimitPrice: refPrice("70000")}}
		}), want: refusedCase{code: orderv1.ErrorCode_ERROR_CODE_SLIPPAGE_BPS_INVALID, msg: "attached_risk.trailing_stop.max_slippage_bps must be between 1 and 9999", path: "order.attached_risk.trailing_stop.max_slippage_bps", rule: "range"}},
		{name: "trailing cap bps 10001", req: with(marketSell, func(r *models.CreateOrderRequest) {
			r.AttachedRisk = &models.AttachedRiskInput{TrailingStop: &models.TrailingStopInput{DistanceBps: refI32(100), MaxSlippageBps: refI32(10_001), LimitPrice: refPrice("70000")}}
		}), want: refusedCase{code: orderv1.ErrorCode_ERROR_CODE_MAX_SLIPPAGE_INVALID, msg: "attached_risk.trailing_stop.max_slippage_bps must be between 1 and 9999", path: "order.attached_risk.trailing_stop.max_slippage_bps", rule: "range"}},
		{name: "trailing price source label and maximum below the activation price", req: with(marketSell, func(r *models.CreateOrderRequest) {
			r.AttachedRisk = &models.AttachedRiskInput{TrailingStop: &models.TrailingStopInput{DistanceBps: refI32(100), ActivationPrice: refPrice("80000"), LimitPrice: refPrice("70000"), TriggerPriceSource: "book"}}
		}), want: refusedCase{code: orderv1.ErrorCode_ERROR_CODE_TRIGGER_PRICE_SOURCE_UNSUPPORTED, msg: "attached_risk.trailing_stop.trigger_price_source must be last, index, or mark", path: "order.attached_risk.trailing_stop.trigger_price_source", rule: "defined_only"}},
	}
}

func TestOrderCheckAnswersAPreciseMistakeBeforeTheOrdersShape(t *testing.T) {
	for _, tc := range orderCheckCases() {
		t.Run(tc.name, func(t *testing.T) {
			want := tc.want
			want.name = "create " + tc.name
			want.got = encode(OrderIntentToProto(tc.req, 8, 2))
			requireRefusedCases(t, []refusedCase{want})
		})
	}
}

// A preview is refused before sending exactly as a create is: the API checks
// a preview with a create's own checks, codes, field paths and rule IDs.
func TestPreviewIsRefusedAsACreate(t *testing.T) {
	one := uint32(1)
	limitBuy := models.CreateOrderRequest{Symbol: refStr("BTC-USDT"), SymbolID: &one, Side: "buy", OrderType: "limit", Price: refPrice("60000"), Qty: models.QtyFromDecimal("0.001")}
	reqs := map[string]models.CreateOrderRequest{
		"symbol_id 0":   with(limitBuy, func(r *models.CreateOrderRequest) { r.SymbolID = new(uint32) }),
		"no side":       with(limitBuy, func(r *models.CreateOrderRequest) { r.Side = "" }),
		"no size":       with(limitBuy, func(r *models.CreateOrderRequest) { r.Qty = models.QtyInput{} }),
		"no order type": with(limitBuy, func(r *models.CreateOrderRequest) { r.OrderType = "" }),
		"qty 0":         with(limitBuy, func(r *models.CreateOrderRequest) { r.Qty = models.QtyFromDecimal("0") }),
		"quote budget on a limit GTC": with(limitBuy, func(r *models.CreateOrderRequest) {
			r.Qty, r.MaxQuoteDebitScaled = models.QtyInput{}, models.QtyFromQuoteDecimal("10")
		}),
		"oco without its stop leg": with(limitBuy, func(r *models.CreateOrderRequest) {
			r.AttachedRisk = &models.AttachedRiskInput{OCO: true, TakeProfit: &models.RiskLegInput{TriggerPrice: models.PriceFromDecimal("70000")}}
		}),
	}
	for _, tc := range orderCheckCases() {
		reqs[tc.name] = tc.req
	}
	for name, req := range reqs {
		_, createErr := OrderIntentToProto(req, 8, 2)
		preview, previewErr := PreviewOrderToProto(req, 8, 2)
		if createErr == nil || preview != nil {
			t.Errorf("%s: create err = %v, preview = %v; want both refused", name, createErr, preview)
			continue
		}
		created, ok1 := createErr.(*sdkerrors.ValidationError)
		previewed, ok2 := previewErr.(*sdkerrors.ValidationError)
		if !ok1 || !ok2 || created.Code != previewed.Code || created.Msg != previewed.Msg || !reflect.DeepEqual(created.Violations, previewed.Violations) {
			t.Errorf("%s: preview refusal %#v, want the create's %#v", name, previewErr, createErr)
		}
	}
}

// A batch replace is validated whole before the API's handler judges any
// item: a mistake of the request's fields in any item answers before a
// mistake the handler finds in an earlier item (a trailing stop's maximum
// below its activation price). Within an item's attached risk, the request
// validation reports the fields in declared order: a take profit's trigger
// price before its child's limit price, a trailing stop's slippage cap
// before the handler's check of its maximum.
func TestBatchReplaceAnswersRequestValidationBeforeItsHandler(t *testing.T) {
	below := &models.AttachedRiskInput{TrailingStop: &models.TrailingStopInput{DistanceBps: refI32(100), ActivationPrice: refPrice("80000"), LimitPrice: refPrice("70000")}}
	key := models.OrderKeyByClientID
	replace := func(items ...models.BatchReplaceItem) encodedRefusal {
		return encode(BatchReplaceOrdersToProto(items, 1, nil, nil, 8, "BTC-USDT"))
	}
	const belowMsg = "new_attached_risk.trailing_stop.limit_price must be at least activation_price"
	requireRefusedCases(t, []refusedCase{
		{name: "maximum below activation and a later item's new price 0", got: replace(
			models.BatchReplaceItem{Key: key("a"), NewAttachedRisk: below},
			models.BatchReplaceItem{Key: key("b"), NewPrice: refPrice("0")},
		), code: orderv1.ErrorCode_ERROR_CODE_BAD_PRICE, msg: "new_price must be positive", path: "items[1].new_price_ticks", rule: "int64.gt"},
		{name: "maximum below activation alone", got: replace(models.BatchReplaceItem{Key: key("a"), NewAttachedRisk: below}),
			code: orderv1.ErrorCode_ERROR_CODE_BAD_PRICE, msg: belowMsg, path: "items[0].new_attached_risk.trailing_stop.limit_price_ticks", rule: "buy_at_least_activation"},
		{name: "take profit trigger price 0 and child limit price 0", got: replace(models.BatchReplaceItem{Key: key("a"), NewAttachedRisk: &models.AttachedRiskInput{
			TakeProfit: &models.RiskLegInput{TriggerPrice: models.PriceFromDecimal("0"), LimitPrice: refPrice("0")},
		}}), code: orderv1.ErrorCode_ERROR_CODE_TRIGGER_PRICE_INVALID, msg: "new_attached_risk.take_profit.trigger_price must be positive",
			path: "items[0].new_attached_risk.take_profit.trigger_price_ticks", rule: "int64.gt"},
		{name: "trailing cap ticks 0 and maximum below activation", got: replace(models.BatchReplaceItem{Key: key("a"), NewAttachedRisk: &models.AttachedRiskInput{
			TrailingStop: &models.TrailingStopInput{DistanceBps: refI32(100), MaxSlippageTicks: refI64(0), ActivationPrice: refPrice("80000"), LimitPrice: refPrice("70000")},
		}}), code: orderv1.ErrorCode_ERROR_CODE_SLIPPAGE_TICKS_INVALID, msg: "new_attached_risk.trailing_stop.max_slippage_ticks must be positive",
			path: "items[0].new_attached_risk.trailing_stop.max_slippage_ticks", rule: "int64.gt"},
	})
}
