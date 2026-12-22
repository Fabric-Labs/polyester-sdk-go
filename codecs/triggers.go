package codecs

import (
	"crypto/rand"
	"encoding/hex"
	stderrors "errors"
	"fmt"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/Fabric-Labs/polyester-sdk-go/errors"
	orderv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/orders/v1"
	triggersv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/triggers/v1"
	"github.com/Fabric-Labs/polyester-sdk-go/internal/localrefusal"
	"github.com/Fabric-Labs/polyester-sdk-go/internal/ordercode"
	"github.com/Fabric-Labs/polyester-sdk-go/internal/protorule"
	"github.com/Fabric-Labs/polyester-sdk-go/internal/refusalfault"
	"github.com/Fabric-Labs/polyester-sdk-go/models"
	"google.golang.org/protobuf/proto"
)

var triggerTypeToProto = map[string]triggersv1.TriggerType{
	"stop_loss":     triggersv1.TriggerType_STOP_LOSS,
	"take_profit":   triggersv1.TriggerType_TAKE_PROFIT,
	"trailing_stop": triggersv1.TriggerType_TRAILING_STOP,
	"twap":          triggersv1.TriggerType_TWAP,
	"ladder":        triggersv1.TriggerType_LADDER,
	"pov":           triggersv1.TriggerType_POV,
}

var triggerFeeAssetToProto = map[string]orderv1.FeeAsset{
	"quote":    orderv1.FeeAsset_QUOTE,
	"base":     orderv1.FeeAsset_BASE,
	"received": orderv1.FeeAsset_BASE, // legacy synonym for a received base fee
}

var selfTradePreventionModeToProto = map[string]orderv1.SelfTradePreventionMode{
	"expire_taker": orderv1.SelfTradePreventionMode_EXPIRE_TAKER,
	"expire_maker": orderv1.SelfTradePreventionMode_EXPIRE_MAKER,
	"expire_both":  orderv1.SelfTradePreventionMode_EXPIRE_BOTH,
	"decrement":    orderv1.SelfTradePreventionMode_DECREMENT,
}

// CreateTriggerOptions carries optional create-trigger fields beyond the core order params.
type CreateTriggerOptions struct {
	FeeAsset                *string
	SelfTradePreventionMode *string
	// TrailingDistanceTicks is the trailing distance as a price delta in
	// 1e-9 quote-unit ticks, the scale of every price tick: on BTC-USDT,
	// 50 USDT is 50_000_000_000 and 0.5 USDT is 500_000_000. Convert a
	// decimal distance with ParsePriceTicks("50", "trailing distance").
	TrailingDistanceTicks *int64
	// TrailingDistanceBps is the trailing distance in basis points of the
	// price (1 bp = 0.01%): 1 to 9999 for a sell, whose trigger price 100%
	// away would be zero, and 1 to 10000 for a buy.
	TrailingDistanceBps *int32
	ActivationPrice     *models.PriceInput
	// MaxSlippageTicks and MaxSlippageBps cap a market child's slippage
	// from the price that fires it; without either, the pair's default for
	// the child's side applies (models.SpotPair.DefaultMarketSlippageBpsBuy
	// or DefaultMarketSlippageBpsSell). A stop-loss or take-profit with a
	// market child whose cap leaves no positive protection price at its
	// trigger price, such as a sell's MaxSlippageTicks at or above it, is
	// refused at creation with ERROR_CODE_MAX_SLIPPAGE_INVALID.
	MaxSlippageTicks *int64
	MaxSlippageBps   *int32
	// TwapDurationMs (at least TwapDurationMsMin, 1000) and
	// TwapSliceIntervalMs (at least TwapSliceIntervalMsMin, 100, and no
	// longer than the duration) are required for a TWAP.
	TwapDurationMs      *int64
	TwapSliceIntervalMs *int64
	// TwapJitterEnabled starts each TWAP slice at a random time within its
	// own interval; slices still run in order, one per interval. Left out,
	// slices start on the interval.
	TwapJitterEnabled *bool
	// TwapSliceSizeVarianceBps varies each TWAP slice's size around the even
	// slice by up to this many basis points of it, in whole lots of the
	// pair's step size, keeping the total quantity:
	// TwapSliceSizeVarianceBpsMin to TwapSliceSizeVarianceBpsMax (0 to 2000).
	// Left out or 0, slices are even.
	TwapSliceSizeVarianceBps *int32
	// A ladder places 2 to 100 limit GTC orders on its side, from the lowest
	// price to the highest whatever the side. Choose its prices with exactly
	// one of a range (LadderPriceMin, LadderPriceMax and LadderLevels) or
	// LadderPrices.
	//
	// LadderPriceMin and LadderPriceMax bound a range: both positive and on
	// tick, the minimum strictly below the maximum. LadderLevels is its
	// number of orders, both endpoints included: LadderLevelsMin to
	// LadderLevelsMax (2 to 100). Level i is floor(i * span / (levels - 1))
	// ticks above the minimum, so the span must hold at least levels - 1
	// ticks.
	LadderPriceMin *models.PriceInput
	LadderPriceMax *models.PriceInput
	LadderLevels   *int32
	// LadderPrices are individually chosen prices, strictly increasing and
	// on tick: LadderPricesMin to LadderPricesMax (2 to 100) of them.
	LadderPrices []models.PriceInput
	// LadderDistribution is required for a ladder. It names how the
	// quantity is split across the prices, lowest price first: "even",
	// "linear_increasing" (weights 1 to N), "linear_decreasing" (N to 1),
	// "exponential" (each weight the previous one times LadderRatioBps /
	// 10000) or "custom" (LadderWeightsBps). PreviewLadder shows the
	// quantity each order gets.
	LadderDistribution *string
	// LadderRatioBps is required for an exponential ladder and taken by no
	// other: LadderRatioBpsMin to LadderRatioBpsMax (1000 to 100000), but
	// not 10000, for which "even" is the distribution.
	LadderRatioBps *uint32
	// LadderWeightsBps is required for a custom ladder and taken by no
	// other: one positive weight per price, lowest price first, totaling
	// LadderWeightsBpsTotal (10000 basis points, 100 percent).
	LadderWeightsBps []uint32
	// PovParticipationRateBps (PovParticipationRateBpsMin to
	// PovParticipationRateBpsMax, 100 to 5000) and PovDurationMs
	// (PovDurationMsMin to PovDurationMsMax, one minute to 24 hours) are
	// required for a POV, with its side and a positive limit price: the most a
	// buy pays and the least a sell takes. Its slices are IOC limit orders at
	// that price.
	PovParticipationRateBps *int32
	PovDurationMs           *int64
}

// TriggerTypeFromLabel parses a trigger type label (stop_loss, take_profit,
// trailing_stop, twap, ladder or pov; case and "-" for "_" are accepted) into
// its contract value.
func TriggerTypeFromLabel(label string) (triggersv1.TriggerType, error) {
	key := strings.ToLower(strings.ReplaceAll(strings.TrimSpace(label), "-", "_"))
	if value, ok := triggerTypeToProto[key]; ok {
		return value, nil
	}
	return triggersv1.TriggerType_TRIGGER_TYPE_UNSPECIFIED, refusal(orderv1.ErrorCode_ERROR_CODE_INVALID_TRIGGER_TYPE, fmt.Sprintf("trigger_type %q must be stop_loss, take_profit, trailing_stop, twap, ladder, or pov", label))
}

func CreateTriggerToProto(symbolID uint32, symbol, triggerType string, triggerPrice *models.PriceInput, side string, qty models.QtyInput, orderType string, limitPrice *models.PriceInput, triggerPriceSource, tif string, subAccountID *string, clientTriggerID *string, postOnly bool, quantityScale int, opts CreateTriggerOptions) (*triggersv1.CreateTriggerRequest, error) {
	sub, zero, err := writeSubaccount(subAccountID)
	if err != nil {
		return nil, err
	}
	// The API refuses a symbol ID of 0 with its schema, field 1 of the
	// trigger, before every other mistake but what it checks before the
	// trigger's fields: a TWAP's or POV's shape, which it checks first, an
	// unknown trigger type (no strategy, the trigger's oneof), and an option
	// or label no field carries.
	if symbolID == 0 {
		if err := createTriggerPrelude(triggerType, triggerPrice, side, orderType, limitPrice, triggerPriceSource, tif, postOnly, opts); err != nil {
			return nil, err
		}
		return nil, schemaError("triggers.create requires a resolved non-zero symbol_id", "trigger.symbol_id", "uint32.gt")
	}
	req, err := createTriggerToProto(symbolID, symbol, triggerType, triggerPrice, side, qty, orderType, limitPrice, triggerPriceSource, tif, clientTriggerID, postOnly, quantityScale, opts)
	// Its handler checks the sub-account after the schema.
	if err := subaccountInPlace(err, zero); err != nil {
		return nil, err
	}
	req.SubaccountId = sub
	return req, nil
}

// triggerLabels are a trigger create's labels, each read as the API's schema
// checks the field it sends: a label that names no value of the contract's
// enum is refused with its own code, at that field's place.
type triggerLabels struct {
	side    orderv1.Side
	sideErr error
	fee     orderv1.FeeAsset
	feeErr  error
	stp     orderv1.SelfTradePreventionMode
	stpErr  error
	// orderTypeErr refuses an order type that is neither limit nor market;
	// childTIFErr a stop's or take-profit's time in force its child cannot
	// take.
	orderTypeErr, childTIFErr error
	source                    orderv1.TriggerPriceSource
	sourceErr                 error
}

