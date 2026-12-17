package codecs

import (
	stderrors "errors"
	"slices"
	"strings"
	"testing"

	sdkerrors "github.com/Fabric-Labs/polyester-sdk-go/errors"
	orderv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/orders/v1"
	triggersv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/triggers/v1"
	"github.com/Fabric-Labs/polyester-sdk-go/models"
)

// previewPair is BTC-USDT-like: base scale 8, a 0.01 USDT tick, a 0.001 BTC
// step, no minimum quantity and no minimum notional unless a test sets one.
func previewPair() models.PairConstraints {
	return models.PairConstraints{Symbol: "BTC-USDT", SymbolID: 1, BaseQuantityScale: 8, TickSizeTicks: 10_000_000, StepSizeScaled: 100_000}
}

func usdt(units int64) int64 { return units * 1_000_000_000 }

func rangeLadder(low, high int64, levels int32, distribution triggersv1.LadderDistribution) *triggersv1.LadderTrigger {
	return &triggersv1.LadderTrigger{
		Side:             orderv1.Side_BUY,
		Prices:           &triggersv1.LadderTrigger_Range{Range: &triggersv1.LadderRange{PriceMinTicks: low, PriceMaxTicks: high, Levels: levels}},
		SizeDistribution: distribution,
	}
}

func previewLots(t *testing.T, pair models.PairConstraints, qtyScaled int64, ladder *triggersv1.LadderTrigger) []int64 {
	t.Helper()
	levels, err := PreviewLadder(pair, qtyScaled, ladder)
	if err != nil {
		t.Fatal(err)
	}
	lots := make([]int64, len(levels))
	var total int64
	for i, level := range levels {
		lots[i] = level.QtyScaled / pair.StepSizeScaled
		total += level.QtyScaled
	}
	if total != qtyScaled {
		t.Fatalf("levels total %d, want %d", total, qtyScaled)
	}
	return lots
}

// The change note's example: 0.11 BTC over 59,000 to 61,000 USDT in three
// levels with weights 1, 2 and 4. Floors 15, 31 and 62 leave two lots, which
// go to the largest remainders, 6/7 then 5/7.
func TestPreviewLadderExponentialLargestRemainders(t *testing.T) {
	ladder := rangeLadder(usdt(59_000), usdt(61_000), 3, triggersv1.LadderDistribution_EXPONENTIAL)
	ratio := uint32(20_000)
	ladder.RatioBps = &ratio
	levels, err := PreviewLadder(previewPair(), 11_000_000, ladder)
	if err != nil {
		t.Fatal(err)
	}
	want := []LadderLevelPreview{{usdt(59_000), 1_600_000}, {usdt(60_000), 3_100_000}, {usdt(61_000), 6_300_000}}
	if !slices.Equal(levels, want) {
		t.Fatalf("levels %+v, want %+v", levels, want)
	}
}

// Equal remainders give the leftover lots to the higher prices first.
func TestPreviewLadderTiesGoToHigherPrices(t *testing.T) {
	for _, tc := range []struct {
		name         string
		distribution triggersv1.LadderDistribution
		lots         int64
		want         []int64
	}{
		{"even", triggersv1.LadderDistribution_EVEN, 10, []int64{3, 3, 4}},
		{"even two left", triggersv1.LadderDistribution_EVEN, 11, []int64{3, 4, 4}},
		// Weights 1, 2, 3: floors 1, 3, 5 with remainders 4/6, 2/6 and 0.
		{"linear increasing", triggersv1.LadderDistribution_LINEAR_INCREASING, 10, []int64{2, 3, 5}},
		// Weights 1, 2, 3 over 11 lots: floors 1, 3, 5 with remainders
		// 5/6, 4/6 and 3/6.
		{"linear increasing two left", triggersv1.LadderDistribution_LINEAR_INCREASING, 11, []int64{2, 4, 5}},
		// Weights 3, 2, 1: floors 5, 3, 1 with remainders 0, 2/6 and 4/6.
		{"linear decreasing", triggersv1.LadderDistribution_LINEAR_DECREASING, 10, []int64{5, 3, 2}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := previewLots(t, previewPair(), tc.lots*previewPair().StepSizeScaled, rangeLadder(usdt(100), usdt(102), 3, tc.distribution))
			if !slices.Equal(got, tc.want) {
				t.Fatalf("lots %v, want %v", got, tc.want)
			}
		})
	}
}

