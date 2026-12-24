package codecs

import (
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	sdkerrors "github.com/Fabric-Labs/polyester-sdk-go/errors"
	orderv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/orders/v1"
	"github.com/Fabric-Labs/polyester-sdk-go/models"
)

// localRefusal is one request the SDK refuses before sending: the code it
// carries ("" for none), its message, and the field violation it names (none
// when both path and rule are empty; an empty path with a rule names the whole
// request or item).
type localRefusal struct {
	name       string
	err        error
	code       orderv1.ErrorCode
	msg        string
	path, rule string
	// scope names the request whose violation text the API reports, where
	// requests differ (see apiViolationTexts).
	scope string
}

func requireLocalRefusal(t *testing.T, tc localRefusal) {
	t.Helper()
	var validation *sdkerrors.ValidationError
	if !errors.As(tc.err, &validation) {
		t.Fatalf("%s: err = %T %v, want a *ValidationError", tc.name, tc.err, tc.err)
	}
	wantCode := ""
	if tc.code != orderv1.ErrorCode_ERROR_CODE_UNSPECIFIED {
		wantCode = tc.code.String()
	}
	if validation.Code != wantCode {
		t.Errorf("%s: Code = %q, want %q", tc.name, validation.Code, wantCode)
	}
	if validation.Msg != tc.msg {
		t.Errorf("%s: Msg = %q, want %q", tc.name, validation.Msg, tc.msg)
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

func refQty(v models.QtyInput) *models.QtyInput { return &v }

func refTicks(v int64) *models.PriceInput {
	p := models.PriceFromTicksInt(v)
	return &p
}

// createOrder encodes a valid market buy of 0.001 BTC-USDT changed by edit.
func createOrder(edit func(*models.CreateOrderRequest)) error {
	symbolID := uint32(1)
	req := models.CreateOrderRequest{
		Symbol:    refStr("BTC-USDT"),
		SymbolID:  &symbolID,
		Side:      "buy",
		OrderType: "market",
		Qty:       models.QtyFromDecimal("0.001"),
	}
	edit(&req)
	_, err := OrderIntentToProto(req, 8, 2)
	return err
}

// limitOrder makes req a limit buy at 60000.
func limitOrder(req *models.CreateOrderRequest) {
	req.OrderType, req.Price = "limit", refPrice("60000")
}

func TestOrderCreateRefusalsCarryTheContractCodes(t *testing.T) {
	code := func(c orderv1.ErrorCode) orderv1.ErrorCode { return c }
	const (
		maxSlippage   = orderv1.ErrorCode_ERROR_CODE_MAX_SLIPPAGE_INVALID
		badPrice      = orderv1.ErrorCode_ERROR_CODE_BAD_PRICE
		badQty        = orderv1.ErrorCode_ERROR_CODE_BAD_QTY
		clientOrderID = orderv1.ErrorCode_ERROR_CODE_INVALID_CLIENT_ORDER_ID
		tif           = orderv1.ErrorCode_ERROR_CODE_INVALID_TIME_IN_FORCE
		peg           = orderv1.ErrorCode_ERROR_CODE_INVALID_PEG
	)
	far := time.Now().Add(40 * 24 * time.Hour).UTC().Format(time.RFC3339)
	soon := time.Now().Add(time.Hour).UTC().Format(time.RFC3339)
	past := time.Now().Add(-time.Hour).UTC().Format(time.RFC3339)
	attachedTP := &models.AttachedRiskInput{TakeProfit: &models.RiskLegInput{TriggerPrice: models.PriceFromDecimal("70000")}}
	for _, tc := range []localRefusal{
		{name: "market slippage ticks zero", err: createOrder(func(r *models.CreateOrderRequest) { r.MaxSlippageTicks = refI64(0) }),
			code: maxSlippage, msg: "max_slippage_ticks must be positive", path: "order.market_ioc.max_slippage_ticks", rule: "positive"},
		{name: "market slippage ticks negative", err: createOrder(func(r *models.CreateOrderRequest) { r.MaxSlippageTicks = refI64(-1) }),
			code: maxSlippage, msg: "max_slippage_ticks must be positive", path: "order.market_ioc.max_slippage_ticks", rule: "positive"},
		{name: "market slippage bps zero", err: createOrder(func(r *models.CreateOrderRequest) { r.MaxSlippageBps = refI32(0) }),
			code: maxSlippage, msg: "max_slippage_bps must be between 1 and 10000", path: "order.market_ioc.max_slippage_bps", rule: "range"},
		{name: "market slippage bps above 10000", err: createOrder(func(r *models.CreateOrderRequest) { r.MaxSlippageBps = refI32(10_001) }),
			code: maxSlippage, msg: "max_slippage_bps must be between 1 and 10000", path: "order.market_ioc.max_slippage_bps", rule: "range"},
		{name: "sell market slippage bps 10000", err: createOrder(func(r *models.CreateOrderRequest) { r.Side, r.MaxSlippageBps = "sell", refI32(10_000) }),
			code: maxSlippage, msg: "max_slippage_bps must be between 1 and 9999", path: "order.market_ioc.max_slippage_bps", rule: "range"},
		{name: "market slippage ticks and bps", err: createOrder(func(r *models.CreateOrderRequest) { r.MaxSlippageTicks, r.MaxSlippageBps = refI64(1), refI32(1) }),
			code: orderv1.ErrorCode_ERROR_CODE_SLIPPAGE_BOUNDS_CONFLICT, msg: "market_ioc allows at most one of max_slippage_ticks or max_slippage_bps"},
		{name: "client order id too long", err: createOrder(func(r *models.CreateOrderRequest) { r.ClientOrderID = refStr(strings.Repeat("a", 37)) }),
			code: clientOrderID, msg: "client_order_id must be 1 to 36 characters", path: "order.client_order_id", rule: "format"},
		{name: "client order id bad character", err: createOrder(func(r *models.CreateOrderRequest) { r.ClientOrderID = refStr("a b") }),
			code: clientOrderID, msg: "client_order_id contains invalid characters; allowed: A-Z a-z 0-9 . _ : / -", path: "order.client_order_id", rule: "format"},
		{name: "client order id reserved prefix", err: createOrder(func(r *models.CreateOrderRequest) { r.ClientOrderID = refStr("trg:1") }),
			code: clientOrderID, msg: `client_order_id must not start with "trg:": the API reserves it for the orders a trigger places`, path: "order.client_order_id", rule: "reserved_prefix"},
		{name: "client order id liquidation prefix", err: createOrder(func(r *models.CreateOrderRequest) { r.ClientOrderID = refStr("liq:1") }),
			code: clientOrderID, msg: `client_order_id must not start with "liq:": the API reserves it for the orders the exchange places to liquidate an account`, path: "order.client_order_id", rule: "reserved_prefix"},
		{name: "limit gtc price zero", err: createOrder(func(r *models.CreateOrderRequest) { limitOrder(r); r.Price = refPrice("0") }),
			code: badPrice, msg: "price must be positive", path: "order.limit_gtc.price_ticks", rule: "positive"},
		{name: "limit ioc price zero ticks", err: createOrder(func(r *models.CreateOrderRequest) { limitOrder(r); r.TIF, r.Price = refStr("ioc"), refTicks(0) }),
			code: badPrice, msg: "price must be positive", path: "order.limit_ioc.price_ticks", rule: "positive"},
		{name: "limit fok price zero", err: createOrder(func(r *models.CreateOrderRequest) { limitOrder(r); r.TIF, r.Price = refStr("fok"), refTicks(0) }),
			code: badPrice, msg: "price must be positive", path: "order.limit_fok.price_ticks", rule: "positive"},
		{name: "limit gtd price zero", err: createOrder(func(r *models.CreateOrderRequest) {
			limitOrder(r)
			r.TIF, r.ExpiresAt, r.Price = refStr("gtd"), &soon, refTicks(0)
		}), code: badPrice, msg: "price must be positive", path: "order.limit_gtd.price_ticks", rule: "positive"},
		{name: "limit without price", err: createOrder(func(r *models.CreateOrderRequest) { r.OrderType = "limit" }),
			code: badPrice, msg: "limit orders require price", path: "order.limit_gtc.price_ticks", rule: "positive"},
		{name: "market order with a zero price", err: createOrder(func(r *models.CreateOrderRequest) { r.Price = refPrice("0") }),
			msg: "price is not valid for market orders; use market_client_ref_price for a reservation reference"},
		{name: "market order with a price finer than a tick", err: createOrder(func(r *models.CreateOrderRequest) { r.Price = refPrice("0.0000000001") }),
			msg: "price is not valid for market orders; use market_client_ref_price for a reservation reference"},
		{name: "market order with a positive price", err: createOrder(func(r *models.CreateOrderRequest) { r.Price = refPrice("60000") }),
			msg: "price is not valid for market orders; use market_client_ref_price for a reservation reference"},
		{name: "qty zero", err: createOrder(func(r *models.CreateOrderRequest) { r.Qty = models.QtyFromDecimal("0") }),
			code: badQty, msg: "qty must be positive", path: "order.base_qty_scaled", rule: "positive"},
		{name: "scaled qty zero", err: createOrder(func(r *models.CreateOrderRequest) { r.Qty = models.QtyFromScaledInt(0) }),
			code: badQty, msg: "qty must be positive", path: "order.base_qty_scaled", rule: "positive"},
		{name: "quote budget zero", err: createOrder(func(r *models.CreateOrderRequest) {
			r.Qty, r.MaxQuoteDebitScaled = models.QtyInput{}, models.QtyFromQuoteScaled(0, 2)
		}),
			code: badQty, msg: "max_quote_debit_scaled must be positive", path: "order.max_quote_debit_scaled", rule: "positive"},
		{name: "quote proceeds zero", err: createOrder(func(r *models.CreateOrderRequest) {
			r.Side, r.Qty, r.QuoteProceedsScaled = "sell", models.QtyInput{}, models.QtyFromQuoteDecimal("0")
		}), code: badQty, msg: "quote_proceeds_scaled must be positive", path: "order.quote_proceeds_scaled", rule: "positive"},
		{name: "qty finer than the pair's scale", err: createOrder(func(r *models.CreateOrderRequest) { r.Qty = models.QtyFromDecimal("0.000000001") }),
			code: code(orderv1.ErrorCode_ERROR_CODE_QTY_STEP_SIZE), msg: "qty supports at most 8 decimal places: 0.000000001", path: "order.base_qty_scaled", rule: "step_size"},
		{name: "price finer than a tick", err: createOrder(func(r *models.CreateOrderRequest) { limitOrder(r); r.Price = refPrice("1.0000000001") }),
			code: orderv1.ErrorCode_ERROR_CODE_PRICE_TICK_SIZE, msg: "price supports at most 9 decimal places: 1.0000000001", path: "order.limit_gtc.price_ticks", rule: "tick_size"},
		{name: "side label", err: createOrder(func(r *models.CreateOrderRequest) { r.Side = "hold" }),
			code: orderv1.ErrorCode_ERROR_CODE_INVALID_SIDE, msg: "side must be 'buy' or 'sell'", path: "order.side", rule: "defined"},
		{name: "order type label", err: createOrder(func(r *models.CreateOrderRequest) { r.OrderType = "stop" }),
			code: orderv1.ErrorCode_ERROR_CODE_INVALID_ORDER_TYPE, msg: "order_type must be 'limit' or 'market'"},
		{name: "stp label", err: createOrder(func(r *models.CreateOrderRequest) { r.SelfTradePreventionMode = refStr("none") }),
			code: orderv1.ErrorCode_ERROR_CODE_INVALID_STP_MODE, msg: "self_trade_prevention_mode must be expire_taker, expire_maker, expire_both, or decrement", path: "order.self_trade_prevention_mode", rule: "defined"},
		{name: "tif label", err: createOrder(func(r *models.CreateOrderRequest) { limitOrder(r); r.TIF = refStr("day") }),
			code: tif, msg: "tif must be one of 'gtc', 'ioc', 'fok', or 'gtd'"},
		{name: "expires_at without gtd", err: createOrder(func(r *models.CreateOrderRequest) { limitOrder(r); r.ExpiresAt = &soon }),
			code: tif, msg: "expires_at is only valid for limit GTD orders"},
		{name: "gtd without expires_at", err: createOrder(func(r *models.CreateOrderRequest) { limitOrder(r); r.TIF = refStr("gtd") }),
			code: tif, msg: "tif='gtd' requires expires_at", path: "order.limit_gtd.expire_at", rule: "timestamp"},
		{name: "gtd expires_at past 30 days", err: createOrder(func(r *models.CreateOrderRequest) { limitOrder(r); r.TIF, r.ExpiresAt = refStr("gtd"), &far }),
			code: tif, msg: "expires_at must be between 1 second and 30 days after validation", path: "order.limit_gtd.expire_at", rule: "range"},
		{name: "gtd expires_at in the past", err: createOrder(func(r *models.CreateOrderRequest) { limitOrder(r); r.TIF, r.ExpiresAt = refStr("gtd"), &past }),
			code: tif, msg: "expires_at must be between 1 second and 30 days after validation", path: "order.limit_gtd.expire_at", rule: "range"},
		{name: "market gtc", err: createOrder(func(r *models.CreateOrderRequest) { r.TIF = refStr("gtc") }),
			code: tif, msg: "tif='gtc' is only valid for limit orders"},
		{name: "market post_only", err: createOrder(func(r *models.CreateOrderRequest) { r.PostOnly = true }),
			code: orderv1.ErrorCode_ERROR_CODE_POST_ONLY_LIMIT_ONLY, msg: "post_only is not supported for market orders"},
		{name: "limit ioc post_only", err: createOrder(func(r *models.CreateOrderRequest) { limitOrder(r); r.TIF, r.PostOnly = refStr("ioc"), true }),
			code: orderv1.ErrorCode_ERROR_CODE_INVALID_ORDER_FLAGS, msg: "post_only is not supported for ioc limit orders"},
		{name: "limit fok post_only", err: createOrder(func(r *models.CreateOrderRequest) { limitOrder(r); r.TIF, r.PostOnly = refStr("fok"), true }),
			code: orderv1.ErrorCode_ERROR_CODE_INVALID_ORDER_FLAGS, msg: "post_only is not supported for fok limit orders"},
		{name: "display on a market order", err: createOrder(func(r *models.CreateOrderRequest) { r.DisplayQty = refQty(models.QtyFromDecimal("0.0001")) }),
			code: orderv1.ErrorCode_ERROR_CODE_ICEBERG_NOT_ALLOWED, msg: "display_qty is only valid for limit GTC or GTD orders"},
		{name: "display finer than the pair's scale", err: createOrder(func(r *models.CreateOrderRequest) {
			limitOrder(r)
			r.DisplayQty = refQty(models.QtyFromDecimal("0.000000001"))
		}), code: orderv1.ErrorCode_ERROR_CODE_ICEBERG_DISPLAY_INVALID, msg: "display_qty supports at most 8 decimal places: 0.000000001"},
		{name: "peg reference label", err: createOrder(func(r *models.CreateOrderRequest) { limitOrder(r); r.Peg = &models.OrderPeg{Reference: "mid"} }),
			code: peg, msg: "peg.reference must be best_bid or best_ask", path: "order.peg", rule: "combination"},
		{name: "peg on a market order", err: createOrder(func(r *models.CreateOrderRequest) { r.Peg = &models.OrderPeg{Reference: "best_bid"} }),
			code: peg, msg: "peg is only valid for limit orders", path: "order.peg", rule: "combination"},
		{name: "peg on a quote-sized order", err: createOrder(func(r *models.CreateOrderRequest) {
			limitOrder(r)
			r.TIF, r.Qty, r.MaxQuoteDebitScaled = refStr("ioc"), models.QtyInput{}, models.QtyFromQuoteDecimal("10")
			r.Peg = &models.OrderPeg{Reference: "best_bid"}
		}), code: peg, msg: "peg is only valid for orders sized by qty, not by a quote amount", path: "order.peg", rule: "combination"},
		{name: "peg with attached risk", err: createOrder(func(r *models.CreateOrderRequest) {
			limitOrder(r)
			r.Peg, r.AttachedRisk = &models.OrderPeg{Reference: "best_bid"}, attachedTP
		}), code: peg, msg: "peg is not valid with attached_risk", path: "order.peg", rule: "combination"},
		{name: "attached leg price source label", err: createOrder(func(r *models.CreateOrderRequest) {
			r.AttachedRisk = &models.AttachedRiskInput{TakeProfit: &models.RiskLegInput{TriggerPrice: models.PriceFromDecimal("70000"), TriggerPriceSource: "book"}}
		}), code: orderv1.ErrorCode_ERROR_CODE_TRIGGER_PRICE_SOURCE_UNSUPPORTED, msg: "attached_risk.take_profit.trigger_price_source must be last, index, or mark",
			path: "order.attached_risk.take_profit.trigger_price_source", rule: "defined_only"},
		{name: "attached leg trigger price finer than a tick", err: createOrder(func(r *models.CreateOrderRequest) {
			r.AttachedRisk = &models.AttachedRiskInput{TakeProfit: &models.RiskLegInput{TriggerPrice: models.PriceFromDecimal("70000.0000000001")}}
		}), code: orderv1.ErrorCode_ERROR_CODE_PRICE_TICK_SIZE, msg: "attached_risk.take_profit.trigger_price supports at most 9 decimal places: 70000.0000000001",
			path: "order.attached_risk.take_profit.trigger_price_ticks", rule: "tick_size"},
		{name: "attached trailing stop without distance", err: createOrder(func(r *models.CreateOrderRequest) {
			r.Side, r.AttachedRisk = "sell", &models.AttachedRiskInput{TrailingStop: &models.TrailingStopInput{LimitPrice: refPrice("70000")}}
		}), code: orderv1.ErrorCode_ERROR_CODE_TRAILING_DISTANCE_INVALID, msg: "attached_risk.trailing_stop requires exactly one of distance_ticks or distance_bps",
			path: "order.attached_risk.trailing_stop.trailing_distance", rule: "required"},
		{name: "attached trailing stop with both distances", err: createOrder(func(r *models.CreateOrderRequest) {
			r.AttachedRisk = &models.AttachedRiskInput{TrailingStop: &models.TrailingStopInput{DistanceTicks: refI64(1), DistanceBps: refI32(1)}}
		}), msg: "attached_risk.trailing_stop requires exactly one of distance_ticks or distance_bps"},
		{name: "attached trailing stop slippage ticks and bps", err: createOrder(func(r *models.CreateOrderRequest) {
			r.AttachedRisk = &models.AttachedRiskInput{TrailingStop: &models.TrailingStopInput{DistanceBps: refI32(100), MaxSlippageTicks: refI64(1), MaxSlippageBps: refI32(1)}}
		}), code: orderv1.ErrorCode_ERROR_CODE_SLIPPAGE_BOUNDS_CONFLICT, msg: "attached_risk.trailing_stop allows at most one of max_slippage_ticks or max_slippage_bps"},
		{name: "attached selling trailing stop with a limit", err: createOrder(func(r *models.CreateOrderRequest) {
			r.AttachedRisk = &models.AttachedRiskInput{TrailingStop: &models.TrailingStopInput{DistanceBps: refI32(100), LimitPrice: refPrice("70000")}}
		}), code: orderv1.ErrorCode_ERROR_CODE_TRAILING_LIMIT_PRICE_BUY_ONLY, msg: "attached_risk.trailing_stop.limit_price must be unset when the parent order buys",
			path: "order.attached_risk.trailing_stop.limit_price_ticks", rule: "sell_unset"},
		{name: "qty bound to another pair", err: createOrder(func(r *models.CreateOrderRequest) {
			r.Qty = models.QtyFromScaled(models.MustQtyScaled(100_000).WithSymbol("ETH-USDT"))
		}), msg: "qty: quantity symbol mismatch: value is for ETH-USDT, destination is BTC-USDT"},
		{name: "price bound to another pair", err: createOrder(func(r *models.CreateOrderRequest) {
			limitOrder(r)
			p := models.PriceFromTicks(models.MustPriceTicks(1).WithSymbol("ETH-USDT"))
			r.Price = &p
		}), msg: "price: price symbol mismatch: value is for ETH-USDT, destination is BTC-USDT"},
		{name: "order fee asset label", err: createOrder(func(r *models.CreateOrderRequest) { r.FeeAsset = refStr("btc") }),
			code: orderv1.ErrorCode_ERROR_CODE_INVALID_FEE_ASSET, msg: "fee_asset must be quote or base", path: "order.fee_asset", rule: "defined"},
		{name: "malformed qty keeps no code", err: createOrder(func(r *models.CreateOrderRequest) { r.Qty = models.QtyFromDecimal("- 1") }),
			msg: "qty must be a valid decimal string"},
	} {
		requireLocalRefusal(t, tc)
	}
}

func TestOrderWriteRefusalsCarryTheContractCodes(t *testing.T) {
	const clientOrderID = orderv1.ErrorCode_ERROR_CODE_INVALID_CLIENT_ORDER_ID
	modify := func(key models.OrderKey, newClientOrderID, behavior *string) error {
		_, err := ModifyOrderToProto("BTC-USDT", 1, key, nil, nil, refPrice("60000"), nil, nil, false, behavior, newClientOrderID, 8)
		return err
	}
	byID := models.OrderKeyByID(ordID(7))
	replace := func(item models.BatchReplaceItem) error {
		_, err := BatchReplaceOrdersToProto([]models.BatchReplaceItem{item}, 1, nil, nil, 8, "BTC-USDT")
		return err
	}
	cancelKey := func(key models.OrderKey) error {
		return ApplyOrderKeyToCancel(&orderv1.CancelOrderRequest{}, key)
	}
	ids := func(n int) []uint32 {
		out := make([]uint32, n)
		for i := range out {
			out[i] = uint32(i + 1)
		}
		return out
	}
	creates := make([]models.CreateOrderRequest, MaxBatchCreateItems+1)
	cancels := make([]models.BatchCancelItem, MaxBatchCancelItems+1)
	replaces := make([]models.BatchReplaceItem, MaxBatchReplaceItems+1)
	triggerIDs := make([]string, MaxBatchCancelTriggers+1)
	for i := range triggerIDs {
		triggerIDs[i] = trgID(uint64(i + 1))
	}
	batchErr := func(_ any, err error) error { return err }
	bad := "a b"
	for _, tc := range []localRefusal{
		{name: "modify new client order id too long", err: modify(byID, refStr(strings.Repeat("a", 37)), nil),
			code: clientOrderID, msg: "new_client_order_id must be 1 to 36 characters", path: "new_client_order_id", rule: "string.max_len"},
		{name: "modify new client order id bad character", err: modify(byID, refStr(bad), nil),
			code: clientOrderID, msg: "new_client_order_id contains invalid characters; allowed: A-Z a-z 0-9 . _ : / -", path: "new_client_order_id", rule: "string.pattern"},
		{name: "modify key client order id bad character", err: modify(models.OrderKeyByClientID(bad), nil, nil),
			code: clientOrderID, msg: "client_order_id contains invalid characters; allowed: A-Z a-z 0-9 . _ : / -", path: "client_order_id", rule: "string.pattern"},
		{name: "modify new price finer than a tick", err: func() error {
			_, err := ModifyOrderToProto("BTC-USDT", 1, byID, nil, nil, refPrice("1.0000000001"), nil, nil, false, nil, nil, 8)
			return err
		}(), code: orderv1.ErrorCode_ERROR_CODE_PRICE_TICK_SIZE, msg: "new_price supports at most 9 decimal places: 1.0000000001", path: "new_price_ticks", rule: "tick_size"},
		{name: "modify new qty finer than the pair's scale", err: func() error {
			_, err := ModifyOrderToProto("BTC-USDT", 1, byID, nil, nil, nil, refQty(models.QtyFromDecimal("0.000000001")), nil, false, nil, nil, 8)
			return err
		}(), code: orderv1.ErrorCode_ERROR_CODE_QTY_STEP_SIZE, msg: "new_qty supports at most 8 decimal places: 0.000000001", path: "new_qty_scaled", rule: "step_size"},
		{name: "modify new price zero", err: func() error {
			_, err := ModifyOrderToProto("BTC-USDT", 1, byID, nil, nil, refPrice("0"), nil, nil, false, nil, nil, 8)
			return err
		}(), code: orderv1.ErrorCode_ERROR_CODE_BAD_PRICE, msg: "new_price must be positive", path: "new_price_ticks", rule: "int64.gt"},
		{name: "modify behavior label", err: modify(byID, nil, refStr("amend")),
			code: orderv1.ErrorCode_ERROR_CODE_INVALID_MODIFY_BEHAVIOR, msg: "behavior must be amend_or_replace, amend_only, or replace_only"},
		{name: "cancel key client order id too long", err: cancelKey(models.OrderKeyByClientID(strings.Repeat("a", 37))),
			code: clientOrderID, msg: "client_order_id must be 1 to 36 characters", path: "client_order_id", rule: "string.max_len"},
		{name: "batch replace new client order id", err: replace(models.BatchReplaceItem{Key: byID, NewPrice: refPrice("1"), NewClientOrderID: &bad}),
			code: clientOrderID, msg: "new_client_order_id contains invalid characters; allowed: A-Z a-z 0-9 . _ : / -", path: "items[0].new_client_order_id", rule: "string.pattern"},
		{name: "batch cancel key client order id", err: batchErr(BatchCancelOrdersToProto([]models.BatchCancelItem{{Key: models.OrderKeyByClientID(bad)}}, nil, nil)),
			code: clientOrderID, msg: "client_order_id contains invalid characters; allowed: A-Z a-z 0-9 . _ : / -", path: "items[0].client_order_id", rule: "string.pattern"},
		{name: "batch create too large", err: batchErr(BatchCreateOrdersToProto(creates, nil, nil, 8, 2)),
			code: orderv1.ErrorCode_ERROR_CODE_BATCH_TOO_LARGE, msg: "batch_create accepts at most 20 items", path: "items", rule: "max_items"},
		{name: "batch cancel too large", err: batchErr(BatchCancelOrdersToProto(cancels, nil, nil)),
			code: orderv1.ErrorCode_ERROR_CODE_BATCH_TOO_LARGE, msg: "batch_cancel accepts at most 50 items"},
		{name: "batch replace too large", err: batchErr(BatchReplaceOrdersToProto(replaces, 1, nil, nil, 8)),
			code: orderv1.ErrorCode_ERROR_CODE_BATCH_TOO_LARGE, msg: "batch_replace accepts at most 50 items"},
		{name: "trigger batch cancel too large", err: batchErr(BatchCancelTriggersToProto(triggerIDs, nil, nil)),
			code: orderv1.ErrorCode_ERROR_CODE_BATCH_TOO_LARGE, msg: "triggers.batch_cancel accepts at most 50 items"},
		{name: "trigger batch cancel sub-account zero", err: batchErr(BatchCancelTriggersToProto([]string{trgID(1)}, refStr(accID(0)), nil)),
			code: orderv1.ErrorCode_ERROR_CODE_INVALID_ARGUMENT, msg: "sub_account_id must be a non-zero \"acc_\" public ID"},
		{name: "batch create empty", err: batchErr(BatchCreateOrdersToProto(nil, nil, nil, 8, 2)),
			code: orderv1.ErrorCode_ERROR_CODE_VALIDATION_ERROR, msg: "batch_create requires at least one item", path: "items", rule: "min_items"},
		{name: "cancel all over 100 symbols", err: batchErr(CancelAllOrdersToProto(nil, ids(101), nil, false, nil)),
			code: orderv1.ErrorCode_ERROR_CODE_CANCEL_SCOPE_TOO_LARGE, msg: "cancel_all accepts at most 100 symbol_ids", path: "symbol_ids", rule: "repeated.max_items"},
		{name: "cancel all side label", err: batchErr(CancelAllOrdersToProto(nil, nil, refStr("both"), false, nil)),
			code: orderv1.ErrorCode_ERROR_CODE_INVALID_SIDE, msg: "side must be buy or sell"},
		{name: "cancel all after timeout", err: batchErr(CancelAllAfterToProto(nil, 5, nil, nil, nil)),
			code: orderv1.ErrorCode_ERROR_CODE_CANCEL_ALL_AFTER_TIMEOUT_INVALID, msg: "cancel_all_after timeout_sec must be 0 or between 10 and 120; received 5", path: "timeout_sec", rule: "cancel_all_after.timeout_range"},
		{name: "cancel all after side label", err: batchErr(CancelAllAfterToProto(nil, 30, nil, refStr("both"), nil)),
			code: orderv1.ErrorCode_ERROR_CODE_INVALID_SIDE, msg: "side must be buy or sell"},
		{name: "trigger cancel all over 100 symbols", err: batchErr(CancelAllTriggersToProto(nil, ids(101), nil, nil, false, nil)),
			code: orderv1.ErrorCode_ERROR_CODE_CANCEL_SCOPE_TOO_LARGE, msg: "triggers.cancel_all accepts at most 100 symbol_ids", path: "symbol_ids", rule: "repeated.max_items"},
		{name: "trigger cancel all side label", err: batchErr(CancelAllTriggersToProto(nil, nil, refStr("both"), nil, false, nil)),
			code: orderv1.ErrorCode_ERROR_CODE_INVALID_SIDE, msg: "side must be buy or sell"},
		{name: "trigger cancel all type label", err: batchErr(CancelAllTriggersToProto(nil, nil, nil, []string{"iceberg"}, false, nil)),
			code: orderv1.ErrorCode_ERROR_CODE_INVALID_TRIGGER_TYPE, msg: `trigger_type "iceberg" must be stop_loss, take_profit, trailing_stop, twap, ladder, or pov`},
	} {
		requireLocalRefusal(t, tc)
	}
}

func TestTriggerCreateRefusalsCarryTheContractCodes(t *testing.T) {
	const (
		tif   = orderv1.ErrorCode_ERROR_CODE_INVALID_TIME_IN_FORCE
		flags = orderv1.ErrorCode_ERROR_CODE_INVALID_ORDER_FLAGS
	)
	create := func(kind, side, orderType string, limitPrice *models.PriceInput, source, tifLabel string, postOnly bool, opts CreateTriggerOptions) error {
		var trigger *models.PriceInput
		if kind == "stop_loss" || kind == "take_profit" {
			trigger = refPrice("60000")
		}
		_, err := CreateTriggerToProto(1, "BTC-USDT", kind, trigger, side, models.QtyFromDecimal("0.001"), orderType, limitPrice, source, tifLabel, nil, nil, postOnly, 8, opts)
		return err
	}
	trailing := CreateTriggerOptions{TrailingDistanceBps: refI32(100)}
	twap := CreateTriggerOptions{TwapDurationMs: refI64(60_000), TwapSliceIntervalMs: refI64(1_000)}
	ladder := CreateTriggerOptions{LadderPriceMin: refPrice("30000"), LadderPriceMax: refPrice("31000"), LadderLevels: refI32(5), LadderDistribution: new("even")}
	pov := CreateTriggerOptions{PovParticipationRateBps: refI32(1_000), PovDurationMs: refI64(60_000)}
	with := func(base CreateTriggerOptions, edit func(*CreateTriggerOptions)) CreateTriggerOptions {
		edit(&base)
		return base
	}
	buyLimit := "trigger.trailing_stop.limit_price_ticks"
	for _, tc := range []localRefusal{
		{name: "trigger type label", err: create("iceberg", "buy", "market", nil, "", "", false, CreateTriggerOptions{}),
			code: orderv1.ErrorCode_ERROR_CODE_INVALID_TRIGGER_TYPE, msg: "trigger_type must be stop_loss, take_profit, trailing_stop, twap, ladder, or pov"},
		{name: "side label", err: create("stop_loss", "hold", "market", nil, "", "", false, CreateTriggerOptions{}),
			code: orderv1.ErrorCode_ERROR_CODE_INVALID_SIDE, msg: "side must be buy or sell", path: "trigger.stop_loss.side", rule: "enum.defined_only"},
		{name: "order type label", err: create("stop_loss", "sell", "stop", nil, "", "", false, CreateTriggerOptions{}),
			code: orderv1.ErrorCode_ERROR_CODE_INVALID_ORDER_TYPE, msg: "order_type must be limit or market"},
		{name: "missing order type keeps no code", err: create("stop_loss", "sell", "", nil, "", "", false, CreateTriggerOptions{}),
			msg: "order_type must be limit or market"},
		{name: "stp label", err: create("stop_loss", "sell", "market", nil, "", "", false, CreateTriggerOptions{SelfTradePreventionMode: refStr("none")}),
			code: orderv1.ErrorCode_ERROR_CODE_INVALID_STP_MODE, msg: "self_trade_prevention_mode must be expire_taker, expire_maker, expire_both, or decrement", path: "trigger.self_trade_prevention_mode", rule: "enum.defined_only"},
		{name: "fee asset label", err: create("stop_loss", "buy", "market", nil, "", "", false, CreateTriggerOptions{FeeAsset: refStr("btc")}),
			code: orderv1.ErrorCode_ERROR_CODE_FEE_ASSET_INVALID, msg: "fee_asset must be quote or base", path: "trigger.fee_asset", rule: "enum.defined_only"},
		{name: "price source label", err: create("stop_loss", "sell", "market", nil, "book", "", false, CreateTriggerOptions{}),
			code: orderv1.ErrorCode_ERROR_CODE_TRIGGER_PRICE_SOURCE_UNSUPPORTED, msg: "trigger_price_source must be last, index, or mark"},
		{name: "price source label on a twap", err: create("twap", "buy", "market", nil, "book", "", false, twap),
			code: orderv1.ErrorCode_ERROR_CODE_TRIGGER_PRICE_SOURCE_UNSUPPORTED, msg: "trigger_price_source must be last, index, or mark"},
		{name: "tif label", err: create("stop_loss", "sell", "limit", refPrice("59000"), "", "gtd", false, CreateTriggerOptions{}),
			code: tif, msg: "tif must be gtc, ioc or fok"},
		{name: "market child tif gtc", err: create("stop_loss", "sell", "market", nil, "", "gtc", false, CreateTriggerOptions{}),
			code: tif, msg: "tif=gtc applies only to limit children; a market child or trailing_stop executes IOC"},
		{name: "ladder tif ioc", err: create("ladder", "buy", "limit", nil, "", "ioc", false, ladder),
			code: tif, msg: "tif must be gtc for ladder or twap limit slices"},
		{name: "pov tif gtc", err: create("pov", "buy", "", refPrice("60000"), "", "gtc", false, pov),
			code: tif, msg: "tif=gtc does not apply to a pov: a pov places IOC limit slices"},
		{name: "market child post_only", err: create("stop_loss", "sell", "market", nil, "", "", true, CreateTriggerOptions{}),
			code: flags, msg: "post_only is only valid for limit GTC executions"},
		{name: "limit ioc child post_only", err: create("stop_loss", "sell", "limit", refPrice("59000"), "", "ioc", true, CreateTriggerOptions{}),
			code: flags, msg: "post_only is only valid for limit GTC executions"},
		{name: "trailing stop post_only", err: create("trailing_stop", "sell", "", nil, "", "", true, trailing),
			code: flags, msg: "post_only applies only to limit GTC stops or ladder"},
		{name: "pov post_only", err: create("pov", "buy", "", refPrice("60000"), "", "", true, pov),
			code: flags, msg: "post_only does not apply to a pov: a pov places IOC limit slices"},
		{name: "market child slippage ticks and bps", err: create("stop_loss", "sell", "market", nil, "", "", false, CreateTriggerOptions{MaxSlippageTicks: refI64(1), MaxSlippageBps: refI32(1)}),
			code: orderv1.ErrorCode_ERROR_CODE_SLIPPAGE_BOUNDS_CONFLICT, msg: "set at most one of max_slippage_ticks or max_slippage_bps"},
		{name: "trailing slippage ticks and bps", err: create("trailing_stop", "sell", "", nil, "", "", false, with(trailing, func(o *CreateTriggerOptions) { o.MaxSlippageTicks, o.MaxSlippageBps = refI64(1), refI32(1) })),
			code: orderv1.ErrorCode_ERROR_CODE_SLIPPAGE_BOUNDS_CONFLICT, msg: "set at most one of max_slippage_ticks or max_slippage_bps"},
		{name: "twap limit slices with slippage", err: create("twap", "buy", "limit", refPrice("60000"), "", "", false, with(twap, func(o *CreateTriggerOptions) { o.MaxSlippageBps = refI32(10) })),
			code: orderv1.ErrorCode_ERROR_CODE_LIMIT_CHILD_SLIPPAGE_SET, msg: "max_slippage_ticks and max_slippage_bps apply only to market children or trailing_stop"},
		{name: "ladder with slippage keeps no code", err: create("ladder", "buy", "limit", nil, "", "", false, with(ladder, func(o *CreateTriggerOptions) { o.MaxSlippageBps = refI32(10) })),
			msg: "max_slippage_ticks and max_slippage_bps apply only to market children or trailing_stop"},
		{name: "buy trailing stop without a limit", err: create("trailing_stop", "buy", "", nil, "", "", false, trailing),
			code: orderv1.ErrorCode_ERROR_CODE_TRIGGER_BUY_REQUIRES_LIMIT, msg: "trailing_stop with side=buy requires limit_price, the maximum price the child pays", path: buyLimit, rule: "buy_required"},
		{name: "buy trailing stop with a zero limit", err: create("trailing_stop", "buy", "", refPrice("0"), "", "", false, trailing),
			code: orderv1.ErrorCode_ERROR_CODE_TRIGGER_BUY_REQUIRES_LIMIT, msg: "limit_price must be positive", path: buyLimit, rule: "buy_required"},
		{name: "sell trailing stop with a limit", err: create("trailing_stop", "sell", "", refPrice("60000"), "", "", false, trailing),
			code: orderv1.ErrorCode_ERROR_CODE_TRAILING_LIMIT_PRICE_BUY_ONLY, msg: "trailing_stop with side=sell does not accept limit_price; only a buy has a maximum price", path: buyLimit, rule: "sell_unset"},
		{name: "sell trailing stop with a limit child", err: create("trailing_stop", "sell", "limit", nil, "", "", false, trailing),
			code: orderv1.ErrorCode_ERROR_CODE_TRAILING_CHILD_NOT_MARKET, msg: "order_type=limit applies only to buy trailing_stop children"},
		{name: "buy trailing stop limit below activation", err: create("trailing_stop", "buy", "", refPrice("60000"), "", "", false, with(trailing, func(o *CreateTriggerOptions) { o.ActivationPrice = refPrice("61000") })),
			code: orderv1.ErrorCode_ERROR_CODE_BAD_PRICE, msg: "trailing_stop limit_price must be at least activation_price", path: buyLimit, rule: "buy_at_least_activation"},
		{name: "trailing slippage bps above 10000", err: create("trailing_stop", "sell", "", nil, "", "", false, with(trailing, func(o *CreateTriggerOptions) { o.MaxSlippageBps = refI32(10_001) })),
			code: orderv1.ErrorCode_ERROR_CODE_MAX_SLIPPAGE_INVALID, msg: "max_slippage_bps must be between 1 and 9999"},
		{name: "trailing slippage bps zero keeps its code", err: create("trailing_stop", "sell", "", nil, "", "", false, with(trailing, func(o *CreateTriggerOptions) { o.MaxSlippageBps = refI32(0) })),
			code: orderv1.ErrorCode_ERROR_CODE_SLIPPAGE_BPS_INVALID, msg: "max_slippage_bps must be between 1 and 9999"},
		{name: "trigger price finer than a tick", err: func() error {
			_, err := CreateTriggerToProto(1, "BTC-USDT", "stop_loss", refPrice("60000.0000000001"), "sell", models.QtyFromDecimal("0.001"), "market", nil, "", "", nil, nil, false, 8, CreateTriggerOptions{})
			return err
		}(), code: orderv1.ErrorCode_ERROR_CODE_PRICE_TICK_SIZE, msg: "trigger_price supports at most 9 decimal places: 60000.0000000001", path: "trigger.stop_loss.trigger_price_ticks", rule: "tick_size"},
		{name: "trigger qty finer than the pair's scale", err: func() error {
			_, err := CreateTriggerToProto(1, "BTC-USDT", "stop_loss", refPrice("60000"), "sell", models.QtyFromDecimal("0.000000001"), "market", nil, "", "", nil, nil, false, 8, CreateTriggerOptions{})
			return err
		}(), code: orderv1.ErrorCode_ERROR_CODE_QTY_STEP_SIZE, msg: "qty supports at most 8 decimal places: 0.000000001", path: "trigger.qty_scaled", rule: "step_size"},
		{name: "trigger limit price finer than a tick", err: create("stop_loss", "sell", "limit", refPrice("59000.0000000001"), "", "", false, CreateTriggerOptions{}),
			code: orderv1.ErrorCode_ERROR_CODE_PRICE_TICK_SIZE, msg: "limit_price supports at most 9 decimal places: 59000.0000000001", path: "trigger.stop_loss.child.limit_gtc.price_ticks", rule: "tick_size"},
	} {
		requireLocalRefusal(t, tc)
	}
}

func TestOcoAndTriggerModifyRefusalsCarryTheContractCodes(t *testing.T) {
	oco := func(edit func(*models.CreateOcoInput)) error {
		in := models.CreateOcoInput{
			Symbol:     "BTC-USDT",
			Side:       "sell",
			Qty:        models.QtyFromDecimal("0.001"),
			TakeProfit: models.RiskLegInput{TriggerPrice: models.PriceFromDecimal("70000")},
			StopLoss:   models.RiskLegInput{TriggerPrice: models.PriceFromDecimal("50000")},
		}
		edit(&in)
		_, err := CreateOcoToProto(1, in, nil, 8)
		return err
	}
	const stpMsg = "self_trade_prevention_mode of an OCO must be expire_taker, expire_maker, or expire_both; decrement is not supported on an OCO"
	for _, tc := range []localRefusal{
		{name: "oco side label", err: oco(func(in *models.CreateOcoInput) { in.Side = "hold" }),
			code: orderv1.ErrorCode_ERROR_CODE_INVALID_SIDE, msg: "side must be buy or sell"},
		{name: "oco stp decrement", err: oco(func(in *models.CreateOcoInput) { in.SelfTradePreventionMode = refStr("decrement") }),
			code: orderv1.ErrorCode_ERROR_CODE_STP_MODE_NOT_ALLOWED, msg: stpMsg},
		{name: "oco stp label", err: oco(func(in *models.CreateOcoInput) { in.SelfTradePreventionMode = refStr("none") }),
			code: orderv1.ErrorCode_ERROR_CODE_INVALID_STP_MODE, msg: stpMsg},
		{name: "oco leg mark price", err: oco(func(in *models.CreateOcoInput) { in.StopLoss.TriggerPriceSource = "mark" }),
			code: orderv1.ErrorCode_ERROR_CODE_TRIGGER_PRICE_SOURCE_UNSUPPORTED, msg: "stop_loss.trigger_price_source of an OCO leg must be last or index; mark is not supported on an OCO"},
		{name: "oco leg price source label", err: oco(func(in *models.CreateOcoInput) { in.TakeProfit.TriggerPriceSource = "book" }),
			code: orderv1.ErrorCode_ERROR_CODE_TRIGGER_PRICE_SOURCE_UNSUPPORTED, msg: "take_profit.trigger_price_source must be last, index, or mark"},
		{name: "oco qty finer than the pair's scale", err: oco(func(in *models.CreateOcoInput) { in.Qty = models.QtyFromDecimal("0.000000001") }),
			code: orderv1.ErrorCode_ERROR_CODE_QTY_STEP_SIZE, msg: "qty supports at most 8 decimal places: 0.000000001", path: "oco.qty_scaled", rule: "step_size"},
		{name: "modify slippage ticks and bps", err: func() error {
			_, err := ModifyTriggerToProto("trg_2", 1, "BTC-USDT", nil, ModifyTriggerOptions{MaxSlippageTicks: refI64(1), MaxSlippageBps: refI32(1)})
			return err
		}(), code: orderv1.ErrorCode_ERROR_CODE_SLIPPAGE_BOUNDS_CONFLICT, msg: "set at most one of max_slippage_ticks or max_slippage_bps"},
		{name: "modify trigger price finer than a tick", err: func() error {
			_, err := ModifyTriggerToProto("trg_2", 1, "BTC-USDT", nil, ModifyTriggerOptions{TriggerPrice: refPrice("1.0000000001")})
			return err
		}(), code: orderv1.ErrorCode_ERROR_CODE_PRICE_TICK_SIZE, msg: "trigger_price supports at most 9 decimal places: 1.0000000001", path: "trigger_price_ticks", rule: "tick_size"},
	} {
		requireLocalRefusal(t, tc)
	}
}