// readTriggerLabels reads a trigger create's labels: none needs the pair.
// kind is the trigger type, whose strategy carries the side.
func readTriggerLabels(kind, side, orderType, triggerPriceSource, tif string, opts CreateTriggerOptions) triggerLabels {
	var labels triggerLabels
	var ok bool
	if labels.side, ok = orderSideToProto[strings.ToLower(side)]; !ok {
		// The strategy's side: required, and one the contract defines.
		rule := "enum.defined_only"
		if side == "" {
			rule = "required"
		}
		labels.sideErr = fieldRefusal(orderv1.ErrorCode_ERROR_CODE_INVALID_SIDE, "side must be buy or sell", "trigger."+kind+".side", rule)
	}
	if opts.FeeAsset != nil {
		if labels.fee, ok = triggerFeeAssetToProto[strings.ToLower(*opts.FeeAsset)]; !ok {
			labels.feeErr = fieldRefusal(orderv1.ErrorCode_ERROR_CODE_FEE_ASSET_INVALID, "fee_asset must be quote or base", "trigger.fee_asset", "enum.defined_only")
		}
	}
	if opts.SelfTradePreventionMode != nil {
		if labels.stp, ok = selfTradePreventionModeToProto[strings.ToLower(*opts.SelfTradePreventionMode)]; !ok {
			labels.stpErr = fieldRefusal(orderv1.ErrorCode_ERROR_CODE_INVALID_STP_MODE, "self_trade_prevention_mode must be expire_taker, expire_maker, expire_both, or decrement", "trigger.self_trade_prevention_mode", "enum.defined_only")
		}
	}
	orderType, tif = strings.ToLower(orderType), strings.ToLower(tif)
	if orderType != "" && orderType != "market" && orderType != "limit" {
		labels.orderTypeErr = refusal(orderv1.ErrorCode_ERROR_CODE_INVALID_ORDER_TYPE, "order_type must be limit or market")
	}
	// A market child executes IOC: another time in force is refused, never
	// sent as IOC.
	switch {
	case tif != "" && tif != "gtc" && tif != "ioc" && tif != "fok":
		labels.childTIFErr = refusal(orderv1.ErrorCode_ERROR_CODE_INVALID_TIME_IN_FORCE, "tif must be gtc, ioc or fok")
	case orderType == "market" && tif != "" && tif != "ioc":
		labels.childTIFErr = refusal(orderv1.ErrorCode_ERROR_CODE_INVALID_TIME_IN_FORCE, "tif="+tif+" applies only to limit children; a market child or trailing_stop executes IOC")
	}
	labels.source, labels.sourceErr = triggerPriceSourceToProto(triggerPriceSource, "trigger_price_source")
	return labels
}

// firstError is the first of errs that is not nil.
func firstError(errs ...error) error {
	for _, err := range errs {
		if err != nil {
			return err
		}
	}
	return nil
}

// createTriggerShape is the refusal of the shape the API checks of a TWAP
// and a POV before their schema, nil when it holds: a TWAP's duration, then
// its slice interval, then its slice size variance; a POV's side, fee asset
// and STP mode.
func createTriggerShape(kind, side string, opts CreateTriggerOptions) error {
	switch kind {
	case "twap":
		duration, err := requiredInRange(opts.TwapDurationMs, "twap_duration_ms", "twap", TwapDurationMsMin, TwapDurationMsMax)
		if err != nil {
			return codedField(err, orderv1.ErrorCode_ERROR_CODE_TWAP_DURATION_INVALID, "trigger.twap.duration_ms", "range")
		}
		interval, err := requiredInRange(opts.TwapSliceIntervalMs, "twap_slice_interval_ms", "twap", TwapSliceIntervalMsMin, TwapSliceIntervalMsMax)
		if err != nil {
			return codedField(err, orderv1.ErrorCode_ERROR_CODE_TWAP_INTERVAL_INVALID, "trigger.twap.slice_interval_ms", "range")
		}
		// The contract's twap_trigger.window rule.
		if interval > duration {
			return fieldRefusal(orderv1.ErrorCode_ERROR_CODE_TWAP_INTERVAL_INVALID, "twap_slice_interval_ms must not exceed twap_duration_ms", "trigger.twap.slice_interval_ms", "range")
		}
		if v := opts.TwapSliceSizeVarianceBps; v != nil && (*v < TwapSliceSizeVarianceBpsMin || *v > TwapSliceSizeVarianceBpsMax) {
			return &errors.ValidationError{Msg: fmt.Sprintf("twap_slice_size_variance_bps %d is outside %d..%d", *v, TwapSliceSizeVarianceBpsMin, TwapSliceSizeVarianceBpsMax), Code: orderv1.ErrorCode_ERROR_CODE_TWAP_SIZE_VARIANCE_INVALID.String()}
		}
	case "pov":
		labels := readTriggerLabels(kind, side, "", "", "", opts)
		if labels.sideErr != nil {
			return labels.sideErr
		}
		if labels.feeErr != nil {
			return labels.feeErr
		}
		if labels.fee == orderv1.FeeAsset_BASE && labels.side == orderv1.Side_SELL {
			return feeAssetNotAllowed("fee_asset=base is only valid for buy triggers; a sell pays its fee in quote")
		}
		return labels.stpErr
	}
	return nil
}

// CreateTriggerRefusalBeforeLookup is the refusal of a trigger create that
// the API answers before it authorizes the sub-account and looks up the
// pair, or nil: CreateTriggerToProto's refusal of each mistake that needs no
// pair, in the API's order. These are everything but the quantity's scale:
// the trigger type, the options its strategy takes, a TWAP's or POV's shape,
// then the trigger's fields in order, each label at its field (a quantity
// that is not positive, malformed or finer than any scale, the client
// trigger ID, a stop's trigger price, a trailing stop's distance and cap
// among them). A mistake only the API's
// handler refuses is not one: the API refuses it after the pair lookup.
// Triggers.Create answers it before a sub-account of 0 and a symbol the
// catalog does not list; the arguments are CreateTriggerToProto's, without
// the pair, the sub-account and the scale.
func CreateTriggerRefusalBeforeLookup(symbol, triggerType string, triggerPrice *models.PriceInput, side string, qty models.QtyInput, orderType string, limitPrice *models.PriceInput, triggerPriceSource, tif string, clientTriggerID *string, postOnly bool, opts CreateTriggerOptions) error {
	var held handlerHold
	_, err := encodeCreateTrigger(0, symbol, triggerType, triggerPrice, side, qty, orderType, limitPrice, triggerPriceSource, tif, clientTriggerID, postOnly, 0, true, opts, &held)
	return err
}

// createTriggerPrelude is the refusal of what the API checks before a
// trigger's fields, or nil: its trigger type (the strategy, the trigger's
// oneof), the options its strategy takes, then a TWAP's or POV's shape.
func createTriggerPrelude(triggerType string, triggerPrice *models.PriceInput, side, orderType string, limitPrice *models.PriceInput, triggerPriceSource, tif string, postOnly bool, opts CreateTriggerOptions) error {
	kind := strings.ToLower(strings.ReplaceAll(triggerType, "-", "_"))
	if _, ok := triggerTypeToProto[kind]; !ok {
		return triggerTypeRefusal()
	}
	if err := validateTriggerOptionApplicability(kind, triggerPrice, side, orderType, limitPrice, triggerPriceSource, tif, postOnly, opts); err != nil {
		return err
	}
	return createTriggerShape(kind, side, opts)
}

// finestQtyScale is the finest scale a pair's quantity takes, 18 decimal
// places: a decimal finer than it is finer than any pair's scale.
const finestQtyScale = 18

// triggerQtyScaled is a trigger's or an OCO's quantity at quantityScale, as
// orderQtyScaled resolves it. With pairFree, no pair is resolved: only what
// needs no scale is refused, as orderQtyScaled refuses it. That is a decimal
// the strict parse refuses, one finer than finestQtyScale
// (ERROR_CODE_QTY_STEP_SIZE), and a quantity that is not positive. A decimal
// finer than the pair's scale, or out of its range, waits for the pair.
func triggerQtyScaled(qty models.QtyInput, quantityScale int, pairFree bool, symbol string, symbolID *uint32) (int64, error) {
	if !pairFree {
		return orderQtyScaled(qty, quantityScale, "qty", symbol, symbolID)
	}
	notPositive := refusalfault.New("qty must be positive", refusalfault.ErrNotPositive)
	if scaled, ok := qty.ScaledValue(); ok && scaled.Scaled() <= 0 {
		return 0, notPositive
	}
	if dec, ok := qty.Decimal(); ok {
		scaled, err := decimalToScaledBig(dec, finestQtyScale, "qty")
		if err != nil {
			return 0, codedTooPrecise(err, orderv1.ErrorCode_ERROR_CODE_QTY_STEP_SIZE)
		}
		if scaled.Sign() <= 0 {
			return 0, notPositive
		}
	}
	return 0, nil
}

// triggerTypeRefusal refuses a trigger type the contract does not define.
func triggerTypeRefusal() error {
	return refusal(orderv1.ErrorCode_ERROR_CODE_INVALID_TRIGGER_TYPE, "trigger_type must be stop_loss, take_profit, trailing_stop, twap, ladder, or pov")
}

// createTriggerToProto encodes a trigger create, refused for its first
// mistake in the API's order: its trigger type (the intent's strategy, its
// oneof), a TWAP's or POV's shape, then the intent's fields in order, each
// label at its field; a mistake only the API's handler refuses answers after
// them.
func createTriggerToProto(symbolID uint32, symbol, triggerType string, triggerPrice *models.PriceInput, side string, qty models.QtyInput, orderType string, limitPrice *models.PriceInput, triggerPriceSource, tif string, clientTriggerID *string, postOnly bool, quantityScale int, opts CreateTriggerOptions) (*triggersv1.CreateTriggerRequest, error) {
	var held handlerHold
	req, err := encodeCreateTrigger(symbolID, symbol, triggerType, triggerPrice, side, qty, orderType, limitPrice, triggerPriceSource, tif, clientTriggerID, postOnly, quantityScale, false, opts, &held)
	if err = held.settle(err); err != nil {
		return nil, err
	}
	return req, nil
}