// Level i of a range is floor(i * span / (levels - 1)) ticks above the
// minimum.
func TestPreviewLadderRangeFloorsOffsets(t *testing.T) {
	pair := previewPair()
	tick := pair.TickSizeTicks
	levels, err := PreviewLadder(pair, 4*pair.StepSizeScaled, rangeLadder(100*tick, 110*tick, 4, triggersv1.LadderDistribution_EVEN))
	if err != nil {
		t.Fatal(err)
	}
	var prices []int64
	for _, level := range levels {
		prices = append(prices, level.PriceTicks/tick)
	}
	if want := []int64{100, 103, 106, 110}; !slices.Equal(prices, want) {
		t.Fatalf("prices %v, want %v", prices, want)
	}
}

// Custom weights apply to individually chosen prices, lowest first.
func TestPreviewLadderCustomWeights(t *testing.T) {
	ladder := &triggersv1.LadderTrigger{
		Prices:           &triggersv1.LadderTrigger_CustomPrices{CustomPrices: &triggersv1.LadderPrices{PriceTicks: []int64{usdt(59_000), usdt(59_900), usdt(62_000)}}},
		SizeDistribution: triggersv1.LadderDistribution_CUSTOM,
		WeightsBps:       []uint32{5000, 3000, 2000},
	}
	// 11 lots: floors 5, 3 and 2 with remainders 0.5, 0.3 and 0.2.
	if got := previewLots(t, previewPair(), 1_100_000, ladder); !slices.Equal(got, []int64{6, 3, 2}) {
		t.Fatalf("lots %v", got)
	}
}

// An exponential ladder of 100 levels at the largest ratio is split exactly:
// its weights reach 10^99 times the first, far past any float. The lowest
// levels get no lot, so the preview refuses it at level 0 and still returns
// the split.
func TestPreviewLadderExponentialIsExact(t *testing.T) {
	pair := previewPair()
	ladder := rangeLadder(usdt(1), usdt(2), 100, triggersv1.LadderDistribution_EXPONENTIAL)
	ratio := LadderRatioBpsMax
	ladder.RatioBps = &ratio
	levels, err := PreviewLadder(pair, 1_000_000*pair.StepSizeScaled, ladder)
	validation := wantCode(t, err, orderv1.ErrorCode_ERROR_CODE_LADDER_LEVEL_REJECTED)
	if index := validation.LadderLevelCause.LevelIndex; index == nil || *index != 0 {
		t.Fatalf("cause %+v", validation.LadderLevelCause)
	}
	lots := make([]int64, len(levels))
	var total int64
	for i, level := range levels {
		lots[i] = level.QtyScaled / pair.StepSizeScaled
		total += lots[i]
	}
	// Shares just above 900,000, 90,000, 9,000, 900, 90 and 9 lots floor to
	// those, and the one lot left goes to level 93, whose share is 0.9.
	if total != 1_000_000 || !slices.Equal(lots[92:], []int64{0, 1, 9, 90, 900, 9_000, 90_000, 900_000}) {
		t.Fatalf("total %d, top lots %v", total, lots[92:])
	}
}

func wantCode(t *testing.T, err error, code orderv1.ErrorCode) *sdkerrors.ValidationError {
	t.Helper()
	var validation *sdkerrors.ValidationError
	if !stderrors.As(err, &validation) || validation.Code != code.String() {
		t.Fatalf("want %s ValidationError, got %v", code, err)
	}
	return validation
}

