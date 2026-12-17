package codecs

import (
	"fmt"
	"slices"
	"strings"

	"github.com/Fabric-Labs/polyester-sdk-go/errors"
	orderv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/orders/v1"
	triggersv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/triggers/v1"
	"github.com/Fabric-Labs/polyester-sdk-go/models"
)

// ladderDistributions are the size distribution labels a ladder takes, each
// naming one LadderDistribution of the contract.
var ladderDistributions = map[string]triggersv1.LadderDistribution{
	"even":              triggersv1.LadderDistribution_EVEN,
	"linear_increasing": triggersv1.LadderDistribution_LINEAR_INCREASING,
	"linear_decreasing": triggersv1.LadderDistribution_LINEAR_DECREASING,
	"exponential":       triggersv1.LadderDistribution_EXPONENTIAL,
	"custom":            triggersv1.LadderDistribution_CUSTOM,
}

const ladderDistributionChoices = "even, linear_increasing, linear_decreasing, exponential or custom"

// ladderPricesToProto sets a ladder's prices, a range or individual prices,
// and returns how many orders they place.
func ladderPricesToProto(ladder *triggersv1.LadderTrigger, opts CreateTriggerOptions, symbol string) (int, error) {
	hasMin := opts.LadderPriceMin != nil && opts.LadderPriceMin.IsSet()
	hasMax := opts.LadderPriceMax != nil && opts.LadderPriceMax.IsSet()
	hasRange := hasMin || hasMax || opts.LadderLevels != nil
	if opts.LadderPrices != nil {
		if hasRange {
			return 0, &errors.ValidationError{Msg: "ladder_prices does not combine with ladder_price_min, ladder_price_max or ladder_levels: choose a range or individual prices", Code: orderv1.ErrorCode_ERROR_CODE_TRIGGER_PRICE_INVALID.String()}
		}
		return ladderCustomPricesToProto(ladder, opts.LadderPrices, symbol)
	}
	if !hasRange {
		return 0, &errors.ValidationError{Msg: "a ladder requires ladder_price_min, ladder_price_max and ladder_levels, or ladder_prices", Code: orderv1.ErrorCode_ERROR_CODE_TRIGGER_PRICE_INVALID.String()}
	}
	priceRange := &triggersv1.LadderRange{}
	var minErr, maxErr error
	if hasMin {
		priceRange.PriceMinTicks, minErr = positivePriceTicks(*opts.LadderPriceMin, "ladder_price_min", symbol)
		minErr = tooPreciseAt(minErr, "trigger.ladder.range.price_min_ticks")
	}
	if hasMax {
		priceRange.PriceMaxTicks, maxErr = positivePriceTicks(*opts.LadderPriceMax, "ladder_price_max", symbol)
		maxErr = tooPreciseAt(maxErr, "trigger.ladder.range.price_max_ticks")
	}
	// The contract's ladder_range.bounds rule, the range's own, comes
	// before its fields.
	if hasMin && hasMax && minErr == nil && maxErr == nil && priceRange.PriceMinTicks >= priceRange.PriceMaxTicks {
		return 0, &errors.ValidationError{Msg: "ladder_price_min must be strictly less than ladder_price_max", Code: orderv1.ErrorCode_ERROR_CODE_TRIGGER_PRICE_INVALID.String()}
	}
	// Fields 1 and 2, the bounds. Both are required: the contract's gt 0
	// rules refuse a bound left at 0.
	if minErr != nil {
		return 0, coded(minErr, orderv1.ErrorCode_ERROR_CODE_TRIGGER_PRICE_INVALID)
	}
	if maxErr != nil {
		return 0, coded(maxErr, orderv1.ErrorCode_ERROR_CODE_TRIGGER_PRICE_INVALID)
	}
	if !hasMin {
		return 0, &errors.ValidationError{Msg: "ladder_price_min is required for a ladder range", Code: orderv1.ErrorCode_ERROR_CODE_TRIGGER_PRICE_INVALID.String()}
	}
	if !hasMax {
		return 0, &errors.ValidationError{Msg: "ladder_price_max is required for a ladder range", Code: orderv1.ErrorCode_ERROR_CODE_TRIGGER_PRICE_INVALID.String()}
	}
	// Field 3, the number of orders.
	levels, err := requiredInRange(opts.LadderLevels, "ladder_levels", "ladder range", LadderLevelsMin, LadderLevelsMax)
	if err != nil {
		return 0, coded(err, orderv1.ErrorCode_ERROR_CODE_LADDER_LEVELS_INVALID)
	}
	priceRange.Levels = levels
	ladder.Prices = &triggersv1.LadderTrigger_Range{Range: priceRange}
	return int(levels), nil
}