// encodeCreateTrigger is createTriggerToProto's encoding, with handler
// refusals held in held. With pairFree no pair is resolved, and the
// quantity's scale is not checked (see triggerQtyScaled).
func encodeCreateTrigger(symbolID uint32, symbol, triggerType string, triggerPrice *models.PriceInput, side string, qty models.QtyInput, orderType string, limitPrice *models.PriceInput, triggerPriceSource, tif string, clientTriggerID *string, postOnly bool, quantityScale int, pairFree bool, opts CreateTriggerOptions, held *handlerHold) (*triggersv1.CreateTriggerRequest, error) {
	if err := createTriggerPrelude(triggerType, triggerPrice, side, orderType, limitPrice, triggerPriceSource, tif, postOnly, opts); err != nil {
		return nil, err
	}
	typeKey := strings.ToLower(strings.ReplaceAll(triggerType, "-", "_"))
	labels := readTriggerLabels(strings.ToLower(strings.ReplaceAll(triggerType, "-", "_")), side, orderType, triggerPriceSource, tif, opts)
	// Field 2, qty_scaled.
	qtyScaled, err := triggerQtyScaled(qty, quantityScale, pairFree, symbol, &symbolID)
	if err != nil {
		return nil, coded(tooPreciseAt(err, "trigger.qty_scaled"), orderv1.ErrorCode_ERROR_CODE_TRIGGER_QTY_INVALID)
	}
	intent := &triggersv1.TriggerIntent{
		SymbolId:  symbolID,
		QtyScaled: qtyScaled,
	}
	// Field 3, fee_asset.
	if labels.feeErr != nil {
		return nil, labels.feeErr
	}
	if opts.FeeAsset != nil {
		// The contract's fee-asset rule for every trigger strategy: a sell
		// pays its fee in quote. A buy may pay in base only on a pair that
		// allows it, which the server checks. A POV's was checked with its
		// shape; any other trigger's is the handler's.
		if labels.sideErr == nil && labels.fee == orderv1.FeeAsset_BASE && labels.side == orderv1.Side_SELL {
			held.keep(handlerCheck(feeAssetNotAllowed("fee_asset=base is only valid for buy triggers; a sell pays its fee in quote")))
		}
		intent.FeeAsset = labels.fee
	}
	// Field 4, self_trade_prevention_mode.
	if labels.stpErr != nil {
		return nil, labels.stpErr
	}
	intent.SelfTradePreventionMode = labels.stp
	// Field 5, client_trigger_id. Nil asks the SDK for an ID; an explicit
	// one, even empty, is checked.
	if clientTriggerID != nil {
		if err := checkClientTriggerID(*clientTriggerID); err != nil {
			return nil, err
		}
		intent.ClientTriggerId = *clientTriggerID
	} else {
		intent.ClientTriggerId = newTriggerRequestID()
	}

	switch typeKey {
	case "stop_loss", "take_profit":
		// Field 1, trigger_price_ticks, above 0: a missing trigger price is
		// refused as an explicit 0 is, with the code the API answers.
		var price models.PriceInput
		if triggerPrice != nil {
			price = *triggerPrice
		}
		triggerTicks, err := positivePriceTicks(price, "trigger_price", symbol)
		if err != nil {
			return nil, coded(tooPreciseAt(err, "trigger."+typeKey+".trigger_price_ticks"), orderv1.ErrorCode_ERROR_CODE_TRIGGER_PRICE_INVALID)
		}
		// Field 2, side.
		if labels.sideErr != nil {
			return nil, labels.sideErr
		}
		// Field 3, the child: its order type and time in force, then its
		// execution.
		if err := firstError(labels.orderTypeErr, labels.childTIFErr); err != nil {
			return nil, err
		}
		child, err := conditionalChildToProto(orderType, tif, limitPrice, symbol, postOnly, labels.side, opts.MaxSlippageTicks, opts.MaxSlippageBps)
		if err != nil {
			err = tooPreciseAt(err, "trigger."+typeKey+".child."+childLimitField(tif)+".price_ticks")
		}
		if err != nil && labels.side == orderv1.Side_SELL && opts.MaxSlippageBps != nil && *opts.MaxSlippageBps == MaxSlippageBpsLimit {
			// A sell market child's cap of 10000, which the handler refuses.
			err = atField(err, "trigger."+typeKey+".child.market_ioc.max_slippage_bps", "sell_below_10000")
		}
		if err != nil && !held.keep(err) {
			return nil, err
		}
		// Field 4, trigger_price_source.
		if labels.sourceErr != nil {
			return nil, labels.sourceErr
		}
		cond := &triggersv1.ConditionalTrigger{
			TriggerPriceTicks:  triggerTicks,
			Side:               labels.side,
			Child:              child,
			TriggerPriceSource: labels.source,
		}
		if typeKey == "stop_loss" {
			intent.Strategy = &triggersv1.TriggerIntent_StopLoss{StopLoss: cond}
		} else {
			intent.Strategy = &triggersv1.TriggerIntent_TakeProfit{TakeProfit: cond}
		}
	case "trailing_stop":
		if opts.TrailingDistanceTicks != nil && opts.TrailingDistanceBps != nil {
			return nil, &errors.ValidationError{Msg: "set at most one of trailing_distance_ticks or trailing_distance_bps"}
		}
		// A sell trails the peak and fires on a fall; a buy trails the trough
		// and fires on a rise, and limit_price is its maximum price: the most
		// its child pays per unit, which also sizes the reserved funds.
		sell := labels.sideErr == nil && labels.side == orderv1.Side_SELL
		trailing := &triggersv1.TrailingStopTrigger{}
		// The handler checks the maximum price's side rule, then the
		// distance and the activation price, then the slippage cap: a
		// distance or cap it refuses is held until the maximum is checked.
		var distanceHeld, capHeld error
		// Fields 1 and 2, the trailing distance, a required oneof.
		switch {
		case opts.TrailingDistanceTicks != nil:
			if *opts.TrailingDistanceTicks < TrailingDistanceTicksMin {
				return nil, &errors.ValidationError{
					Msg:  fmt.Sprintf("trailing_distance_ticks %d must be at least %d", *opts.TrailingDistanceTicks, TrailingDistanceTicksMin),
					Code: orderv1.ErrorCode_ERROR_CODE_TRAILING_DISTANCE_INVALID.String(),
				}
			}
			trailing.TrailingDistance = &triggersv1.TrailingStopTrigger_TrailingDistanceTicks{TrailingDistanceTicks: *opts.TrailingDistanceTicks}
		case opts.TrailingDistanceBps != nil:
			// A SELL 100% away would trigger at a price of zero: it takes at
			// most 9999 bps. A BUY keeps 10000.
			maxBps := MaxSlippageBpsLimit
			if sell {
				maxBps = MaxSellingSlippageBps
			}
			if err := validateBpsAtMost("trailing_distance_bps", *opts.TrailingDistanceBps, false, maxBps); err != nil {
				refused := coded(err, orderv1.ErrorCode_ERROR_CODE_TRAILING_DISTANCE_INVALID)
				// A sell's 10000, which the schema allows, is refused by
				// the handler.
				if *opts.TrailingDistanceBps != MaxSlippageBpsLimit {
					return nil, refused
				}
				distanceHeld = handlerCheck(atField(refused, "trigger.trailing_stop.trailing_distance_bps", "range"))
			}
			trailing.TrailingDistance = &triggersv1.TrailingStopTrigger_TrailingDistanceBps{TrailingDistanceBps: *opts.TrailingDistanceBps}
		default:
			return nil, &errors.ValidationError{Msg: "trailing_stop requires trailing_distance_ticks or trailing_distance_bps", Code: orderv1.ErrorCode_ERROR_CODE_TRAILING_DISTANCE_INVALID.String()}
		}
		// Field 3, activation_price_ticks.
		if opts.ActivationPrice != nil && opts.ActivationPrice.IsSet() {
			// 0 is "no activation price" on the wire: a given activation
			// price must be positive.
			ticks, err := positivePriceTicks(*opts.ActivationPrice, "activation_price", symbol)
			if err != nil {
				return nil, coded(tooPreciseAt(err, "trigger.trailing_stop.activation_price_ticks"), orderv1.ErrorCode_ERROR_CODE_TRIGGER_ACTIVATION_PRICE_INVALID)
			}
			trailing.ActivationPriceTicks = ticks
		}
		// Fields 4 and 5, the cap. A trailing stop takes no 100% cap on
		// either side: 10000 or more is MAX_SLIPPAGE_INVALID.
		ticks, bps, err := createSlippageCap(opts.MaxSlippageTicks, opts.MaxSlippageBps, MaxSellingSlippageBps)
		if err != nil {
			// Above 10000 the schema refuses it, so it is no handler
			// check; 10000 is one already.
			if opts.MaxSlippageTicks == nil && opts.MaxSlippageBps != nil && *opts.MaxSlippageBps > MaxSlippageBpsLimit {
				return nil, refusal(orderv1.ErrorCode_ERROR_CODE_MAX_SLIPPAGE_INVALID, err.Error())
			}
			if !stderrors.Is(err, refusalfault.ErrHandlerCheck) {
				return nil, err
			}
			// 10000, the one cap the handler refuses, with its words and
			// rule for the side.
			sideLabel := "BUY"
			if sell {
				sideLabel = "SELL"
			}
			capHeld = handlerCheck(fieldRefusal(orderv1.ErrorCode_ERROR_CODE_MAX_SLIPPAGE_INVALID,
				"max_slippage_bps must be below 10000 for a "+sideLabel+" trailing stop",
				"trigger.trailing_stop.max_slippage_bps", strings.ToLower(sideLabel)+"_below_10000"))
		}
		switch {
		case ticks != nil:
			trailing.MaxSlippage = &triggersv1.TrailingStopTrigger_MaxSlippageTicks{MaxSlippageTicks: *ticks}
		case bps != nil:
			trailing.MaxSlippage = &triggersv1.TrailingStopTrigger_MaxSlippageBps{MaxSlippageBps: *bps}
		}
		// Field 6, side.
		if labels.sideErr != nil {
			return nil, labels.sideErr
		}
		trailing.Side = labels.side
		// Field 7, limit_price_ticks. A buy needs its maximum price, and 0
		// is none on the wire (TRIGGER_BUY_REQUIRES_LIMIT). A sell's child is
		// a market order and takes none (TRAILING_LIMIT_PRICE_BUY_ONLY). Both
		// side rules are the handler's.
		hasLimitPrice := limitPrice != nil && limitPrice.IsSet()
		const limitPath = "trigger.trailing_stop.limit_price_ticks"
		switch {
		case !sell && !hasLimitPrice:
			held.keep(handlerCheck(fieldRefusal(orderv1.ErrorCode_ERROR_CODE_TRIGGER_BUY_REQUIRES_LIMIT, "trailing_stop with side=buy requires limit_price, the maximum price the child pays", limitPath, "buy_required")))
		case sell && hasLimitPrice:
			// A maximum of 0 is none on the wire, which a sell takes.
			if ticks, err := orderPriceTicks(*limitPrice, "limit_price", symbol); err != nil || ticks != 0 {
				held.keep(handlerCheck(fieldRefusal(orderv1.ErrorCode_ERROR_CODE_TRAILING_LIMIT_PRICE_BUY_ONLY, "trailing_stop with side=sell does not accept limit_price; only a buy has a maximum price", limitPath, "sell_unset")))
			}
		case hasLimitPrice:
			ticks, err := orderPriceTicks(*limitPrice, "limit_price", symbol)
			if err != nil {
				return nil, coded(tooPreciseAt(err, limitPath), orderv1.ErrorCode_ERROR_CODE_BAD_PRICE)
			}
			if ticks <= 0 {
				refused := fieldRefusal(orderv1.ErrorCode_ERROR_CODE_TRIGGER_BUY_REQUIRES_LIMIT, "limit_price must be positive", limitPath, "buy_required")
				// 0 is no maximum on the wire, which the handler refuses; a
				// negative one, the schema.
				if ticks != 0 {
					return nil, refused
				}
				held.keep(handlerCheck(refused))
			}
			trailing.LimitPriceTicks = ticks
		}
		if distanceHeld != nil {
			held.keep(distanceHeld)
		}
		if trailing.LimitPriceTicks > 0 && trailing.ActivationPriceTicks > trailing.LimitPriceTicks {
			held.keep(handlerCheck(fieldRefusal(orderv1.ErrorCode_ERROR_CODE_BAD_PRICE, "trailing_stop limit_price must be at least activation_price", limitPath, "buy_at_least_activation")))
		}
		if capHeld != nil {
			held.keep(capHeld)
		}
		// Field 8, trigger_price_source.
		if labels.sourceErr != nil {
			return nil, labels.sourceErr
		}
		trailing.TriggerPriceSource = labels.source
		intent.Strategy = &triggersv1.TriggerIntent_TrailingStop{TrailingStop: trailing}
	case "twap":
		// The window was checked with the TWAP's shape. Its execution, a
		// required oneof, comes before its side (1).
		if err := firstError(labels.orderTypeErr, labels.sideErr); err != nil {
			return nil, err
		}
		twap := &triggersv1.TwapTrigger{Side: labels.side, DurationMs: *opts.TwapDurationMs, SliceIntervalMs: *opts.TwapSliceIntervalMs}
		if opts.TwapJitterEnabled != nil {
			twap.JitterEnabled = *opts.TwapJitterEnabled
		}
		if opts.TwapSliceSizeVarianceBps != nil {
			twap.SliceSizeVarianceBps = *opts.TwapSliceSizeVarianceBps
		}
		switch strings.ToLower(orderType) {
		case "market":
			ioc := &triggersv1.TwapMarketIoc{}
			// A slice that sells takes no 100% cap: it would leave no
			// positive price to sell at.
			maxBps := MaxSlippageBpsLimit
			if labels.side == orderv1.Side_SELL {
				maxBps = MaxSellingSlippageBps
			}
			ticks, bps, err := createSlippageCap(opts.MaxSlippageTicks, opts.MaxSlippageBps, maxBps)
			if err != nil && !held.keep(err) {
				return nil, err
			}
			switch {
			case ticks != nil:
				ioc.MaxSlippage = &triggersv1.TwapMarketIoc_MaxSlippageTicks{MaxSlippageTicks: *ticks}
			case bps != nil:
				ioc.MaxSlippage = &triggersv1.TwapMarketIoc_MaxSlippageBps{MaxSlippageBps: *bps}
			}
			twap.Execution = &triggersv1.TwapTrigger_MarketIoc{MarketIoc: ioc}
		case "limit":
			if limitPrice == nil || !limitPrice.IsSet() {
				return nil, &errors.ValidationError{Msg: "twap limit slices require limit_price", Code: orderv1.ErrorCode_ERROR_CODE_BAD_PRICE.String()}
			}
			ticks, err := positivePriceTicks(*limitPrice, "limit_price", symbol)
			if err != nil {
				return nil, coded(tooPreciseAt(err, "trigger.twap.limit_gtc.price_ticks"), orderv1.ErrorCode_ERROR_CODE_BAD_PRICE)
			}
			twap.Execution = &triggersv1.TwapTrigger_LimitGtc{LimitGtc: &triggersv1.TwapLimitGtc{PriceTicks: ticks}}
		default:
			return nil, &errors.ValidationError{Msg: "order_type must be limit or market"}
		}
		intent.Strategy = &triggersv1.TriggerIntent_Twap{Twap: twap}
	case "ladder":
		ladder := &triggersv1.LadderTrigger{PostOnly: postOnly}
		// Field 1, side.
		if labels.sideErr != nil {
			return nil, labels.sideErr
		}
		ladder.Side = labels.side
		// Fields 6 and 7, the prices: a range or individual prices.
		levels, err := ladderPricesToProto(ladder, opts, symbol)
		if err != nil {
			return nil, err
		}
		// Fields 8 to 10, the size distribution and its parameter.
		if err := ladderSizesToProto(ladder, opts, levels); err != nil {
			return nil, err
		}
		intent.Strategy = &triggersv1.TriggerIntent_Ladder{Ladder: ladder}
	case "pov":
		// Its side was checked with its shape.
		// The limit is required for both sides: a buy never pays more and a
		// sell never takes less. Missing or not positive answers the API's
		// POV_LIMIT_PRICE_REQUIRED; a price that does not parse, BAD_PRICE.
		if limitPrice == nil || !limitPrice.IsSet() {
			return nil, &errors.ValidationError{Msg: "a pov requires limit_price", Code: orderv1.ErrorCode_ERROR_CODE_POV_LIMIT_PRICE_REQUIRED.String()}
		}
		// A negative decimal price, a "-" directly followed by a decimal, is
		// not positive, as a zero one is. Anything else that does not parse,
		// "- 1" and a lone "-" included, is BAD_PRICE.
		price, negative := *limitPrice, false
		if dec, ok := price.Decimal(); ok {
			trimmed := strings.TrimSpace(dec)
			if rest, signed := strings.CutPrefix(trimmed, "-"); signed && rest != "" && rest == strings.TrimLeftFunc(rest, unicode.IsSpace) {
				price, negative = models.PriceFromDecimal(rest), true
			}
		}
		ticks, err := orderPriceTicks(price, "limit_price", symbol)
		if err != nil {
			return nil, coded(tooPreciseAt(err, "trigger.pov.limit_price_ticks"), orderv1.ErrorCode_ERROR_CODE_BAD_PRICE)
		}
		if negative || ticks <= 0 {
			return nil, &errors.ValidationError{Msg: "a pov requires a positive limit_price", Code: orderv1.ErrorCode_ERROR_CODE_POV_LIMIT_PRICE_REQUIRED.String()}
		}
		rate, err := requiredInRange(opts.PovParticipationRateBps, "pov_participation_rate_bps", "pov", PovParticipationRateBpsMin, PovParticipationRateBpsMax)
		if err != nil {
			return nil, coded(err, orderv1.ErrorCode_ERROR_CODE_POV_RATE_INVALID)
		}
		duration, err := requiredInRange(opts.PovDurationMs, "pov_duration_ms", "pov", PovDurationMsMin, PovDurationMsMax)
		if err != nil {
			return nil, coded(err, orderv1.ErrorCode_ERROR_CODE_POV_DURATION_INVALID)
		}
		intent.Strategy = &triggersv1.TriggerIntent_Pov{Pov: &triggersv1.PovTrigger{
			Side: labels.side, LimitPriceTicks: ticks, ParticipationRateBps: rate, DurationMs: duration,
		}}
	}

	return &triggersv1.CreateTriggerRequest{Trigger: intent}, nil
}