func TestPreviewLadderRefusals(t *testing.T) {
	pair := previewPair()
	even := rangeLadder(usdt(100), usdt(102), 3, triggersv1.LadderDistribution_EVEN)
	t.Run("off step total", func(t *testing.T) {
		_, err := PreviewLadder(pair, 3*pair.StepSizeScaled+1, even)
		wantCode(t, err, orderv1.ErrorCode_ERROR_CODE_QTY_STEP_SIZE)
	})
	t.Run("bound off tick", func(t *testing.T) {
		_, err := PreviewLadder(pair, 3*pair.StepSizeScaled, rangeLadder(usdt(100)+1, usdt(102), 3, triggersv1.LadderDistribution_EVEN))
		wantCode(t, err, orderv1.ErrorCode_ERROR_CODE_PRICE_TICK_SIZE)
	})
	t.Run("range too narrow", func(t *testing.T) {
		_, err := PreviewLadder(pair, 5*pair.StepSizeScaled, rangeLadder(100*pair.TickSizeTicks, 103*pair.TickSizeTicks, 5, triggersv1.LadderDistribution_EVEN))
		wantCode(t, err, orderv1.ErrorCode_ERROR_CODE_LADDER_RANGE_TOO_NARROW)
	})
	levelCause := func(t *testing.T, err error, cause orderv1.ErrorCode, index uint32) {
		t.Helper()
		validation := wantCode(t, err, orderv1.ErrorCode_ERROR_CODE_LADDER_LEVEL_REJECTED)
		got := validation.LadderLevelCause
		if got.CauseCode != cause.String() || got.LevelIndex == nil || *got.LevelIndex != index {
			t.Fatalf("cause %+v, want %s at level %d", got, cause, index)
		}
	}
	t.Run("zero allocation", func(t *testing.T) {
		// Two lots over three levels: the two higher prices get one each.
		_, err := PreviewLadder(pair, 2*pair.StepSizeScaled, even)
		levelCause(t, err, orderv1.ErrorCode_ERROR_CODE_MIN_QTY, 0)
	})
	t.Run("below minimum quantity", func(t *testing.T) {
		withMin := pair
		withMin.MinQtyScaled = 4 * pair.StepSizeScaled
		// 10 lots split 3, 3, 4.
		_, err := PreviewLadder(withMin, 10*pair.StepSizeScaled, even)
		levelCause(t, err, orderv1.ErrorCode_ERROR_CODE_MIN_QTY, 0)
	})
	t.Run("below minimum notional", func(t *testing.T) {
		withMin := pair
		withMin.MinNotionalQuote, withMin.MinNotionalComputable = "0.4", true
		// 0.003 BTC at 100, 101 and 102 USDT is 0.3, 0.303 and 0.306
		// USDT, then 0.004 BTC at 102 is 0.408 USDT.
		levels, err := PreviewLadder(withMin, 10*pair.StepSizeScaled, even)
		levelCause(t, err, orderv1.ErrorCode_ERROR_CODE_MIN_NOTIONAL, 0)
		if len(levels) != 3 {
			t.Fatalf("a refused preview still returns its levels, got %+v", levels)
		}
		withMin.MinNotionalQuote = "0.3"
		if _, err := PreviewLadder(withMin, 10*pair.StepSizeScaled, even); err != nil {
			t.Fatalf("a level at the minimum notional is kept: %v", err)
		}
	})
}

func ladderCreate(opts CreateTriggerOptions) (*triggersv1.LadderTrigger, error) {
	req, err := CreateTriggerToProto(1, "BTC-USDT", "ladder", nil, "buy", models.QtyFromDecimal("0.011"), "", nil, "", "", nil, nil, true, 8, opts)
	if err != nil {
		return nil, err
	}
	return req.GetTrigger().GetLadder(), nil
}

func TestCreateLadderSendsEachDistribution(t *testing.T) {
	low, high := models.PriceFromDecimal("59000"), models.PriceFromDecimal("61000")
	base := func() CreateTriggerOptions {
		return CreateTriggerOptions{LadderPriceMin: &low, LadderPriceMax: &high, LadderLevels: new(int32(3))}
	}
	for label, want := range map[string]triggersv1.LadderDistribution{
		"even": triggersv1.LadderDistribution_EVEN, "linear_increasing": triggersv1.LadderDistribution_LINEAR_INCREASING,
		"LINEAR-DECREASING": triggersv1.LadderDistribution_LINEAR_DECREASING,
	} {
		opts := base()
		opts.LadderDistribution = new(label)
		ladder, err := ladderCreate(opts)
		if err != nil {
			t.Fatalf("%s: %v", label, err)
		}
		if ladder.GetSizeDistribution() != want || ladder.RatioBps != nil || ladder.GetWeightsBps() != nil || !ladder.GetPostOnly() || ladder.GetSide() != orderv1.Side_BUY {
			t.Fatalf("%s: sent %v", label, ladder)
		}
		if r := ladder.GetRange(); r.GetPriceMinTicks() != usdt(59_000) || r.GetPriceMaxTicks() != usdt(61_000) || r.GetLevels() != 3 {
			t.Fatalf("%s: range %v", label, r)
		}
	}
	opts := base()
	opts.LadderDistribution, opts.LadderRatioBps = new("exponential"), new(uint32(20_000))
	ladder, err := ladderCreate(opts)
	if err != nil || ladder.GetSizeDistribution() != triggersv1.LadderDistribution_EXPONENTIAL || ladder.GetRatioBps() != 20_000 {
		t.Fatalf("exponential: %v %v", ladder, err)
	}
	opts = base()
	opts.LadderDistribution, opts.LadderWeightsBps = new("custom"), []uint32{5000, 3000, 2000}
	ladder, err = ladderCreate(opts)
	if err != nil || ladder.GetSizeDistribution() != triggersv1.LadderDistribution_CUSTOM || !slices.Equal(ladder.GetWeightsBps(), []uint32{5000, 3000, 2000}) {
		t.Fatalf("custom: %v %v", ladder, err)
	}
}

