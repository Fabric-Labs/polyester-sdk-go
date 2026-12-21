package codecs

import (
	"testing"

	orderv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/orders/v1"
	"github.com/Fabric-Labs/polyester-sdk-go/models"
)

// standaloneTrailingWith encodes a standalone trailing stop of 0.002
// BTC-USDT on side, 100 bps behind, with maximum price limit, activation
// price activation and slippage cap bps (nil for none).
func standaloneTrailingWith(side string, limit, activation *models.PriceInput, bps *int32) error {
	_, err := CreateTriggerToProto(1, "BTC-USDT", "trailing_stop", nil, side, models.QtyFromDecimal("0.002"), "", limit, "", "", nil, nil, false, 8,
		CreateTriggerOptions{TrailingDistanceBps: refI32(100), ActivationPrice: activation, MaxSlippageBps: bps})
	return err
}

// A standalone trailing stop is refused before sending as the Triggers API
// answers it: a SELL's maximum price with
// ERROR_CODE_TRAILING_LIMIT_PRICE_BUY_ONLY and sell_unset, a BUY's maximum
// below its activation price with ERROR_CODE_BAD_PRICE and
// buy_at_least_activation, both at trigger.trailing_stop.limit_price_ticks,
// and a slippage cap of 10000 with ERROR_CODE_MAX_SLIPPAGE_INVALID, the
// API's side-specific message and sell_below_10000 or buy_below_10000 at
// trigger.trailing_stop.max_slippage_bps. The API checks the maximum's side
// rule, then the distance and the activation price, then the cap: the
// side rule answers before a sell's distance of 10000, and either answers
// before a cap of 10000.
func TestAStandaloneTrailingStopIsRefusedAsTheTriggersAPIAnswers(t *testing.T) {
	const (
		limitPath    = "trigger.trailing_stop.limit_price_ticks"
		slippagePath = "trigger.trailing_stop.max_slippage_bps"
		sellUnset    = "trailing_stop with side=sell does not accept limit_price; only a buy has a maximum price"
		belowActive  = "trailing_stop limit_price must be at least activation_price"
		buyRequired  = "trailing_stop with side=buy requires limit_price, the maximum price the child pays"
		sell10000    = "max_slippage_bps must be below 10000 for a SELL trailing stop"
		buy10000     = "max_slippage_bps must be below 10000 for a BUY trailing stop"
	)
	full := refI32(10_000)
	maximum, activation := refPrice("100"), refPrice("110")
	for _, tc := range []localRefusal{
		{name: "sell with a maximum", err: standaloneTrailingWith("sell", maximum, nil, nil),
			code: orderv1.ErrorCode_ERROR_CODE_TRAILING_LIMIT_PRICE_BUY_ONLY, msg: sellUnset, path: limitPath, rule: "sell_unset"},
		{name: "buy with a maximum below its activation price", err: standaloneTrailingWith("buy", maximum, activation, nil),
			code: orderv1.ErrorCode_ERROR_CODE_BAD_PRICE, msg: belowActive, path: limitPath, rule: "buy_at_least_activation"},
		{name: "sell with a slippage cap of 10000", err: standaloneTrailingWith("sell", nil, nil, full),
			code: orderv1.ErrorCode_ERROR_CODE_MAX_SLIPPAGE_INVALID, msg: sell10000, path: slippagePath, rule: "sell_below_10000"},
		{name: "buy with a slippage cap of 10000", err: standaloneTrailingWith("buy", maximum, nil, full),
			code: orderv1.ErrorCode_ERROR_CODE_MAX_SLIPPAGE_INVALID, msg: buy10000, path: slippagePath, rule: "buy_below_10000"},
		{name: "sell with a maximum and a slippage cap of 10000", err: standaloneTrailingWith("sell", maximum, nil, full),
			code: orderv1.ErrorCode_ERROR_CODE_TRAILING_LIMIT_PRICE_BUY_ONLY, msg: sellUnset, path: limitPath, rule: "sell_unset"},
		{name: "buy below its activation price with a slippage cap of 10000", err: standaloneTrailingWith("buy", maximum, activation, full),
			code: orderv1.ErrorCode_ERROR_CODE_BAD_PRICE, msg: belowActive, path: limitPath, rule: "buy_at_least_activation"},
		{name: "buy without a maximum and a slippage cap of 10000", err: standaloneTrailingWith("buy", nil, nil, full),
			code: orderv1.ErrorCode_ERROR_CODE_TRIGGER_BUY_REQUIRES_LIMIT, msg: buyRequired, path: limitPath, rule: "buy_required"},
		{name: "sell with a maximum and a distance of 10000", err: func() error {
			_, err := CreateTriggerToProto(1, "BTC-USDT", "trailing_stop", nil, "sell", models.QtyFromDecimal("0.002"), "", maximum, "", "", nil, nil, false, 8,
				CreateTriggerOptions{TrailingDistanceBps: refI32(10_000)})
			return err
		}(), code: orderv1.ErrorCode_ERROR_CODE_TRAILING_LIMIT_PRICE_BUY_ONLY, msg: sellUnset, path: limitPath, rule: "sell_unset"},
	} {
		requireLocalRefusal(t, tc)
	}
}

// A trailing stop's slippage cap below 10000 is sent on either side, and a
// cap of 0 keeps its refusal.
func TestATrailingStopCapBelow10000IsSentAnd0KeepsItsRefusal(t *testing.T) {
	for _, side := range []string{"sell", "buy"} {
		var maximum *models.PriceInput
		if side == "buy" {
			maximum = refPrice("100")
		}
		if err := standaloneTrailingWith(side, maximum, nil, refI32(9_999)); err != nil {
			t.Errorf("%s with a cap of 9999: %v", side, err)
		}
		requireLocalRefusal(t, localRefusal{name: side + " with a cap of 0", err: standaloneTrailingWith(side, maximum, nil, refI32(0)),
			code: orderv1.ErrorCode_ERROR_CODE_SLIPPAGE_BPS_INVALID, msg: "max_slippage_bps must be between 1 and 9999"})
	}
}