// validateTriggerOptionApplicability prevents flat options from disappearing
// when a different strategy or a fixed child execution is selected. A label
// a field of the strategy carries (a stop's or take-profit's order type and
// time in force, a TWAP's order type) is refused at that field's place
// instead (see triggerLabels).
func validateTriggerOptionApplicability(kind string, triggerPrice *models.PriceInput, side, orderType string, limitPrice *models.PriceInput, source, tif string, postOnly bool, opts CreateTriggerOptions) error {
	for _, option := range []struct {
		present         bool
		name, supported string
	}{
		{opts.TrailingDistanceTicks != nil, "trailing_distance_ticks", "trailing_stop"},
		{opts.TrailingDistanceBps != nil, "trailing_distance_bps", "trailing_stop"},
		{opts.ActivationPrice != nil && opts.ActivationPrice.IsSet(), "activation_price", "trailing_stop"},
		{opts.TwapDurationMs != nil, "twap_duration_ms", "twap"},
		{opts.TwapSliceIntervalMs != nil, "twap_slice_interval_ms", "twap"},
		{opts.TwapJitterEnabled != nil, "twap_jitter_enabled", "twap"},
		{opts.TwapSliceSizeVarianceBps != nil, "twap_slice_size_variance_bps", "twap"},
		{opts.LadderPriceMin != nil && opts.LadderPriceMin.IsSet(), "ladder_price_min", "ladder"},
		{opts.LadderPriceMax != nil && opts.LadderPriceMax.IsSet(), "ladder_price_max", "ladder"},
		{opts.LadderLevels != nil, "ladder_levels", "ladder"},
		{opts.LadderPrices != nil, "ladder_prices", "ladder"},
		{opts.LadderDistribution != nil, "ladder_distribution", "ladder"},
		{opts.LadderRatioBps != nil, "ladder_ratio_bps", "ladder"},
		{opts.LadderWeightsBps != nil, "ladder_weights_bps", "ladder"},
		{opts.PovParticipationRateBps != nil, "pov_participation_rate_bps", "pov"},
		{opts.PovDurationMs != nil, "pov_duration_ms", "pov"},
	} {
		if option.present && kind != option.supported {
			return &errors.ValidationError{Msg: option.name + " applies only to " + option.supported}
		}
	}
	if triggerPrice != nil && triggerPrice.IsSet() && kind != "stop_loss" && kind != "take_profit" {
		return &errors.ValidationError{Msg: "trigger_price applies only to stop_loss or take_profit"}
	}
	if kind == "twap" || kind == "ladder" || kind == "pov" {
		parsed, err := triggerPriceSourceToProto(source, "trigger_price_source")
		if err != nil {
			return err
		}
		if parsed != orderv1.TriggerPriceSource_TRIGGER_PRICE_SOURCE_UNSPECIFIED {
			return &errors.ValidationError{Msg: "trigger_price_source applies only to stop_loss, take_profit or trailing_stop"}
		}
	}
	orderType = strings.ToLower(orderType)
	conditional := kind == "stop_loss" || kind == "take_profit"
	validOrderType := orderType == "market" || orderType == "limit"
	if orderType == "" && (kind == "trailing_stop" || kind == "ladder" || kind == "pov") {
		validOrderType = true
	}
	if !validOrderType {
		if orderType == "" {
			return &errors.ValidationError{Msg: "order_type must be limit or market"}
		}
		// A stop's, take-profit's or TWAP's order type is refused at its
		// field.
		if !conditional && kind != "twap" {
			return refusal(orderv1.ErrorCode_ERROR_CODE_INVALID_ORDER_TYPE, "order_type must be limit or market")
		}
	}
	// A POV sends IOC limit slices at its limit price only: a market order
	// type, another time in force, post_only or a slippage cap is refused,
	// never sent as something else.
	if kind == "pov" {
		if orderType != "" && orderType != "limit" {
			return &errors.ValidationError{Msg: "order_type=" + orderType + " does not apply to a pov: a pov places IOC limit slices at limit_price"}
		}
		if t := strings.ToLower(tif); t != "" && t != "ioc" {
			return refusal(orderv1.ErrorCode_ERROR_CODE_INVALID_TIME_IN_FORCE, "tif="+t+" does not apply to a pov: a pov places IOC limit slices")
		}
		if postOnly {
			return refusal(orderv1.ErrorCode_ERROR_CODE_INVALID_ORDER_FLAGS, "post_only does not apply to a pov: a pov places IOC limit slices")
		}
		if opts.MaxSlippageTicks != nil || opts.MaxSlippageBps != nil {
			return &errors.ValidationError{Msg: "max_slippage_ticks and max_slippage_bps do not apply to a pov: its slices are bounded by limit_price"}
		}
		return nil
	}
	// A ladder places limit GTC orders only: a market order type is refused,
	// never sent as limit.
	if kind == "ladder" && orderType != "" && orderType != "limit" {
		return &errors.ValidationError{Msg: "order_type=" + orderType + " does not apply to a ladder: a ladder places limit GTC orders only"}
	}
	if postOnly && (kind == "trailing_stop" || kind == "twap") {
		return refusal(orderv1.ErrorCode_ERROR_CODE_INVALID_ORDER_FLAGS, "post_only applies only to limit GTC stops or ladder")
	}
	if limitPrice != nil && limitPrice.IsSet() && (kind == "ladder" || (kind != "trailing_stop" && orderType == "market")) {
		return &errors.ValidationError{Msg: "limit_price applies only to limit children or a buy trailing_stop"}
	}
	if (kind == "ladder" || (kind == "twap" && orderType == "limit")) && (opts.MaxSlippageTicks != nil || opts.MaxSlippageBps != nil) {
		msg := "max_slippage_ticks and max_slippage_bps apply only to market children or trailing_stop"
		if kind == "twap" {
			return refusal(orderv1.ErrorCode_ERROR_CODE_LIMIT_CHILD_SLIPPAGE_SET, msg)
		}
		return &errors.ValidationError{Msg: msg}
	}
	tif = strings.ToLower(tif)
	// A stop's or take-profit's time in force is its child's, refused at its
	// field.
	if conditional {
		return nil
	}
	if tif != "" && tif != "gtc" && tif != "ioc" && tif != "fok" {
		return refusal(orderv1.ErrorCode_ERROR_CODE_INVALID_TIME_IN_FORCE, "tif must be gtc, ioc or fok")
	}
	// Empty leaves execution unspecified. A market child and a trailing stop
	// always execute IOC, so they take only ioc: an explicit gtc or fok is
	// refused, never sent as IOC.
	if kind == "ladder" || (kind == "twap" && orderType == "limit") {
		if tif != "" && tif != "gtc" {
			return refusal(orderv1.ErrorCode_ERROR_CODE_INVALID_TIME_IN_FORCE, "tif must be gtc for ladder or twap limit slices")
		}
	} else if (kind == "trailing_stop" || orderType == "market") && tif != "" && tif != "ioc" {
		return refusal(orderv1.ErrorCode_ERROR_CODE_INVALID_TIME_IN_FORCE, "tif="+tif+" applies only to limit children; a market child or trailing_stop executes IOC")
	}
	if kind == "trailing_stop" && strings.EqualFold(side, "sell") && orderType == "limit" {
		return refusal(orderv1.ErrorCode_ERROR_CODE_TRAILING_CHILD_NOT_MARKET, "order_type=limit applies only to buy trailing_stop children")
	}
	return nil
}