func TestCreateLadderSendsCustomPrices(t *testing.T) {
	ladder, err := ladderCreate(CreateTriggerOptions{
		LadderPrices:       []models.PriceInput{models.PriceFromDecimal("59000"), models.PriceFromDecimal("59900"), models.PriceFromDecimal("62000")},
		LadderDistribution: new("custom"),
		LadderWeightsBps:   []uint32{5000, 3000, 2000},
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := ladder.GetCustomPrices().GetPriceTicks(); !slices.Equal(got, []int64{usdt(59_000), usdt(59_900), usdt(62_000)}) || ladder.GetRange() != nil {
		t.Fatalf("sent %v", ladder)
	}
}

func TestCreateLadderRefusesBeforeSending(t *testing.T) {
	low, high := models.PriceFromDecimal("59000"), models.PriceFromDecimal("61000")
	prices := []models.PriceInput{models.PriceFromDecimal("59000"), models.PriceFromDecimal("60000")}
	ranged := func(set func(*CreateTriggerOptions)) CreateTriggerOptions {
		opts := CreateTriggerOptions{LadderPriceMin: &low, LadderPriceMax: &high, LadderLevels: new(int32(2)), LadderDistribution: new("even")}
		set(&opts)
		return opts
	}
	for _, tc := range []struct {
		name, msg string
		opts      CreateTriggerOptions
	}{
		{"range and prices", "ladder_prices", ranged(func(o *CreateTriggerOptions) { o.LadderPrices = prices })},
		{"neither range nor prices", "ladder_price_min", CreateTriggerOptions{LadderDistribution: new("even")}},
		{"prices not increasing", "increase strictly", CreateTriggerOptions{LadderPrices: []models.PriceInput{prices[1], prices[0]}, LadderDistribution: new("even")}},
		{"one price", "ladder_prices", CreateTriggerOptions{LadderPrices: prices[:1], LadderDistribution: new("even")}},
		{"no distribution", "ladder_distribution", ranged(func(o *CreateTriggerOptions) { o.LadderDistribution = nil })},
		{"old linear label", "ladder_distribution", ranged(func(o *CreateTriggerOptions) { o.LadderDistribution = new("linear") })},
		{"old geometric label", "ladder_distribution", ranged(func(o *CreateTriggerOptions) { o.LadderDistribution = new("geometric") })},
		{"exponential without ratio", "ladder_ratio_bps", ranged(func(o *CreateTriggerOptions) { o.LadderDistribution = new("exponential") })},
		{"exponential ratio 10000", "ladder_ratio_bps", ranged(func(o *CreateTriggerOptions) {
			o.LadderDistribution, o.LadderRatioBps = new("exponential"), new(uint32(10_000))
		})},
		{"exponential ratio below range", "ladder_ratio_bps", ranged(func(o *CreateTriggerOptions) {
			o.LadderDistribution, o.LadderRatioBps = new("exponential"), new(uint32(999))
		})},
		{"ratio on even", "ladder_ratio_bps", ranged(func(o *CreateTriggerOptions) { o.LadderRatioBps = new(uint32(20_000)) })},
		{"weights on even", "ladder_weights_bps", ranged(func(o *CreateTriggerOptions) { o.LadderWeightsBps = []uint32{5000, 5000} })},
		{"custom without weights", "ladder_weights_bps", ranged(func(o *CreateTriggerOptions) { o.LadderDistribution = new("custom") })},
		{"custom weight count", "ladder_weights_bps", ranged(func(o *CreateTriggerOptions) {
			o.LadderDistribution, o.LadderWeightsBps = new("custom"), []uint32{10_000}
		})},
		{"custom zero weight", "ladder_weights_bps", ranged(func(o *CreateTriggerOptions) {
			o.LadderDistribution, o.LadderWeightsBps = new("custom"), []uint32{0, 10_000}
		})},
		{"custom total", "ladder_weights_bps", ranged(func(o *CreateTriggerOptions) {
			o.LadderDistribution, o.LadderWeightsBps = new("custom"), []uint32{5000, 4999}
		})},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := ladderCreate(tc.opts)
			var validation *sdkerrors.ValidationError
			if !stderrors.As(err, &validation) || !strings.Contains(validation.Msg, tc.msg) {
				t.Fatalf("want ValidationError naming %s, got %v", tc.msg, err)
			}
		})
	}
}
