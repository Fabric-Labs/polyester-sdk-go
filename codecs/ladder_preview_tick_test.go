package codecs

import (
	stderrors "errors"
	"testing"

	sdkerrors "github.com/Fabric-Labs/polyester-sdk-go/errors"
	orderv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/orders/v1"
	triggersv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/triggers/v1"
	"github.com/Fabric-Labs/polyester-sdk-go/models"
)

// xrpPair is XRP-USDT-like: a 0.0001 USDT tick and a 1 XRP step.
func xrpPair() models.PairConstraints {
	return models.PairConstraints{Symbol: "XRP-USDT", SymbolID: 9, BaseQuantityScale: 6, TickSizeTicks: 100_000, StepSizeScaled: 1_000_000}
}

func tickRefusal(t *testing.T, err error, path string) {
	t.Helper()
	var validation *sdkerrors.ValidationError
	if !stderrors.As(err, &validation) {
		t.Fatalf("want *errors.ValidationError, got %T %v", err, err)
	}
	if validation.Code != orderv1.ErrorCode_ERROR_CODE_PRICE_TICK_SIZE.String() {
		t.Fatalf("code %q, want ERROR_CODE_PRICE_TICK_SIZE", validation.Code)
	}
	if len(validation.Violations) != 1 || validation.Violations[0].FieldPath != path {
		t.Fatalf("violations %+v, want one at %s", validation.Violations, path)
	}
}

// A custom level price off the pair's tick, such as 0.85001 on a 0.0001
// tick, is refused as the create is: ERROR_CODE_PRICE_TICK_SIZE at the
// price's field path, never previewed.
func TestPreviewLadderRefusesAnOffTickCustomPrice(t *testing.T) {
	ladder := &triggersv1.LadderTrigger{
		Side:             orderv1.Side_SELL,
		Prices:           &triggersv1.LadderTrigger_CustomPrices{CustomPrices: &triggersv1.LadderPrices{PriceTicks: []int64{850_000_000, 850_010_000, 860_000_000}}},
		SizeDistribution: triggersv1.LadderDistribution_EVEN,
	}
	levels, err := PreviewLadder(xrpPair(), 30_000_000, ladder)
	if levels != nil {
		t.Fatalf("previewed %+v", levels)
	}
	tickRefusal(t, err, "trigger.ladder.custom_prices.price_ticks[1]")
}

// A range bound off tick is refused at its own field path, as the create's
// answer names it.
func TestPreviewLadderNamesAnOffTickRangeBound(t *testing.T) {
	_, err := PreviewLadder(xrpPair(), 30_000_000, rangeLadder(850_010_000, 860_000_000, 3, triggersv1.LadderDistribution_EVEN))
	tickRefusal(t, err, "trigger.ladder.range.price_min_ticks")
	_, err = PreviewLadder(xrpPair(), 30_000_000, rangeLadder(850_000_000, 860_010_000, 3, triggersv1.LadderDistribution_EVEN))
	tickRefusal(t, err, "trigger.ladder.range.price_max_ticks")
}

// On-tick custom prices preview as before.
func TestPreviewLadderKeepsOnTickCustomPrices(t *testing.T) {
	ladder := &triggersv1.LadderTrigger{
		Side:             orderv1.Side_SELL,
		Prices:           &triggersv1.LadderTrigger_CustomPrices{CustomPrices: &triggersv1.LadderPrices{PriceTicks: []int64{850_000_000, 850_100_000, 860_000_000}}},
		SizeDistribution: triggersv1.LadderDistribution_EVEN,
	}
	levels, err := PreviewLadder(xrpPair(), 30_000_000, ladder)
	if err != nil || len(levels) != 3 {
		t.Fatalf("levels %+v, err %v", levels, err)
	}
}