// conditionalChildToProto maps flat (order_type, tif, limit_price, post_only)
// params onto a stop-loss / take-profit child execution variant. A market
// child carries the optional slippage cap; either side may use any child.
func conditionalChildToProto(orderType, tif string, limitPrice *models.PriceInput, symbol string, postOnly bool, side orderv1.Side, maxSlippageTicks *int64, maxSlippageBps *int32) (*triggersv1.ConditionalChildExecution, error) {
	switch strings.ToLower(orderType) {
	case "market":
		if postOnly {
			return nil, refusal(orderv1.ErrorCode_ERROR_CODE_INVALID_ORDER_FLAGS, "post_only is only valid for limit GTC executions")
		}
		maxBps := MaxSlippageBpsLimit
		if side == orderv1.Side_SELL {
			maxBps = MaxSellingSlippageBps
		}
		ticks, bps, err := createSlippageCap(maxSlippageTicks, maxSlippageBps, maxBps)
		if err != nil {
			return nil, err
		}
		ioc := &triggersv1.TriggerMarketIoc{}
		switch {
		case ticks != nil:
			ioc.MaxSlippage = &triggersv1.TriggerMarketIoc_MaxSlippageTicks{MaxSlippageTicks: *ticks}
		case bps != nil:
			ioc.MaxSlippage = &triggersv1.TriggerMarketIoc_MaxSlippageBps{MaxSlippageBps: *bps}
		}
		return &triggersv1.ConditionalChildExecution{
			Execution: &triggersv1.ConditionalChildExecution_MarketIoc{MarketIoc: ioc},
		}, nil
	case "limit":
		if maxSlippageTicks != nil || maxSlippageBps != nil {
			return nil, &errors.ValidationError{Msg: "max_slippage_ticks and max_slippage_bps apply only to market children; a limit child is bounded by limit_price"}
		}
		if limitPrice == nil || !limitPrice.IsSet() {
			return nil, &errors.ValidationError{Msg: "limit trigger requires limit_price", Code: orderv1.ErrorCode_ERROR_CODE_BAD_PRICE.String()}
		}
		ticks, err := positivePriceTicks(*limitPrice, "limit_price", symbol)
		if err != nil {
			return nil, coded(err, orderv1.ErrorCode_ERROR_CODE_BAD_PRICE)
		}
		switch strings.ToLower(tif) {
		case "ioc":
			if postOnly {
				return nil, refusal(orderv1.ErrorCode_ERROR_CODE_INVALID_ORDER_FLAGS, "post_only is only valid for limit GTC executions")
			}
			return &triggersv1.ConditionalChildExecution{
				Execution: &triggersv1.ConditionalChildExecution_LimitIoc{LimitIoc: &triggersv1.TriggerLimitIoc{PriceTicks: ticks}},
			}, nil
		case "fok":
			if postOnly {
				return nil, refusal(orderv1.ErrorCode_ERROR_CODE_INVALID_ORDER_FLAGS, "post_only is only valid for limit GTC executions")
			}
			return &triggersv1.ConditionalChildExecution{
				Execution: &triggersv1.ConditionalChildExecution_LimitFok{LimitFok: &triggersv1.TriggerLimitFok{PriceTicks: ticks}},
			}, nil
		default: // gtc or unspecified
			return &triggersv1.ConditionalChildExecution{
				Execution: &triggersv1.ConditionalChildExecution_LimitGtc{LimitGtc: &triggersv1.TriggerLimitGtc{PriceTicks: ticks, PostOnly: postOnly}},
			}, nil
		}
	default:
		return nil, refusal(orderv1.ErrorCode_ERROR_CODE_INVALID_ORDER_TYPE, "order_type must be limit or market")
	}
}

// MaxSlippageBpsLimit is the product-wide trigger/order slippage BPS cap.
const MaxSlippageBpsLimit int32 = 10_000

// createSlippageCap validates an optional create-time trigger slippage cap: at
// most one of ticks or bps (ERROR_CODE_SLIPPAGE_BOUNDS_CONFLICT), ticks
// positive (ERROR_CODE_SLIPPAGE_TICKS_INVALID), and bps from 1 to maxBps:
// ERROR_CODE_SLIPPAGE_BPS_INVALID outside 1 to 10000 and
// ERROR_CODE_MAX_SLIPPAGE_INVALID for 10000 where maxBps excludes it (a sell
// or a trailing stop, where it leaves no price).
func createSlippageCap(ticks *int64, bps *int32, maxBps int32) (*int64, *int32, error) {
	switch {
	case ticks != nil && bps != nil:
		return nil, nil, refusal(orderv1.ErrorCode_ERROR_CODE_SLIPPAGE_BOUNDS_CONFLICT, "set at most one of max_slippage_ticks or max_slippage_bps")
	case ticks != nil && *ticks <= 0:
		return nil, nil, &errors.ValidationError{Msg: "max_slippage_ticks must be positive", Code: orderv1.ErrorCode_ERROR_CODE_SLIPPAGE_TICKS_INVALID.String()}
	case bps != nil && (*bps < 1 || *bps > maxBps):
		refused := &errors.ValidationError{Msg: fmt.Sprintf("max_slippage_bps must be between 1 and %d", maxBps), Code: orderv1.ErrorCode_ERROR_CODE_SLIPPAGE_BPS_INVALID.String()}
		if *bps >= 1 && *bps <= MaxSlippageBpsLimit {
			// The schema allows it: the handler refuses it.
			refused.Code = orderv1.ErrorCode_ERROR_CODE_MAX_SLIPPAGE_INVALID.String()
			return nil, nil, handlerCheck(refused)
		}
		return nil, nil, refused
	}
	return ticks, bps, nil
}

func validateBps(field string, bps int32, allowClear bool) error {
	return validateBpsAtMost(field, bps, allowClear, MaxSlippageBpsLimit)
}

func validateBpsAtMost(field string, bps int32, allowClear bool, maxBps int32) error {
	if allowClear {
		if bps < 0 || bps > maxBps {
			return &errors.ValidationError{Msg: fmt.Sprintf("%s must be between 0 and %d; 0 clears the cap", field, maxBps)}
		}
		return nil
	}
	if bps < 1 || bps > maxBps {
		return &errors.ValidationError{Msg: fmt.Sprintf("%s must be between 1 and %d", field, maxBps)}
	}
	return nil
}

