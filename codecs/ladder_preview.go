package codecs

import (
	"fmt"
	"math/big"
	"slices"

	"github.com/Fabric-Labs/polyester-sdk-go/errors"
	orderv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/orders/v1"
	triggersv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/triggers/v1"
	"github.com/Fabric-Labs/polyester-sdk-go/models"
)

// LadderLevelPreview is one order of a previewed ladder: its price in 1e-9
// quote-unit ticks and its base quantity at the pair's base quantity scale.
type LadderLevelPreview struct {
	PriceTicks int64
	QtyScaled  int64
}

// PreviewLadder shows the orders a ladder would place for qtyScaled, its
// total base quantity at pair.BaseQuantityScale, lowest price first, as the
// contract's LadderTrigger and LadderRange describe them. The API remains
// authoritative: it also checks admission, balances and limits this preview
// cannot see.
//
// A range places level i at floor(i * span / (levels - 1)) ticks above its
// minimum, where span is the range in pair.TickSizeTicks. The total is split
// in whole step_size lots by weight with exact integers: each level gets the
// floor of its share, then the lots left over go one each to the levels with
// the largest remainders, the higher price first on ties. An exponential
// ladder's weights are computed exactly, however many levels it has.
//
// It returns a *errors.ValidationError with Code ERROR_CODE_QTY_STEP_SIZE
// for a total that is not a whole number of lots, ERROR_CODE_PRICE_TICK_SIZE
// for a range bound or a custom price off tick, naming its field path as the
// create's answer does, ERROR_CODE_LADDER_RANGE_TOO_NARROW for a range
// holding fewer than levels - 1 ticks, and ERROR_CODE_LADDER_LEVEL_REJECTED
// for a level below the pair's minimums. Its LadderLevelCause then names the
// zero-based LevelIndex of the first such level and its CauseCode:
// ERROR_CODE_MIN_QTY for a level that gets no lot or less than
// pair.MinQtyScaled, and ERROR_CODE_MIN_NOTIONAL for one below
// pair.MinNotionalQuote (checked only when pair.MinNotionalComputable).
func PreviewLadder(pair models.PairConstraints, qtyScaled int64, ladder *triggersv1.LadderTrigger) ([]LadderLevelPreview, error) {
	if ladder == nil {
		return nil, &errors.ValidationError{Msg: "ladder is required"}
	}
	if pair.StepSizeScaled <= 0 {
		return nil, &errors.ValidationError{Msg: fmt.Sprintf("%s has no step size to split the ladder in lots", pair.Symbol)}
	}
	if qtyScaled <= 0 {
		return nil, &errors.ValidationError{Msg: "ladder quantity must be positive", Code: orderv1.ErrorCode_ERROR_CODE_BAD_QTY.String()}
	}
	if qtyScaled%pair.StepSizeScaled != 0 {
		return nil, &errors.ValidationError{Msg: fmt.Sprintf("ladder quantity %d is not a whole number of %s lots of %d", qtyScaled, pair.Symbol, pair.StepSizeScaled), Code: orderv1.ErrorCode_ERROR_CODE_QTY_STEP_SIZE.String()}
	}
	prices, err := ladderPreviewPrices(pair, ladder)
	if err != nil {
		return nil, err
	}
	weights, err := ladderPreviewWeights(ladder, len(prices))
	if err != nil {
		return nil, err
	}
	lots := splitLadderLots(qtyScaled/pair.StepSizeScaled, weights)
	out := make([]LadderLevelPreview, len(prices))
	for i := range prices {
		out[i] = LadderLevelPreview{PriceTicks: prices[i], QtyScaled: lots[i] * pair.StepSizeScaled}
	}
	for i, level := range out {
		var cause orderv1.ErrorCode
		switch {
		case level.QtyScaled == 0 || level.QtyScaled < pair.MinQtyScaled:
			cause = orderv1.ErrorCode_ERROR_CODE_MIN_QTY
		case pair.MinNotionalComputable && belowMinNotional(level, pair):
			cause = orderv1.ErrorCode_ERROR_CODE_MIN_NOTIONAL
		default:
			continue
		}
		index := uint32(i)
		return out, &errors.ValidationError{
			Msg:              fmt.Sprintf("ladder level %d gets %d at price %d, below the %s minimum (%s)", i, level.QtyScaled, level.PriceTicks, pair.Symbol, cause),
			Code:             orderv1.ErrorCode_ERROR_CODE_LADDER_LEVEL_REJECTED.String(),
			LadderLevelCause: errors.LadderLevelCause{CauseCode: cause.String(), LevelIndex: &index},
		}
	}
	return out, nil
}

