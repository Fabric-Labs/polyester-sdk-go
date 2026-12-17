package codecs

import (
	"testing"

	orderv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/orders/v1"
	"github.com/Fabric-Labs/polyester-sdk-go/models"
)

// A trigger's or an OCO's quantity or price with more decimals than the
// market takes is refused with its code and one violation, the field the
// API names for the same refusal and its rule, as an order's is: step_size
// for a quantity, tick_size for a price.
func TestTriggerAndOcoPrecisionRefusalsNameTheirField(t *testing.T) {
	const (
		step     = orderv1.ErrorCode_ERROR_CODE_QTY_STEP_SIZE
		tick     = orderv1.ErrorCode_ERROR_CODE_PRICE_TICK_SIZE
		fineQty  = "0.000000001"      // 9 decimals on a pair of 8
		finePx   = "60000.0000000001" // 10 decimals: finer than any tick
		qtyMsg   = "qty supports at most 8 decimal places: " + fineQty
		priceMsg = " supports at most 9 decimal places: " + finePx
	)
	create := func(kind, side, orderType string, triggerPrice, limitPrice *models.PriceInput, qty, tif string, opts CreateTriggerOptions) error {
		_, err := CreateTriggerToProto(1, "BTC-USDT", kind, triggerPrice, side, models.QtyFromDecimal(qty), orderType, limitPrice, "", tif, nil, nil, false, 8, opts)
		return err
	}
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
	modify := func(opts ModifyTriggerOptions) error {
		_, err := ModifyTriggerToProto("trg_2", 1, "BTC-USDT", nil, opts)
		return err
	}
	trailing := func(opts CreateTriggerOptions) CreateTriggerOptions {
		opts.TrailingDistanceBps = refI32(100)
		return opts
	}
	for _, tc := range []localRefusal{
		{name: "trigger qty", err: create("stop_loss", "sell", "market", refPrice("60000"), nil, fineQty, "", CreateTriggerOptions{}),
			code: step, msg: qtyMsg, path: "trigger.qty_scaled", rule: "step_size"},
		{name: "stop loss trigger price", err: create("stop_loss", "sell", "market", refPrice(finePx), nil, "0.001", "", CreateTriggerOptions{}),
			code: tick, msg: "trigger_price" + priceMsg, path: "trigger.stop_loss.trigger_price_ticks", rule: "tick_size"},
		{name: "take profit trigger price", err: create("take_profit", "sell", "market", refPrice(finePx), nil, "0.001", "", CreateTriggerOptions{}),
			code: tick, msg: "trigger_price" + priceMsg, path: "trigger.take_profit.trigger_price_ticks", rule: "tick_size"},
		{name: "stop loss limit child", err: create("stop_loss", "sell", "limit", refPrice("60000"), refPrice(finePx), "0.001", "", CreateTriggerOptions{}),
			code: tick, msg: "limit_price" + priceMsg, path: "trigger.stop_loss.child.limit_gtc.price_ticks", rule: "tick_size"},
		{name: "take profit limit ioc child", err: create("take_profit", "sell", "limit", refPrice("60000"), refPrice(finePx), "0.001", "ioc", CreateTriggerOptions{}),
			code: tick, msg: "limit_price" + priceMsg, path: "trigger.take_profit.child.limit_ioc.price_ticks", rule: "tick_size"},
		{name: "trailing maximum", err: create("trailing_stop", "buy", "", nil, refPrice(finePx), "0.001", "", trailing(CreateTriggerOptions{})),
			code: tick, msg: "limit_price" + priceMsg, path: "trigger.trailing_stop.limit_price_ticks", rule: "tick_size"},
		{name: "trailing activation", err: create("trailing_stop", "sell", "", nil, nil, "0.001", "", trailing(CreateTriggerOptions{ActivationPrice: refPrice(finePx)})),
			code: tick, msg: "activation_price" + priceMsg, path: "trigger.trailing_stop.activation_price_ticks", rule: "tick_size"},
		{name: "twap limit", err: create("twap", "sell", "limit", nil, refPrice(finePx), "0.001", "", CreateTriggerOptions{TwapDurationMs: refI64(60_000), TwapSliceIntervalMs: refI64(1_000)}),
			code: tick, msg: "limit_price" + priceMsg, path: "trigger.twap.limit_gtc.price_ticks", rule: "tick_size"},
		{name: "pov limit", err: create("pov", "sell", "", nil, refPrice(finePx), "0.001", "", CreateTriggerOptions{PovParticipationRateBps: refI32(1_000), PovDurationMs: refI64(60_000)}),
			code: tick, msg: "limit_price" + priceMsg, path: "trigger.pov.limit_price_ticks", rule: "tick_size"},
		{name: "ladder minimum", err: create("ladder", "sell", "", nil, nil, "0.001", "", CreateTriggerOptions{LadderPriceMin: refPrice(finePx), LadderPriceMax: refPrice("61000"), LadderLevels: refI32(5), LadderDistribution: new("even")}),
			code: tick, msg: "ladder_price_min" + priceMsg, path: "trigger.ladder.range.price_min_ticks", rule: "tick_size"},
		{name: "ladder maximum", err: create("ladder", "sell", "", nil, nil, "0.001", "", CreateTriggerOptions{LadderPriceMin: refPrice("59000"), LadderPriceMax: refPrice(finePx), LadderLevels: refI32(5), LadderDistribution: new("even")}),
			code: tick, msg: "ladder_price_max" + priceMsg, path: "trigger.ladder.range.price_max_ticks", rule: "tick_size"},
		{name: "modify trigger price", err: modify(ModifyTriggerOptions{TriggerPrice: refPrice(finePx)}),
			code: tick, msg: "trigger_price" + priceMsg, path: "trigger_price_ticks", rule: "tick_size"},
		{name: "modify activation price", err: modify(ModifyTriggerOptions{ActivationPrice: refPrice(finePx)}),
			code: tick, msg: "activation_price" + priceMsg, path: "activation_price_ticks", rule: "tick_size"},
		{name: "oco qty", err: oco(func(in *models.CreateOcoInput) { in.Qty = models.QtyFromDecimal(fineQty) }),
			code: step, msg: qtyMsg, path: "oco.qty_scaled", rule: "step_size"},
		{name: "oco take profit trigger price", err: oco(func(in *models.CreateOcoInput) { in.TakeProfit.TriggerPrice = models.PriceFromDecimal(finePx) }),
			code: tick, msg: "take_profit.trigger_price" + priceMsg, path: "oco.take_profit.trigger_price_ticks", rule: "tick_size"},
		{name: "oco stop loss trigger price", err: oco(func(in *models.CreateOcoInput) { in.StopLoss.TriggerPrice = models.PriceFromDecimal(finePx) }),
			code: tick, msg: "stop_loss.trigger_price" + priceMsg, path: "oco.stop_loss.trigger_price_ticks", rule: "tick_size"},
		{name: "oco stop loss limit child", err: oco(func(in *models.CreateOcoInput) { in.StopLoss.LimitPrice = refPrice(finePx) }),
			code: tick, msg: "stop_loss.limit_price" + priceMsg, path: "oco.stop_loss.child.limit_gtc.price_ticks", rule: "tick_size"},
	} {
		requireLocalRefusal(t, tc)
	}
}