// MaxSellingSlippageBps caps the bps slippage of anything that sells and of
// every trailing stop: a 100% cap would leave a sell no positive price.
const MaxSellingSlippageBps = MaxSlippageBpsLimit - 1

// ModifyTriggerOptions carries optional trigger patch fields. A child's
// limit price is fixed at create: cancel and create a new trigger to change
// it. MaxSlippage* applies to trailing stops and to stop-loss or take-profit
// triggers with a market child.
//
// Omitted ActivationPrice / MaxSlippage* preserve the current values.
// Send an explicit zero (PriceFromTicksInt(0) or *int32(0)) to clear an
// existing activation price or maximum-slippage cap.
type ModifyTriggerOptions struct {
	TriggerPrice *models.PriceInput
	// TrailingDistanceTicks is the new trailing distance as a price delta in
	// 1e-9 quote-unit ticks, as on CreateTriggerOptions.
	TrailingDistanceTicks *int64
	// TrailingDistanceBps is the new trailing distance in basis points, 1 to
	// 10000. The patch carries no side: the API answers
	// ERROR_CODE_TRAILING_DISTANCE_INVALID above 9999 for a sell trailing stop.
	TrailingDistanceBps *int32
	ActivationPrice     *models.PriceInput
	MaxSlippageTicks    *int64
	// MaxSlippageBps is any value from 0; 0 clears the cap. The patch names
	// no side or type, so the server decides from 10000; only a negative
	// value is refused before sending.
	MaxSlippageBps *int32
	// DryRun checks the patch without making it: the result's DryRunResult
	// says what the same request would do now, and nothing changes. It is
	// always sent as JSON, and a backend that does not know it refuses it and
	// applies nothing: see models.DryRunOptions.
	DryRun bool
}

// ModifyTriggerToProto encodes a trigger patch. A zero symbolID targets the
// trigger's own market. symbol is that market's name when known: a price bound
// to another market is refused. Pass "" when the market is not known.
func ModifyTriggerToProto(triggerID string, symbolID uint32, symbol string, subAccountID *string, opts ModifyTriggerOptions) (*triggersv1.ModifyTriggerRequest, error) {
	sub, zero, err := writeSubaccount(subAccountID)
	if err != nil {
		return nil, err
	}
	req, err := modifyTriggerToProto(triggerID, symbolID, symbol, opts)
	if err := subaccountInPlace(err, zero); err != nil {
		return nil, err
	}
	req.SubaccountId = sub
	req.DryRun = opts.DryRun
	return req, nil
}

// modifyTriggerToProto is ModifyTriggerToProto without the sub-account.
func modifyTriggerToProto(triggerID string, symbolID uint32, symbol string, opts ModifyTriggerOptions) (req *triggersv1.ModifyTriggerRequest, err error) {
	// The API's request validation lists every field the modify breaks and
	// answers the first precise code among them. A trigger ID of 0 breaks
	// trigger_id's fixed64.gt, which answers ERROR_CODE_VALIDATION_ERROR: its
	// refusal is held, and a later refusal answers instead only with a
	// precise code of request validation (see answerAfterHeld).
	id, err := ParseFieldID((*triggersv1.ModifyTriggerRequest)(nil), "trigger_id", triggerID, "trigger_id")
	if err != nil && !stderrors.Is(err, refusalfault.ErrZeroID) {
		return nil, err
	}
	if zeroID := localrefusal.ZeroID(err, "trigger_id", "fixed64.gt"); zeroID != nil {
		defer func() { req, err = nil, answerAfterHeld(zeroID, err) }()
	}
	if (opts.TriggerPrice == nil || !opts.TriggerPrice.IsSet()) &&
		opts.TrailingDistanceTicks == nil && opts.TrailingDistanceBps == nil &&
		(opts.ActivationPrice == nil || !opts.ActivationPrice.IsSet()) &&
		opts.MaxSlippageTicks == nil && opts.MaxSlippageBps == nil {
		// The code and rule the API answer for a modify that names no field
		// to change, with no field path.
		violations := []errors.FieldViolation{{FieldPath: "", RuleID: "patch_empty", Message: "no patch fields provided"}}
		// The handler finds the patch empty, after the schema and the
		// sub-account.
		return nil, handlerCheck(&errors.ValidationError{
			Msg:        "modify requires at least one of trigger_price, trailing_distance_ticks, trailing_distance_bps, activation_price, max_slippage_ticks, or max_slippage_bps",
			Code:       orderv1.ErrorCode_ERROR_CODE_TRIGGER_PATCH_EMPTY.String(),
			Metadata:   errors.ViolationMetadata(violations),
			Violations: violations,
		})
	}
	if opts.MaxSlippageTicks != nil && opts.MaxSlippageBps != nil {
		return nil, refusal(orderv1.ErrorCode_ERROR_CODE_SLIPPAGE_BOUNDS_CONFLICT, "set at most one of max_slippage_ticks or max_slippage_bps")
	}
	if opts.TrailingDistanceTicks != nil && opts.TrailingDistanceBps != nil {
		return nil, &errors.ValidationError{Msg: "set at most one of trailing_distance_ticks or trailing_distance_bps"}
	}
	req = &triggersv1.ModifyTriggerRequest{TriggerId: id, SymbolId: symbolID}
	if opts.TriggerPrice != nil && opts.TriggerPrice.IsSet() {
		ticks, err := positivePriceTicks(*opts.TriggerPrice, "trigger_price", symbol)
		if stderrors.Is(err, refusalfault.ErrNotPositive) {
			return nil, contractRefusal(err, orderv1.ErrorCode_ERROR_CODE_TRIGGER_PRICE_INVALID, &triggersv1.ModifyTriggerRequest{}, "trigger_price_ticks", "int64.gt")
		}
		if err != nil {
			return nil, coded(tooPreciseAt(err, "trigger_price_ticks"), orderv1.ErrorCode_ERROR_CODE_TRIGGER_PRICE_INVALID)
		}
		req.TriggerPriceTicks = &ticks
	}
	if opts.TrailingDistanceTicks != nil {
		if *opts.TrailingDistanceTicks < ModifyTrailingDistanceTicksMin {
			err := fmt.Errorf("trailing_distance_ticks %d must be at least %d", *opts.TrailingDistanceTicks, ModifyTrailingDistanceTicksMin)
			return nil, contractRefusal(err, orderv1.ErrorCode_ERROR_CODE_TRAILING_DISTANCE_INVALID, &triggersv1.ModifyTriggerRequest{}, "trailing_distance_ticks", "int64.gt")
		}
		req.TrailingDistance = &triggersv1.ModifyTriggerRequest_TrailingDistanceTicks{TrailingDistanceTicks: *opts.TrailingDistanceTicks}
	}
	if opts.TrailingDistanceBps != nil {
		if err := validateBps("trailing_distance_bps", *opts.TrailingDistanceBps, false); err != nil {
			return nil, contractRefusal(err, orderv1.ErrorCode_ERROR_CODE_TRAILING_DISTANCE_INVALID, &triggersv1.ModifyTriggerRequest{}, "trailing_distance_bps", "int32.gte")
		}
		req.TrailingDistance = &triggersv1.ModifyTriggerRequest_TrailingDistanceBps{TrailingDistanceBps: *opts.TrailingDistanceBps}
	}
	if opts.ActivationPrice != nil && opts.ActivationPrice.IsSet() {
		ticks, err := orderPriceTicks(*opts.ActivationPrice, "activation_price", symbol)
		if err != nil {
			return nil, coded(tooPreciseAt(err, "activation_price_ticks"), orderv1.ErrorCode_ERROR_CODE_TRIGGER_ACTIVATION_PRICE_INVALID)
		}
		req.ActivationPriceTicks = &ticks
	}
	if opts.MaxSlippageTicks != nil {
		if *opts.MaxSlippageTicks < 0 {
			err := stderrors.New("max_slippage_ticks must not be negative; send 0 to clear the cap")
			return nil, contractRefusal(err, orderv1.ErrorCode_ERROR_CODE_SLIPPAGE_TICKS_INVALID, &triggersv1.ModifyTriggerRequest{}, "max_slippage_ticks", "int64.gte")
		}
		req.MaxSlippage = &triggersv1.ModifyTriggerRequest_MaxSlippageTicks{MaxSlippageTicks: *opts.MaxSlippageTicks}
	}
	if opts.MaxSlippageBps != nil {
		// Any value from 0, as ModifyTriggerRequest takes it; 0 clears the
		// cap. The patch does not name the trigger's side or type, so the
		// server decides from 10000: a buy stop-loss or take-profit market
		// child takes 10000, a sell or a trailing stop answers
		// MAX_SLIPPAGE_INVALID for it, and above 10000 a trailing stop
		// answers MAX_SLIPPAGE_INVALID and a stop-loss or take-profit
		// SLIPPAGE_BPS_INVALID.
		if *opts.MaxSlippageBps < 0 {
			err := stderrors.New("max_slippage_bps must not be negative; send 0 to clear the cap")
			return nil, contractRefusal(err, orderv1.ErrorCode_ERROR_CODE_SLIPPAGE_BPS_INVALID, &triggersv1.ModifyTriggerRequest{}, "max_slippage_bps", "int32.gte")
		}
		req.MaxSlippage = &triggersv1.ModifyTriggerRequest_MaxSlippageBps{MaxSlippageBps: *opts.MaxSlippageBps}
	}
	return req, nil
}

// ParseRequiredUint64Decimal reads raw as a decimal uint64, digits only. It
// never reads raw as a public ID: "42" is 42, though "42" also spells the
// base58 ID of 175.
func ParseRequiredUint64Decimal(raw, field string) (uint64, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" || !isDecimal(raw) {
		return 0, &errors.ValidationError{Msg: field + " must be a uint64 decimal string"}
	}
	v, err := strconv.ParseUint(raw, 10, 64)
	if err != nil {
		return 0, &errors.ValidationError{Msg: field + " exceeds uint64 range"}
	}
	return v, nil
}

// MaxBatchCancelTriggers is the contract's limit of trigger IDs per batch
// trigger cancel, 50. A larger batch is refused before sending.
var MaxBatchCancelTriggers = contractMaxRepeated(&triggersv1.BatchCancelTriggersRequest{}, "trigger_ids")