// ladderPreviewPrices returns a ladder's prices, lowest first.
func ladderPreviewPrices(pair models.PairConstraints, ladder *triggersv1.LadderTrigger) ([]int64, error) {
	if custom := ladder.GetCustomPrices(); custom != nil {
		prices := custom.GetPriceTicks()
		if len(prices) < LadderPricesMin || len(prices) > LadderPricesMax {
			return nil, &errors.ValidationError{Msg: fmt.Sprintf("ladder has %d prices, outside %d..%d", len(prices), LadderPricesMin, LadderPricesMax), Code: orderv1.ErrorCode_ERROR_CODE_LADDER_LEVELS_INVALID.String()}
		}
		for i := 1; i < len(prices); i++ {
			if prices[i] <= prices[i-1] {
				return nil, &errors.ValidationError{Msg: "ladder prices must increase strictly", Code: orderv1.ErrorCode_ERROR_CODE_TRIGGER_PRICE_INVALID.String()}
			}
		}
		// A price off the pair's tick is refused as the create's answer
		// refuses it, at the price's own field path.
		if tick := pair.TickSizeTicks; tick > 0 {
			for i, price := range prices {
				if price%tick != 0 {
					return nil, offTick(fmt.Sprintf("ladder price %d is not a multiple of the %s tick size %d", price, pair.Symbol, tick), fmt.Sprintf("trigger.ladder.custom_prices.price_ticks[%d]", i))
				}
			}
		}
		return slices.Clone(prices), nil
	}
	priceRange := ladder.GetRange()
	if priceRange == nil {
		return nil, &errors.ValidationError{Msg: "ladder has neither a range nor individual prices", Code: orderv1.ErrorCode_ERROR_CODE_TRIGGER_PRICE_INVALID.String()}
	}
	levels := priceRange.GetLevels()
	if levels < LadderLevelsMin || levels > LadderLevelsMax {
		return nil, &errors.ValidationError{Msg: fmt.Sprintf("ladder levels %d is outside %d..%d", levels, LadderLevelsMin, LadderLevelsMax), Code: orderv1.ErrorCode_ERROR_CODE_LADDER_LEVELS_INVALID.String()}
	}
	low, high := priceRange.GetPriceMinTicks(), priceRange.GetPriceMaxTicks()
	if low <= 0 || high <= low {
		return nil, &errors.ValidationError{Msg: "ladder range needs a positive minimum strictly below its maximum", Code: orderv1.ErrorCode_ERROR_CODE_TRIGGER_PRICE_INVALID.String()}
	}
	tick := pair.TickSizeTicks
	if tick <= 0 {
		return nil, &errors.ValidationError{Msg: fmt.Sprintf("%s has no tick size to place the ladder range on", pair.Symbol)}
	}
	if low%tick != 0 {
		return nil, offTick(fmt.Sprintf("ladder range minimum %d is not a multiple of the %s tick size %d", low, pair.Symbol, tick), "trigger.ladder.range.price_min_ticks")
	}
	if high%tick != 0 {
		return nil, offTick(fmt.Sprintf("ladder range maximum %d is not a multiple of the %s tick size %d", high, pair.Symbol, tick), "trigger.ladder.range.price_max_ticks")
	}
	span := (high - low) / tick
	if span < int64(levels-1) {
		return nil, &errors.ValidationError{Msg: fmt.Sprintf("ladder range holds %d ticks, fewer than the %d its %d levels need", span, levels-1, levels), Code: orderv1.ErrorCode_ERROR_CODE_LADDER_RANGE_TOO_NARROW.String()}
	}
	prices := make([]int64, levels)
	bigSpan, bigTick, bigLow := big.NewInt(span), big.NewInt(tick), big.NewInt(low)
	gaps := big.NewInt(int64(levels - 1))
	for i := range prices {
		offset := new(big.Int).Mul(big.NewInt(int64(i)), bigSpan)
		offset.Quo(offset, gaps)
		offset.Mul(offset, bigTick)
		prices[i] = offset.Add(offset, bigLow).Int64()
	}
	return prices, nil
}