// ladderCustomPricesToProto sets a ladder's individually chosen prices,
// which the contract takes strictly increasing and on tick.
func ladderCustomPricesToProto(ladder *triggersv1.LadderTrigger, prices []models.PriceInput, symbol string) (int, error) {
	if len(prices) < LadderPricesMin || len(prices) > LadderPricesMax {
		return 0, &errors.ValidationError{Msg: fmt.Sprintf("ladder_prices has %d prices, outside %d..%d", len(prices), LadderPricesMin, LadderPricesMax), Code: orderv1.ErrorCode_ERROR_CODE_LADDER_LEVELS_INVALID.String()}
	}
	ticks := make([]int64, len(prices))
	for i, price := range prices {
		name := fmt.Sprintf("ladder_prices[%d]", i)
		if !price.IsSet() {
			return 0, &errors.ValidationError{Msg: name + " is required", Code: orderv1.ErrorCode_ERROR_CODE_TRIGGER_PRICE_INVALID.String()}
		}
		value, err := positivePriceTicks(price, name, symbol)
		if err != nil {
			return 0, coded(tooPreciseAt(err, fmt.Sprintf("trigger.ladder.custom_prices.price_ticks[%d]", i)), orderv1.ErrorCode_ERROR_CODE_TRIGGER_PRICE_INVALID)
		}
		if i > 0 && value <= ticks[i-1] {
			return 0, &errors.ValidationError{Msg: "ladder_prices must increase strictly: " + name + " is not above the price before it", Code: orderv1.ErrorCode_ERROR_CODE_TRIGGER_PRICE_INVALID.String()}
		}
		ticks[i] = value
	}
	ladder.Prices = &triggersv1.LadderTrigger_CustomPrices{CustomPrices: &triggersv1.LadderPrices{PriceTicks: ticks}}
	return len(ticks), nil
}

// ladderSizesToProto sets a ladder's size distribution and the parameter
// only its distribution takes: an exponential ladder's ratio or a custom
// ladder's weights, one per price.
func ladderSizesToProto(ladder *triggersv1.LadderTrigger, opts CreateTriggerOptions, levels int) error {
	if opts.LadderDistribution == nil || *opts.LadderDistribution == "" {
		return &errors.ValidationError{Msg: "ladder_distribution is required for a ladder: " + ladderDistributionChoices}
	}
	label := strings.ReplaceAll(strings.ToLower(*opts.LadderDistribution), "-", "_")
	distribution, ok := ladderDistributions[label]
	if !ok {
		return &errors.ValidationError{Msg: fmt.Sprintf("ladder_distribution %q must be %s", *opts.LadderDistribution, ladderDistributionChoices)}
	}
	ladder.SizeDistribution = distribution
	switch {
	case distribution == triggersv1.LadderDistribution_EXPONENTIAL:
		if opts.LadderRatioBps == nil {
			return &errors.ValidationError{Msg: "ladder_ratio_bps is required for an exponential ladder"}
		}
		ratio := *opts.LadderRatioBps
		if ratio < LadderRatioBpsMin || ratio > LadderRatioBpsMax || ratio == LadderRatioBpsEven {
			return &errors.ValidationError{Msg: fmt.Sprintf("ladder_ratio_bps %d is outside %d..%d or is %d: use the even distribution for equal weights", ratio, LadderRatioBpsMin, LadderRatioBpsMax, LadderRatioBpsEven)}
		}
		ladder.RatioBps = &ratio
	case opts.LadderRatioBps != nil:
		return &errors.ValidationError{Msg: "ladder_ratio_bps applies only to an exponential ladder"}
	}
	switch {
	case distribution == triggersv1.LadderDistribution_CUSTOM:
		if err := checkLadderWeights(opts.LadderWeightsBps, levels); err != nil {
			return err
		}
		ladder.WeightsBps = slices.Clone(opts.LadderWeightsBps)
	case opts.LadderWeightsBps != nil:
		return &errors.ValidationError{Msg: "ladder_weights_bps applies only to a custom ladder"}
	}
	return nil
}

// checkLadderWeights checks a custom ladder's weights: one positive weight
// per price, totaling LadderWeightsBpsTotal.
func checkLadderWeights(weights []uint32, levels int) error {
	if len(weights) != levels {
		return &errors.ValidationError{Msg: fmt.Sprintf("ladder_weights_bps has %d weights for %d prices: a custom ladder takes one weight per price", len(weights), levels)}
	}
	var total uint64
	for i, weight := range weights {
		if weight == 0 || weight > LadderWeightsBpsTotal {
			return &errors.ValidationError{Msg: fmt.Sprintf("ladder_weights_bps[%d] is %d: each weight is 1 to %d basis points", i, weight, LadderWeightsBpsTotal)}
		}
		total += uint64(weight)
	}
	if total != LadderWeightsBpsTotal {
		return &errors.ValidationError{Msg: fmt.Sprintf("ladder_weights_bps totals %d: the weights total %d basis points (100 percent)", total, LadderWeightsBpsTotal)}
	}
	return nil
}