// CreateOcoToProto encodes an OCO create for a resolved pair.
func CreateOcoToProto(symbolID uint32, in models.CreateOcoInput, subAccountID *string, quantityScale int) (*triggersv1.CreateOcoRequest, error) {
	sub, zero, err := writeSubaccount(subAccountID)
	if err != nil {
		return nil, err
	}
	req, err := createOcoToProto(symbolID, in, quantityScale)
	if err := subaccountInPlace(err, zero); err != nil {
		return nil, err
	}
	req.SubaccountId = sub
	return req, nil
}

// ocoSTPMessage is the refusal of an OCO's STP mode the contract does not
// define, or of DECREMENT, which an OCO does not support.
const ocoSTPMessage = "self_trade_prevention_mode of an OCO must be expire_taker, expire_maker, or expire_both; decrement is not supported on an OCO"

// ocoSide reads an OCO's side label.
func ocoSide(side string) (orderv1.Side, error) {
	value, ok := orderSideToProto[strings.ToLower(side)]
	if !ok {
		return value, refusal(orderv1.ErrorCode_ERROR_CODE_INVALID_SIDE, "side must be buy or sell")
	}
	return value, nil
}

// ocoSTPMode reads an OCO's STP mode label, nil for none. One the contract
// does not define is refused with INVALID_STP_MODE; DECREMENT, which its
// schema allows, is read here and refused by the handler.
func ocoSTPMode(mode *string) (orderv1.SelfTradePreventionMode, error) {
	if mode == nil {
		return orderv1.SelfTradePreventionMode_SELF_TRADE_PREVENTION_MODE_UNSPECIFIED, nil
	}
	value, ok := selfTradePreventionModeToProto[strings.ToLower(*mode)]
	if !ok {
		return value, refusal(orderv1.ErrorCode_ERROR_CODE_INVALID_STP_MODE, ocoSTPMessage)
	}
	return value, nil
}

// CreateOcoRefusalBeforeLookup is the refusal of an OCO create that the API
// answers before it authorizes the sub-account and looks up the pair, or
// nil: CreateOcoToProto's refusal of each mistake that needs no pair, in the
// API's order. These are everything but the quantity's scale: the OCO's
// side, a quantity that is not positive, malformed or finer than any scale,
// its STP mode, its client list ID,
// then each leg's trigger price, child and trigger price source. A mistake
// only the API's handler refuses is not one: the API refuses it after the
// pair lookup. Triggers.CreateOco answers it before a sub-account of 0 and a
// symbol the catalog does not list.
func CreateOcoRefusalBeforeLookup(in models.CreateOcoInput) error {
	var held handlerHold
	_, err := encodeCreateOco(0, in, 0, true, &held)
	return err
}

// createOcoToProto is CreateOcoToProto without the sub-account, refused for
// its first mistake in the API's order: the OCO's fields in declaration
// order; a mistake only the API's handler refuses answers after them.
func createOcoToProto(symbolID uint32, in models.CreateOcoInput, quantityScale int) (*triggersv1.CreateOcoRequest, error) {
	var held handlerHold
	req, err := encodeCreateOco(symbolID, in, quantityScale, false, &held)
	if err = held.settle(err); err != nil {
		return nil, err
	}
	return req, nil
}

// encodeCreateOco is createOcoToProto's encoding, with handler refusals held
// in held. With pairFree no pair is resolved: neither its ID nor the
// quantity's scale is checked (see triggerQtyScaled).
func encodeCreateOco(symbolID uint32, in models.CreateOcoInput, quantityScale int, pairFree bool, held *handlerHold) (req *triggersv1.CreateOcoRequest, err error) {
	// symbol_id is field 1 of the OCO, which the API validates first. A 0
	// breaks its uint32.gt, which answers ERROR_CODE_VALIDATION_ERROR: its
	// refusal is held, and a later refusal answers instead only with a
	// precise code of request validation (see answerAfterHeld).
	if symbolID == 0 && !pairFree {
		zeroSymbol := schemaError("triggers.create_oco requires a resolved non-zero symbol_id", "oco.symbol_id", "uint32.gt")
		defer func() { req, err = nil, answerAfterHeld(zeroSymbol, err) }()
	}
	// Field 2, side.
	side, err := ocoSide(in.Side)
	if err != nil {
		return nil, err
	}
	// Field 3, qty_scaled.
	qtyScaled, err := triggerQtyScaled(in.Qty, quantityScale, pairFree, in.Symbol, &symbolID)
	if stderrors.Is(err, refusalfault.ErrNotPositive) {
		return nil, contractRefusal(err, orderv1.ErrorCode_ERROR_CODE_TRIGGER_QTY_INVALID, &triggersv1.CreateOcoRequest{}, "oco.qty_scaled", "int64.gt")
	}
	if err != nil {
		// The code a standalone trigger's quantity answers, as the API
		// answers an OCO's.
		return nil, coded(tooPreciseAt(err, "oco.qty_scaled"), orderv1.ErrorCode_ERROR_CODE_TRIGGER_QTY_INVALID)
	}
	intent := &triggersv1.OcoIntent{SymbolId: symbolID, Side: side, QtyScaled: qtyScaled}
	// Field 4, self_trade_prevention_mode. The contract does not support
	// DECREMENT on an OCO (STP_MODE_NOT_ALLOWED): the schema allows it, the
	// handler refuses it.
	if intent.SelfTradePreventionMode, err = ocoSTPMode(in.SelfTradePreventionMode); err != nil {
		return nil, err
	}
	if intent.SelfTradePreventionMode == orderv1.SelfTradePreventionMode_DECREMENT {
		held.keep(handlerCheck(refusal(orderv1.ErrorCode_ERROR_CODE_STP_MODE_NOT_ALLOWED, ocoSTPMessage)))
	}
	// Field 5, client_list_id.
	if in.ClientListID != nil {
		if intent.ClientListId, err = ValidateClientListID(*in.ClientListID); err != nil {
			return nil, ClientListIDRefusal(err, &triggersv1.CreateOcoRequest{}, "oco.client_list_id", *in.ClientListID)
		}
	} else {
		intent.ClientListId = newTriggerRequestID()
	}
	// Fields 6 and 7, the legs.
	if intent.TakeProfit, err = ocoLegToProto(in.TakeProfit, "take_profit", in.Symbol); err != nil && !held.keep(err) {
		return nil, err
	}
	if intent.StopLoss, err = ocoLegToProto(in.StopLoss, "stop_loss", in.Symbol); err != nil && !held.keep(err) {
		return nil, err
	}
	req = &triggersv1.CreateOcoRequest{Oco: intent}
	return req, nil
}

// ClientListIDRefusal is err, ValidateClientListID's refusal of value, with
// the violation the API's request validation reports for it at path of req:
// the first rule of that field value breaks (localrefusal.StringRule's), or
// its pattern when the field has only a pattern. Any other error, or one that
// already names a violation, is returned as it is.
func ClientListIDRefusal(err error, req proto.Message, path, value string) error {
	var validation *errors.ValidationError
	if !stderrors.As(err, &validation) || len(validation.Violations) > 0 {
		return err
	}
	rule := localrefusal.StringRule(value, clientIDMaxLen)
	if _, _, ok := protorule.Violation(req, path, rule); !ok {
		rule = "string.pattern"
	}
	return localrefusal.Contract(orderv1.ErrorCode_ERROR_CODE_CLIENT_LIST_ID_INVALID, validation.Msg, req, path, rule)
}

// ValidateClientListID checks a client OCO ID as the contract does, with the
// client order ID rule: 1 to 36 ASCII letters, digits, ".", "_", ":", "/" or
// "-". It is sent unchanged, never trimmed, so an ID with surrounding spaces
// is refused like any other character outside the set, and an empty one is
// refused, never read as absent. A refusal is an *errors.ValidationError
// whose Code is ERROR_CODE_CLIENT_LIST_ID_INVALID, the code the API answers.
func ValidateClientListID(value string) (string, error) {
	if strings.TrimSpace(value) != value && strings.TrimSpace(value) != "" {
		return "", coded(&errors.ValidationError{Msg: "client_list_id contains invalid characters; allowed: A-Z a-z 0-9 . _ : / -"}, orderv1.ErrorCode_ERROR_CODE_CLIENT_LIST_ID_INVALID)
	}
	id, err := validateCorrelationID(value, "client_list_id", clientIDMaxLen)
	if err != nil {
		return "", coded(err, orderv1.ErrorCode_ERROR_CODE_CLIENT_LIST_ID_INVALID)
	}
	return id, nil
}

func ocoLegToProto(leg models.RiskLegInput, fieldName, symbol string) (*triggersv1.OcoLeg, error) {
	// A leg's prices are refused with the codes the API answers for an OCO:
	// ERROR_CODE_TRIGGER_PRICE_INVALID and ERROR_CODE_BAD_PRICE.
	if _, err := positivePriceTicks(leg.TriggerPrice, fieldName+".trigger_price", symbol); stderrors.Is(err, refusalfault.ErrNotPositive) {
		return nil, contractRefusal(err, orderv1.ErrorCode_ERROR_CODE_TRIGGER_PRICE_INVALID, &triggersv1.CreateOcoRequest{}, "oco."+fieldName+".trigger_price_ticks", "int64.gt")
	} else if err != nil {
		return nil, coded(tooPreciseAt(err, "oco."+fieldName+".trigger_price_ticks"), orderv1.ErrorCode_ERROR_CODE_TRIGGER_PRICE_INVALID)
	}
	if leg.LimitPrice != nil {
		if _, err := positivePriceTicks(*leg.LimitPrice, fieldName+".limit_price", symbol); stderrors.Is(err, refusalfault.ErrNotPositive) {
			return nil, contractRefusal(err, orderv1.ErrorCode_ERROR_CODE_BAD_PRICE, &triggersv1.CreateOcoRequest{}, "oco."+fieldName+".child.limit_gtc.price_ticks", "int64.gt")
		} else if err != nil {
			return nil, coded(tooPreciseAt(err, "oco."+fieldName+".child.limit_gtc.price_ticks"), orderv1.ErrorCode_ERROR_CODE_BAD_PRICE)
		}
	}
	ticks, source, child, err := riskLegToProto(leg, fieldName, symbol, true, nil)
	if err != nil {
		return nil, err
	}
	if source == orderv1.TriggerPriceSource_MARK_PRICE {
		// The contract does not support MARK_PRICE on an OCO leg. The schema
		// allows it: the handler refuses it.
		return nil, handlerCheck(refusal(orderv1.ErrorCode_ERROR_CODE_TRIGGER_PRICE_SOURCE_UNSUPPORTED, fieldName+".trigger_price_source of an OCO leg must be last or index; mark is not supported on an OCO"))
	}
	return &triggersv1.OcoLeg{TriggerPriceTicks: ticks, Child: child, TriggerPriceSource: source}, nil
}