// offTick refuses a ladder price off the pair's tick as the create's answer
// does: ERROR_CODE_PRICE_TICK_SIZE naming the price's field path.
func offTick(msg, path string) error {
	return fieldRefusal(orderv1.ErrorCode_ERROR_CODE_PRICE_TICK_SIZE, msg, path, "tick_size")
}

// ladderPreviewWeights returns a ladder's integer weights, lowest price
// first, exactly proportional to its distribution's.
func ladderPreviewWeights(ladder *triggersv1.LadderTrigger, levels int) ([]*big.Int, error) {
	weights := make([]*big.Int, levels)
	switch ladder.GetSizeDistribution() {
	case triggersv1.LadderDistribution_EVEN:
		for i := range weights {
			weights[i] = big.NewInt(1)
		}
	case triggersv1.LadderDistribution_LINEAR_INCREASING:
		for i := range weights {
			weights[i] = big.NewInt(int64(i + 1))
		}
	case triggersv1.LadderDistribution_LINEAR_DECREASING:
		for i := range weights {
			weights[i] = big.NewInt(int64(levels - i))
		}
	case triggersv1.LadderDistribution_EXPONENTIAL:
		if ladder.RatioBps == nil {
			return nil, &errors.ValidationError{Msg: "an exponential ladder needs its ratio_bps"}
		}
		ratio := ladder.GetRatioBps()
		if ratio < LadderRatioBpsMin || ratio > LadderRatioBpsMax || ratio == LadderRatioBpsEven {
			return nil, &errors.ValidationError{Msg: fmt.Sprintf("ladder ratio_bps %d is outside %d..%d or is %d", ratio, LadderRatioBpsMin, LadderRatioBpsMax, LadderRatioBpsEven)}
		}
		// Weight i is (ratio / 10000)^i. Times 10000^(levels - 1) each
		// is the integer ratio^i * 10000^(levels - 1 - i).
		bigRatio, base := big.NewInt(int64(ratio)), big.NewInt(LadderRatioBpsEven)
		for i := range weights {
			weight := new(big.Int).Exp(bigRatio, big.NewInt(int64(i)), nil)
			weights[i] = weight.Mul(weight, new(big.Int).Exp(base, big.NewInt(int64(levels-1-i)), nil))
		}
	case triggersv1.LadderDistribution_CUSTOM:
		if err := checkLadderWeights(ladder.GetWeightsBps(), levels); err != nil {
			return nil, err
		}
		for i, weight := range ladder.GetWeightsBps() {
			weights[i] = big.NewInt(int64(weight))
		}
	default:
		return nil, &errors.ValidationError{Msg: fmt.Sprintf("ladder size distribution %s is not one this SDK can preview", ladder.GetSizeDistribution())}
	}
	return weights, nil
}

// splitLadderLots splits lots by weight: each level gets the floor of its
// share, then the lots left go one each to the largest remainders, the
// higher price (the later level) first on ties.
func splitLadderLots(lots int64, weights []*big.Int) []int64 {
	total := new(big.Int)
	for _, weight := range weights {
		total.Add(total, weight)
	}
	out := make([]int64, len(weights))
	remainders := make([]*big.Int, len(weights))
	left := lots
	bigLots := big.NewInt(lots)
	for i, weight := range weights {
		share, remainder := new(big.Int).QuoRem(new(big.Int).Mul(bigLots, weight), total, new(big.Int))
		out[i] = share.Int64()
		remainders[i] = remainder
		left -= out[i]
	}
	order := make([]int, len(weights))
	for i := range order {
		order[i] = i
	}
	slices.SortStableFunc(order, func(a, b int) int {
		if c := remainders[b].Cmp(remainders[a]); c != 0 {
			return c
		}
		return b - a
	})
	for _, i := range order[:left] {
		out[i]++
	}
	return out
}

// belowMinNotional reports a level whose quote value, its quantity times its
// price, is below the pair's minimum notional.
func belowMinNotional(level LadderLevelPreview, pair models.PairConstraints) bool {
	minimum, ok := new(big.Rat).SetString(pair.MinNotionalQuote)
	if !ok {
		return false
	}
	scale := new(big.Int).Exp(big.NewInt(10), big.NewInt(int64(pair.BaseQuantityScale+models.PriceTickScale)), nil)
	notional := new(big.Rat).SetFrac(new(big.Int).Mul(big.NewInt(level.QtyScaled), big.NewInt(level.PriceTicks)), scale)
	return notional.Cmp(minimum) < 0
}
