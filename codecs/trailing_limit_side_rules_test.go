package codecs

import (
	stderrors "errors"
	"testing"

	sdkerrors "github.com/Fabric-Labs/polyester-sdk-go/errors"
	orderv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/orders/v1"
	"github.com/Fabric-Labs/polyester-sdk-go/models"
)

// trailingSideCall encodes one request with a trailing stop; it returns the
// encoder's refusal.
type trailingSideCall struct {
	name, path string
	call       func() error
}

func attachedTrailing(side string, limit *models.PriceInput) models.CreateOrderRequest {
	symbolID := uint32(1)
	return models.CreateOrderRequest{
		Symbol: refStr("BTC-USDT"), SymbolID: &symbolID, Side: side, OrderType: "market",
		Qty:          models.QtyFromDecimal("0.001"),
		AttachedRisk: &models.AttachedRiskInput{TrailingStop: &models.TrailingStopInput{DistanceBps: refI32(100), LimitPrice: limit}},
	}
}

func standaloneTrailing(side string, limit *models.PriceInput) error {
	_, err := CreateTriggerToProto(1, "BTC-USDT", "trailing_stop", nil, side, models.QtyFromDecimal("0.001"), "", limit, "", "", nil, nil, false, 8,
		CreateTriggerOptions{TrailingDistanceBps: refI32(100)})
	return err
}

func requireSideRule(t *testing.T, tc trailingSideCall, code orderv1.ErrorCode, rule string) {
	t.Helper()
	err := tc.call()
	var validation *sdkerrors.ValidationError
	if !stderrors.As(err, &validation) || validation.Code != code.String() {
		t.Fatalf("%s: err = %v, want %s", tc.name, err, code)
	}
	violations := sdkerrors.Violations(err)
	if len(violations) != 1 || violations[0].FieldPath != tc.path || violations[0].RuleID != rule {
		t.Fatalf("%s: violations = %+v, want %s / %s", tc.name, violations, tc.path, rule)
	}
}

// A maximum price on a trailing stop that sells, attached to an order that
// buys or standalone with side sell, is refused before sending with
// ERROR_CODE_TRAILING_LIMIT_PRICE_BUY_ONLY at the trailing stop's
// limit_price_ticks, rule sell_unset, as the API answers it.
func TestAMaximumOnASellingTrailingStopIsTrailingLimitPriceBuyOnly(t *testing.T) {
	const attached = "order.attached_risk.trailing_stop.limit_price_ticks"
	maximum := refPrice("80000")
	for _, tc := range []trailingSideCall{
		{"create", attached, func() error {
			_, err := CreateOrderToProto(attachedTrailing("buy", maximum), 8, 2)
			return err
		}},
		{"preview", attached, func() error {
			_, err := PreviewOrderToProto(attachedTrailing("buy", maximum), 8, 2)
			return err
		}},
		{"standalone trigger", "trigger.trailing_stop.limit_price_ticks", func() error {
			return standaloneTrailing("sell", maximum)
		}},
	} {
		requireSideRule(t, tc, orderv1.ErrorCode_ERROR_CODE_TRAILING_LIMIT_PRICE_BUY_ONLY, "sell_unset")
	}
}

// A trailing stop that buys without a maximum price (attached to an order
// that sells, standalone with side buy, or a modify's or batch replace's
// maximum of 0, which the wire reads as none) is refused before sending
// with ERROR_CODE_TRIGGER_BUY_REQUIRES_LIMIT, rule buy_required, never
// ERROR_CODE_BAD_PRICE.
func TestAMissingBuyBackMaximumIsTriggerBuyRequiresLimit(t *testing.T) {
	const attached = "order.attached_risk.trailing_stop.limit_price_ticks"
	zero := &models.AttachedRiskInput{TrailingStop: &models.TrailingStopInput{DistanceBps: refI32(100), LimitPrice: refPrice("0")}}
	key := models.OrderKeyByID(FormatID(100))
	for _, tc := range []trailingSideCall{
		{"create", attached, func() error {
			_, err := CreateOrderToProto(attachedTrailing("sell", nil), 8, 2)
			return err
		}},
		{"preview", attached, func() error {
			_, err := PreviewOrderToProto(attachedTrailing("sell", nil), 8, 2)
			return err
		}},
		{"modify", "new_attached_risk.trailing_stop.limit_price_ticks", func() error {
			_, err := ModifyOrderToProto("BTC-USDT", 1, key, nil, nil, nil, nil, zero, false, nil, nil, 8)
			return err
		}},
		{"batch replace", "items[0].new_attached_risk.trailing_stop.limit_price_ticks", func() error {
			_, err := BatchReplaceOrdersToProto([]models.BatchReplaceItem{{Key: key, NewAttachedRisk: zero}}, 1, nil, refStr("batch-1"), 8)
			return err
		}},
		{"standalone trigger", "trigger.trailing_stop.limit_price_ticks", func() error {
			return standaloneTrailing("buy", nil)
		}},
	} {
		requireSideRule(t, tc, orderv1.ErrorCode_ERROR_CODE_TRIGGER_BUY_REQUIRES_LIMIT, "buy_required")
	}
}

// A maximum of 0 is no maximum on the wire, which the API accepts on a
// trailing stop that sells: a standalone sell trailing stop and an attached
// trailing stop on an order that buys send it as unset, never refused with
// ERROR_CODE_TRAILING_LIMIT_PRICE_BUY_ONLY.
func TestAZeroMaximumOnASellingTrailingStopIsSentAsNone(t *testing.T) {
	for _, zero := range []*models.PriceInput{refPrice("0"), refTicks(0)} {
		req, err := CreateTriggerToProto(1, "BTC-USDT", "trailing_stop", nil, "sell", models.QtyFromDecimal("0.001"), "", zero, "", "", nil, nil, false, 8,
			CreateTriggerOptions{TrailingDistanceBps: refI32(100)})
		if err != nil || req.GetTrigger().GetTrailingStop().GetLimitPriceTicks() != 0 {
			t.Fatalf("standalone sell with a zero maximum: %v, %v", req.GetTrigger().GetTrailingStop(), err)
		}
		for name, encode := range map[string]func(models.CreateOrderRequest, int, int) (any, error){
			"create":  func(r models.CreateOrderRequest, q, qq int) (any, error) { return CreateOrderToProto(r, q, qq) },
			"preview": func(r models.CreateOrderRequest, q, qq int) (any, error) { return PreviewOrderToProto(r, q, qq) },
		} {
			if _, err := encode(attachedTrailing("buy", zero), 8, 2); err != nil {
				t.Fatalf("%s: attached zero maximum on a buy order: %v", name, err)
			}
		}
	}
}