// BatchCancelTriggersToProto encodes a batch trigger cancel of 1 to
// MaxBatchCancelTriggers distinct trigger IDs. A request ID is generated when
// requestID is nil or empty. A sub-account ID that decodes to 0 is refused
// with ERROR_CODE_INVALID_ARGUMENT.
func BatchCancelTriggersToProto(triggerIDs []string, subAccountID *string, requestID *string) (*triggersv1.BatchCancelTriggersRequest, error) {
	if err := batchTooLarge("triggers.batch_cancel", len(triggerIDs), MaxBatchCancelTriggers); err != nil {
		return nil, err
	}
	// The API checks the sub-account in its handler, after the request's
	// schema: a sub-account of 0 is refused after request_id and
	// trigger_ids.
	subaccountID, subaccountErr := ParseOptionalSubaccountID(subAccountID)
	if subaccountErr != nil && !stderrors.Is(subaccountErr, refusalfault.ErrZeroID) {
		return nil, subaccountErr
	}
	resolvedRequestID, err := writeRequestID(requestID, "batch-cancel-triggers")
	if err != nil {
		return nil, err
	}
	if err := emptyBatch("triggers.batch_cancel", "trigger_ids", "repeated.min_items", len(triggerIDs)); err != nil {
		return nil, err
	}
	req := &triggersv1.BatchCancelTriggersRequest{RequestId: resolvedRequestID, SubaccountId: subaccountID, TriggerIds: make([]uint64, 0, len(triggerIDs))}
	seen := make(map[uint64]struct{}, len(triggerIDs))
	for i, raw := range triggerIDs {
		id, err := ParseFieldID(req, "trigger_ids", raw, "trigger_id")
		if err != nil {
			return nil, localrefusal.ZeroID(err, fmt.Sprintf("trigger_ids[%d]", i), "fixed64.gt")
		}
		if _, dup := seen[id]; dup {
			return nil, &errors.ValidationError{Msg: "triggers.batch_cancel trigger IDs must be distinct: " + raw + " is repeated"}
		}
		seen[id] = struct{}{}
		req.TriggerIds = append(req.TriggerIds, id)
	}
	if subaccountErr != nil {
		// An explicit sub-account of 0 names no sub-account.
		return nil, coded(subaccountErr, orderv1.ErrorCode_ERROR_CODE_INVALID_ARGUMENT)
	}
	return req, nil
}

// MaxCancelAllTriggerSymbols and MaxCancelAllTriggerTypes are the contract's
// limits of distinct symbol IDs and trigger types per CancelAllTriggers
// request.
var (
	MaxCancelAllTriggerSymbols = contractMaxRepeated(&triggersv1.CancelAllTriggersRequest{}, "symbol_ids")
	MaxCancelAllTriggerTypes   = contractMaxRepeated(&triggersv1.CancelAllTriggersRequest{}, "trigger_types")
)

// CancelAllTriggersToProto encodes a cancel-all of triggers. Empty symbolIDs
// match every symbol, a nil side matches both sides and empty triggerTypes
// (stop_loss, take_profit, trailing_stop, twap or ladder) match every type;
// repeated symbol IDs and types are sent once. A supplied requestID is sent
// exactly as given (see ExactRequestID): an empty, padded or otherwise
// malformed one is refused. One is generated only when requestID is nil.
func CancelAllTriggersToProto(subAccountID *string, symbolIDs []uint32, side *string, triggerTypes []string, dryRun bool, requestID *string) (*triggersv1.CancelAllTriggersRequest, error) {
	sub, zero, err := writeSubaccount(subAccountID)
	if err != nil {
		return nil, err
	}
	req, err := cancelAllTriggersToProto(symbolIDs, side, triggerTypes, dryRun, requestID)
	if err := subaccountInPlace(err, zero); err != nil {
		return nil, err
	}
	req.SubaccountId = sub
	return req, nil
}

// cancelAllTriggersToProto is CancelAllTriggersToProto without the sub-account.
func cancelAllTriggersToProto(symbolIDs []uint32, side *string, triggerTypes []string, dryRun bool, requestID *string) (*triggersv1.CancelAllTriggersRequest, error) {
	req := &triggersv1.CancelAllTriggersRequest{DryRun: dryRun}
	seenSymbols := make(map[uint32]struct{}, len(symbolIDs))
	for _, id := range symbolIDs {
		if id == 0 {
			return nil, &errors.ValidationError{Msg: "triggers.cancel_all symbol_ids must be positive"}
		}
		if _, dup := seenSymbols[id]; dup {
			continue
		}
		seenSymbols[id] = struct{}{}
		req.SymbolIds = append(req.SymbolIds, id)
	}
	if len(req.SymbolIds) > MaxCancelAllTriggerSymbols {
		return nil, fieldRefusal(orderv1.ErrorCode_ERROR_CODE_CANCEL_SCOPE_TOO_LARGE, fmt.Sprintf("triggers.cancel_all accepts at most %d symbol_ids", MaxCancelAllTriggerSymbols), "symbol_ids", "repeated.max_items")
	}
	if side != nil {
		value, ok := orderSideToProto[strings.ToLower(strings.TrimSpace(*side))]
		if !ok {
			return nil, refusal(orderv1.ErrorCode_ERROR_CODE_INVALID_SIDE, "side must be buy or sell")
		}
		req.Side = value
	}
	var err error
	// The fields are checked in the order the API validates them in:
	// symbol_ids, side, request_id, then trigger_types. A supplied request
	// ID is sent exactly as given or refused, never trimmed or replaced, so
	// a retry replays the first cancel.
	resolvedRequestID, err := exactOrGeneratedRequestID(requestID, "cancel-all-triggers")
	if err != nil {
		return nil, err
	}
	req.RequestId = resolvedRequestID
	seenTypes := make(map[triggersv1.TriggerType]struct{}, len(triggerTypes))
	for _, label := range triggerTypes {
		value, err := TriggerTypeFromLabel(label)
		if err != nil {
			return nil, err
		}
		if _, dup := seenTypes[value]; dup {
			continue
		}
		seenTypes[value] = struct{}{}
		req.TriggerTypes = append(req.TriggerTypes, value)
	}
	if len(req.TriggerTypes) > MaxCancelAllTriggerTypes {
		return nil, schemaError(fmt.Sprintf("triggers.cancel_all accepts at most %d trigger_types", MaxCancelAllTriggerTypes), "trigger_types", "repeated.max_items")
	}
	return req, nil
}

func newTriggerRequestID() string {
	var b [6]byte
	_, _ = rand.Read(b[:])
	return fmt.Sprintf("trg-%s", hex.EncodeToString(b[:]))
}

// coded gives a trigger refusal the SDK makes before sending the code the API
// answers for the same mistake, so a refusal reads alike either way. A
// refusal that already carries a code keeps it.
// tooPreciseAt names path, with the grid rule, on err when it refuses a value
// more precise than the pair takes (ERROR_CODE_PRICE_TICK_SIZE or
// ERROR_CODE_QTY_STEP_SIZE), as an order's refusal names its field. Any other
// error, nil included, is returned as it is.
func tooPreciseAt(err error, path string) error {
	if grid := gridField(err, orderv1.ErrorCode_ERROR_CODE_PRICE_TICK_SIZE, path, "tick_size"); grid != nil {
		return grid
	}
	if grid := gridField(err, orderv1.ErrorCode_ERROR_CODE_QTY_STEP_SIZE, path, "step_size"); grid != nil {
		return grid
	}
	return err
}

// childLimitField is the limit execution field a stop-loss or take-profit
// child with tif is sent under.
func childLimitField(tif string) string {
	switch strings.ToLower(tif) {
	case "ioc", "fok":
		return "limit_" + strings.ToLower(tif)
	}
	return "limit_gtc"
}

func coded(err error, code orderv1.ErrorCode) error {
	validation, ok := err.(*errors.ValidationError)
	if !ok || validation.Code != "" {
		return err
	}
	copied := *validation
	copied.Code = code.String()
	return &copied
}

// feeAssetNotAllowed refuses a fee asset the contract's fee-asset rule refuses,
// with the code the API answers for it.
func feeAssetNotAllowed(msg string) error {
	return fieldRefusal(orderv1.ErrorCode_ERROR_CODE_FEE_ASSET_NOT_ALLOWED, msg, "trigger.fee_asset", "sell_quote_only")
}

// clientTriggerIDMaxBytes is the contract's max_bytes on
// TriggerIntent.client_trigger_id: 1 to 36 bytes of UTF-8 without NUL (U+0000).
var clientTriggerIDMaxBytes = contractFieldRules(&triggersv1.TriggerIntent{}, "client_trigger_id").GetString().GetMaxBytes()

// ValidateClientTriggerID returns a client trigger ID filter as sent, or
// the *errors.ValidationError with ERROR_CODE_CLIENT_TRIGGER_ID_INVALID a
// create refuses it with.
func ValidateClientTriggerID(id string) (string, error) {
	if err := checkClientTriggerID(id); err != nil {
		return "", err
	}
	return id, nil
}

// checkClientTriggerID refuses a client trigger ID the contract refuses:
// empty, not UTF-8, longer than clientTriggerIDMaxBytes bytes, or holding a
// NUL (U+0000). It is sent unchanged.
func checkClientTriggerID(id string) error {
	if id == "" || !utf8.ValidString(id) || uint64(len(id)) > clientTriggerIDMaxBytes || strings.ContainsRune(id, 0) {
		return &errors.ValidationError{
			Msg:  fmt.Sprintf("client_trigger_id must be 1 to %d bytes of UTF-8", clientTriggerIDMaxBytes),
			Code: ordercode.Name(orderv1.ErrorCode_ERROR_CODE_CLIENT_TRIGGER_ID_INVALID),
		}
	}
	return nil
}
