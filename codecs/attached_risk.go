package codecs

import (
	"strings"

	"github.com/Fabric-Labs/polyester-sdk-go/errors"
	orderv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/orders/v1"
	"github.com/Fabric-Labs/polyester-sdk-go/internal/refusalfault"
	"github.com/Fabric-Labs/polyester-sdk-go/models"
)

// RiskPolicyToProto encodes a typed attached-risk input onto the RiskPolicy
// wire used by order create, modify, and batch replace. A nil input encodes
// to nil. fieldName prefixes validation messages.
//
// The legs are checked in the order their fields are declared, which is the
// order the API checks them in on every path: the take profit, then the
// stop-loss or trailing stop. A leg's trigger price, then its child, then
// its trigger price source; a trailing stop's distance, slippage cap,
// activation price, trigger price source, then its maximum price. A mistake
// the API checks after them (a cap of 10000, a maximum below the activation
// price) answers last.
func RiskPolicyToProto(in *models.AttachedRiskInput, fieldName, symbol string) (*orderv1.RiskPolicy, error) {
	return riskPolicyToProto(in, fieldName, symbol, refuseItemMistakes)
}

// riskPolicyToProto is RiskPolicyToProto refusing the mistakes mode names:
// with sendCreateItemMistakes, a batch create item's risk is sent as written
// unless the wire can't carry it (two stop legs, two distances or two
// slippage caps, a malformed price or an unknown trigger price source) or
// would carry it as something else: a risk with no leg is no risk on the
// wire, and an activation price of 0 none. Its encoder refuses a trailing
// maximum of 0 unless the parent buys (trailingNoMaximumError).
func riskPolicyToProto(in *models.AttachedRiskInput, fieldName, symbol string, mode itemChecks) (*orderv1.RiskPolicy, error) {
	_, onOrder := orderRiskPath(fieldName, "")
	checks := &orderChecks{mode: mode, request: !onOrder}
	policy, err := encodeRiskPolicy(in, fieldName, symbol, checks)
	if err != nil {
		return nil, checks.answer(err)
	}
	if held := checks.settle(); held != nil {
		return nil, held
	}
	return policy, nil
}

// encodeRiskPolicy is riskPolicyToProto's encoding, with the refusals the
// API answers after a precise one held in checks.
func encodeRiskPolicy(in *models.AttachedRiskInput, fieldName, symbol string, checks *orderChecks) (*orderv1.RiskPolicy, error) {
	if in == nil {
		return nil, nil
	}
	refuse := checks.refuses()
	if in.StopLoss != nil && in.TrailingStop != nil {
		return nil, &errors.ValidationError{Msg: fieldName + " allows at most one of stop_loss or trailing_stop"}
	}
	hasStop := in.StopLoss != nil || in.TrailingStop != nil
	if in.TakeProfit == nil && !hasStop {
		msg := fieldName + " requires take_profit and/or a stop leg"
		// A modify's or a batch item's new_attached_risk, whose path a whole
		// batch request names under the item's index.
		if fieldName == "new_attached_risk" || strings.HasSuffix(fieldName, ".new_attached_risk") {
			msg += "; to remove the order's attached risk, set ClearAttachedRisk instead"
		}
		return nil, &errors.ValidationError{Msg: msg}
	}
	if in.OCO && (in.TakeProfit == nil || !hasStop) && refuse {
		path, rule := ocoShapeRule(fieldName)
		refused := schemaError(fieldName+".oco requires take_profit and exactly one stop leg (stop_loss or trailing_stop)", path, rule)
		// An order's one order check, and a modify's or batch replace's
		// request validation, answer its OCO shape after a leg's mistake
		// with a precise code.
		checks.holdShape(refused)
	}
	policy := &orderv1.RiskPolicy{Oco: in.OCO}
	if in.TakeProfit != nil {
		ticks, source, child, err := riskLegToProto(*in.TakeProfit, fieldName+".take_profit", symbol, refuse, checks)
		if err != nil {
			return nil, err
		}
		policy.TakeProfit = &orderv1.TakeProfitPolicy{TriggerPriceTicks: ticks, TriggerPriceSource: source, Child: child}
	}
	if in.StopLoss != nil {
		ticks, source, child, err := riskLegToProto(*in.StopLoss, fieldName+".stop_loss", symbol, refuse, checks)
		if err != nil {
			return nil, err
		}
		policy.StopLeg = &orderv1.RiskPolicy_StopLoss{StopLoss: &orderv1.StopLossPolicy{TriggerPriceTicks: ticks, TriggerPriceSource: source, Child: child}}
	}
	if in.TrailingStop != nil {
		trailing, err := trailingStopToProto(*in.TrailingStop, fieldName+".trailing_stop", symbol, checks)
		if err != nil {
			return nil, err
		}
		policy.StopLeg = &orderv1.RiskPolicy_TrailingStop{TrailingStop: trailing}
	}
	return policy, nil
}

// ocoShapeRule is the field path and rule ID the API answers for the attached
// risk fieldName marked oco without a take profit and exactly one stop leg.
// Create and batch create answer the handler's oco_legs on the field oco
// (order.attached_risk.oco); a modify or batch replace answers the
// protovalidate rule of RiskPolicy on the risk itself (new_attached_risk).
func ocoShapeRule(fieldName string) (path, rule string) {
	if fieldName == "attached_risk" {
		return "order.attached_risk.oco", "oco_legs"
	}
	return fieldName, "risk_policy.oco_requires_tp_and_one_stop"
}

// orderRiskPath is the request path of field of the attached risk leg
// fieldName ("attached_risk.take_profit") of an order (create, preview,
// batch create), whose one order check names it, and false for a modify's or
// batch replace's new_attached_risk, whose refusals name no field.
func orderRiskPath(fieldName, field string) (string, bool) {
	if !strings.HasPrefix(fieldName, "attached_risk.") {
		return "", false
	}
	return "order." + fieldName + "." + field, true
}

// riskRefusal codes err, a refusal of the attached risk leg fieldName's
// field, with code. A value that is not positive also names the field: on an
// order with the rule ID the order check answers, positive; on a modify or
// batch replace item with the contract's int64.gt, which its request
// validation answers.
func riskRefusal(err error, code orderv1.ErrorCode, fieldName, field string) error {
	if path, ok := orderRiskPath(fieldName, field); ok {
		err = codedNotPositive(err, code, path)
	} else {
		err = notPositiveField(err, code, fieldName+"."+field, "int64.gt")
	}
	return coded(err, code)
}

// riskLegToProto encodes an attached take-profit or stop-loss leg: its
// trigger price, then its child (a limit child's price), then its trigger
// price source. With refuse false (a batch create item) a price that is not
// positive is sent as written, for the API to answer on the item.
//
// With checks (an order's or a modify's attached risk, not an OCO's leg) a
// price finer than a tick is held with the violation the API answers for a
// price off the pair's tick (holdLegGrid).
func riskLegToProto(leg models.RiskLegInput, fieldName, symbol string, refuse bool, checks *orderChecks) (int64, orderv1.TriggerPriceSource, *orderv1.RiskExecution, error) {
	// A leg's prices are refused with the codes the Orders API answers for
	// them: ERROR_CODE_TRIGGER_PRICE_INVALID and ERROR_CODE_BAD_PRICE.
	trigger, err := positiveOrSentPriceTicks(leg.TriggerPrice, fieldName+".trigger_price", symbol, refuse)
	if err != nil {
		if !holdLegGrid(checks, err, fieldName, "trigger_price_ticks") {
			return 0, 0, nil, riskRefusal(err, orderv1.ErrorCode_ERROR_CODE_TRIGGER_PRICE_INVALID, fieldName, "trigger_price_ticks")
		}
		trigger = gridPlaceholder
	} else if trigger <= 0 {
		// Sent as written, for the API to answer on the item.
		keepSentLeg(checks, orderv1.ErrorCode_ERROR_CODE_TRIGGER_PRICE_INVALID, fieldName, "trigger_price", "trigger_price_ticks")
	}
	child := &orderv1.RiskExecution{Execution: &orderv1.RiskExecution_MarketIoc{MarketIoc: &orderv1.RiskMarketIoc{}}}
	if leg.LimitPrice != nil {
		limit, err := positiveOrSentPriceTicks(*leg.LimitPrice, fieldName+".limit_price", symbol, refuse)
		if err != nil {
			if !holdLegGrid(checks, err, fieldName, "child.limit_gtc.price_ticks") {
				return 0, 0, nil, riskRefusal(err, orderv1.ErrorCode_ERROR_CODE_BAD_PRICE, fieldName, "child.limit_gtc.price_ticks")
			}
			limit = gridPlaceholder
		} else if limit <= 0 {
			// Sent as written, for the API to answer on the item.
			keepSentLeg(checks, orderv1.ErrorCode_ERROR_CODE_BAD_PRICE, fieldName, "limit_price", "child.limit_gtc.price_ticks")
		}
		child = &orderv1.RiskExecution{Execution: &orderv1.RiskExecution_LimitGtc{LimitGtc: &orderv1.RiskLimitGtc{PriceTicks: limit}}}
	}
	source, err := triggerPriceSourceToProto(leg.TriggerPriceSource, fieldName+".trigger_price_source")
	if err != nil {
		if path, ok := orderRiskPath(fieldName, "trigger_price_source"); ok {
			err = atField(err, path, "defined_only")
		}
		return 0, 0, nil, err
	}
	return trigger, source, child, nil
}

// trailingStopToProto encodes an attached trailing stop, refusing its
// distance, slippage cap and activation price with the codes a standalone
// trailing stop answers for the same mistake, as the API answers them on
// every transport. Its fields are checked in the order they are declared:
// the distance, the slippage cap, the activation price, the trigger price
// source, then the maximum price. A cap of 10000, a maximum below the
// activation price and, on a modify, a maximum of 0, which the API refuses
// after them, are held in checks.
//
// checks' mode names the mistakes it sends instead: with
// sendReplaceItemMistakes no distance and a 10000 bps slippage cap, and with
// sendCreateItemMistakes every one but two distances or two slippage caps,
// which the wire can't carry, a malformed price or trigger price source, and
// an activation price of 0, which the wire reads as none. Its maximum of 0
// goes as none, for the item's encoder to refuse unless the parent buys.
func trailingStopToProto(in models.TrailingStopInput, fieldName, symbol string, checks *orderChecks) (*orderv1.TrailingStopPolicy, error) {
	refuse := checks.refuses()
	path := func(field string) string {
		path, _ := orderRiskPath(fieldName, field)
		return path
	}
	_, onOrder := orderRiskPath(fieldName, "")
	noDistance := in.DistanceTicks == nil && in.DistanceBps == nil
	bothDistances := in.DistanceTicks != nil && in.DistanceBps != nil
	if bothDistances || (noDistance && checks.mode == refuseItemMistakes) {
		msg := fieldName + " requires exactly one of distance_ticks or distance_bps"
		switch {
		case bothDistances:
			// Both can't be put on the wire: the distance is a oneof.
			return nil, &errors.ValidationError{Msg: msg}
		case onOrder:
			return nil, fieldRefusal(orderv1.ErrorCode_ERROR_CODE_TRAILING_DISTANCE_INVALID, msg, path("trailing_distance"), "required")
		}
		return nil, refusal(orderv1.ErrorCode_ERROR_CODE_TRAILING_DISTANCE_INVALID, msg)
	}
	out := &orderv1.TrailingStopPolicy{}
	switch {
	case in.DistanceTicks != nil:
		if *in.DistanceTicks <= 0 {
			const code = orderv1.ErrorCode_ERROR_CODE_TRAILING_DISTANCE_INVALID
			msg := fieldName + ".distance_ticks must be positive"
			switch {
			case onOrder && !refuse:
				// Sent as written, for the API to answer on the item.
				checks.keepSent(fieldRefusal(code, msg, path("trailing_distance_ticks"), "positive"))
			case onOrder:
				return nil, fieldRefusal(code, msg, path("trailing_distance_ticks"), "positive")
			case refuse:
				return nil, fieldRefusal(code, msg, fieldName+".trailing_distance_ticks", "int64.gt")
			}
		}
		out.TrailingDistance = &orderv1.TrailingStopPolicy_TrailingDistanceTicks{TrailingDistanceTicks: *in.DistanceTicks}
	case in.DistanceBps != nil:
		if err := validateBps(fieldName+".distance_bps", *in.DistanceBps, false); err != nil {
			switch {
			case onOrder && !refuse:
				// Sent as written, for the API to answer on the item.
				checks.keepSent(codedField(err, orderv1.ErrorCode_ERROR_CODE_TRAILING_DISTANCE_INVALID, path("trailing_distance_bps"), "range"))
			case onOrder:
				return nil, codedField(err, orderv1.ErrorCode_ERROR_CODE_TRAILING_DISTANCE_INVALID, path("trailing_distance_bps"), "range")
			case refuse:
				return nil, codedField(err, orderv1.ErrorCode_ERROR_CODE_TRAILING_DISTANCE_INVALID, fieldName+".trailing_distance_bps", "int32.gt")
			}
		}
		out.TrailingDistance = &orderv1.TrailingStopPolicy_TrailingDistanceBps{TrailingDistanceBps: *in.DistanceBps}
	}
	if in.MaxSlippageTicks != nil && in.MaxSlippageBps != nil {
		return nil, refusal(orderv1.ErrorCode_ERROR_CODE_SLIPPAGE_BOUNDS_CONFLICT, fieldName+" allows at most one of max_slippage_ticks or max_slippage_bps")
	}
	if in.MaxSlippageTicks != nil {
		if *in.MaxSlippageTicks <= 0 && refuse {
			const code = orderv1.ErrorCode_ERROR_CODE_SLIPPAGE_TICKS_INVALID
			msg := fieldName + ".max_slippage_ticks must be positive"
			if onOrder {
				return nil, fieldRefusal(code, msg, path("max_slippage_ticks"), "positive")
			}
			return nil, fieldRefusal(code, msg, fieldName+".max_slippage_ticks", "int64.gt")
		}
		out.MaxSlippage = &orderv1.TrailingStopPolicy_MaxSlippageTicks{MaxSlippageTicks: *in.MaxSlippageTicks}
	}
	if in.MaxSlippageBps != nil {
		// An attached trailing stop takes no 100% cap on either parent side.
		// A batch replace item's 10000, which the schema allows, is sent:
		// the API answers it on the item.
		sent := !refuse || (*in.MaxSlippageBps == MaxSlippageBpsLimit && checks.mode == sendReplaceItemMistakes)
		err := validateBpsAtMost(fieldName+".max_slippage_bps", *in.MaxSlippageBps, false, MaxSellingSlippageBps)
		if err != nil && !sent {
			// Not positive: SLIPPAGE_BPS_INVALID; above 10000:
			// MAX_SLIPPAGE_INVALID; 10000, which the API refuses after its
			// order check: MAX_SLIPPAGE_INVALID, held.
			code := orderv1.ErrorCode_ERROR_CODE_MAX_SLIPPAGE_INVALID
			if *in.MaxSlippageBps < 1 {
				code = orderv1.ErrorCode_ERROR_CODE_SLIPPAGE_BPS_INVALID
			}
			switch {
			case *in.MaxSlippageBps == MaxSlippageBpsLimit:
				checks.keep(handlerCheck(coded(err, code)))
			case onOrder:
				return nil, codedField(err, code, path("max_slippage_bps"), "range")
			default:
				return nil, codedField(err, code, fieldName+".max_slippage_bps", "int32.gt")
			}
		} else {
			out.MaxSlippage = &orderv1.TrailingStopPolicy_MaxSlippageBps{MaxSlippageBps: *in.MaxSlippageBps}
		}
	}
	if in.ActivationPrice != nil && in.ActivationPrice.IsSet() {
		ticks, err := positivePriceTicks(*in.ActivationPrice, fieldName+".activation_price", symbol)
		if err != nil && holdLegGrid(checks, err, fieldName, "activation_price_ticks") {
			ticks, err = gridPlaceholder, nil
		}
		if err != nil && onOrder && negativeAmount(*in.ActivationPrice, "activation_price") != nil {
			// A signed decimal can't be put on the wire.
			return nil, fieldRefusal(orderv1.ErrorCode_ERROR_CODE_TRIGGER_ACTIVATION_PRICE_INVALID, fieldName+".activation_price must be non-negative", path("activation_price_ticks"), "non_negative")
		}
		if err != nil {
			// A batch create item's negative one is the API's to answer on
			// the item; 0 would go as no activation price at all.
			sent, sentErr := orderPriceTicks(*in.ActivationPrice, fieldName+".activation_price", symbol)
			if refuse || sentErr != nil || sent == 0 {
				return nil, coded(err, orderv1.ErrorCode_ERROR_CODE_TRIGGER_ACTIVATION_PRICE_INVALID)
			}
			ticks = sent
		}
		out.ActivationPriceTicks = ticks
	}
	source, err := triggerPriceSourceToProto(in.TriggerPriceSource, fieldName+".trigger_price_source")
	if err != nil {
		if onOrder {
			err = atField(err, path("trigger_price_source"), "defined_only")
		}
		return nil, err
	}
	out.TriggerPriceSource = source
	if in.LimitPrice != nil && in.LimitPrice.IsSet() {
		if onOrder && negativeAmount(*in.LimitPrice, "limit_price") != nil {
			// A signed decimal can't be put on the wire.
			return nil, fieldRefusal(orderv1.ErrorCode_ERROR_CODE_BAD_PRICE, fieldName+".limit_price must be positive", path("limit_price_ticks"), "positive")
		}
		ticks, err := orderPriceTicks(*in.LimitPrice, fieldName+".limit_price", symbol)
		if err != nil && !holdLegGrid(checks, err, fieldName, "limit_price_ticks") {
			return nil, err
		}
		switch {
		case err != nil:
			// Finer than a tick: held, refused after the order check.
			out.LimitPriceTicks = gridPlaceholder
		case !refuse:
			// A batch create item's maximum of 0 goes as no maximum, which
			// its encoder refuses unless the parent buys.
			out.LimitPriceTicks = ticks
		case ticks == 0 && onOrder:
			// A zero maximum is no maximum on the wire. Where the parent's
			// side is known (create, preview, batch create) the side rule
			// then decides: a selling parent needs one
			// (TRIGGER_BUY_REQUIRES_LIMIT, buy_required).
		case ticks <= 0:
			// Modify and batch replace don't know the parent's side. Name both
			// sides of the contract's rule instead of a bare positivity check.
			refused := trailingLimitError(fieldName, orderv1.ErrorCode_ERROR_CODE_TRIGGER_BUY_REQUIRES_LIMIT, "buy_required",
				fieldName+".limit_price must be positive: it is the maximum price the buy-back pays, required when the parent order sells; leave it unset when the parent order buys")
			// 0 is no maximum on the wire, which the handler refuses; a
			// negative one, the schema.
			if ticks != 0 {
				return nil, refused
			}
			checks.keep(handlerCheck(refused))
		default:
			out.LimitPriceTicks = ticks
			if out.ActivationPriceTicks > ticks {
				refused := trailingLimitError(fieldName, orderv1.ErrorCode_ERROR_CODE_BAD_PRICE, "buy_at_least_activation",
					fieldName+".limit_price must be at least activation_price")
				// An order's API checks it with the pair's grid, after the
				// legs' ticks and before the quantity's step; a modify's
				// handler, after its request's fields.
				// A batch replace's handler, with each item's shape, before
				// any item's grid.
				if onOrder {
					checks.keepGrid(refused, gridTrailingMaximum)
				} else {
					checks.keep(handlerCheck(refusalfault.Mark(refused, refusalfault.ErrItemShape)))
				}
			}
		}
	}
	return out, nil
}

// holdLegGrid holds err, the refusal of the attached risk leg fieldName's
// price field finer than a tick, as the API answers a price off the pair's
// tick: PRICE_TICK_SIZE naming field with tick_size. On an order (create,
// preview, batch create) it is held with the pair's grid, after the order
// check; on a modify or batch replace, after the request's fields. It reports
// whether err was such a refusal; with checks nil (an OCO's leg) it holds
// nothing.
func holdLegGrid(checks *orderChecks, err error, fieldName, field string) bool {
	if checks == nil {
		return false
	}
	path, onOrder := orderRiskPath(fieldName, field)
	if !onOrder {
		path = fieldName + "." + field
	}
	grid := gridField(err, orderv1.ErrorCode_ERROR_CODE_PRICE_TICK_SIZE, path, "tick_size")
	if grid == nil {
		return false
	}
	if onOrder {
		checks.keepGrid(grid, gridLegPrice)
	} else {
		checks.keep(handlerCheck(grid))
	}
	return true
}

// keepSentLeg holds in checks (nil for an OCO's leg, which holds nothing) the
// refusal of an order's attached leg fieldName's price name, sent as written
// at field because it is not positive, as the API answers it on the item:
// code with the order check's rule positive.
func keepSentLeg(checks *orderChecks, code orderv1.ErrorCode, fieldName, name, field string) {
	path, onOrder := orderRiskPath(fieldName, field)
	if checks == nil || !onOrder {
		return
	}
	checks.keepSent(fieldRefusal(code, fieldName+"."+name+" must be positive", path, "positive"))
}

// positiveOrSentPriceTicks is positivePriceTicks, or with refuse false (a
// batch create item) orderPriceTicks: a price that is not positive is sent
// as written, for the API to answer on the item.
func positiveOrSentPriceTicks(in models.PriceInput, fieldName, symbol string, refuse bool) (int64, error) {
	if refuse {
		return positivePriceTicks(in, fieldName, symbol)
	}
	return orderPriceTicks(in, fieldName, symbol)
}

// positivePriceTicks resolves an order or trigger price as orderPriceTicks
// does and refuses one that is not positive, without a code: each caller
// codes the refusal for its field.
func positivePriceTicks(in models.PriceInput, fieldName, symbol string) (int64, error) {
	ticks, err := orderPriceTicks(in, fieldName, symbol)
	if err != nil {
		return 0, err
	}
	if ticks <= 0 {
		return 0, refusalfault.New(fieldName+" must be positive", refusalfault.ErrNotPositive)
	}
	return ticks, nil
}

// trailingNoMaximumError refuses a batch create item's attached trailing
// stop whose LimitPrice of 0 was encoded as no maximum, unless the parent
// buys. A buying parent's trailing stop sells and takes no maximum, so 0 goes
// as unset, as on a create. A selling parent's trailing stop buys back and
// needs one, and an item with no side may be either: the wire would carry
// another order than the one given, so neither is the API's to answer.
func trailingNoMaximumError(in *models.AttachedRiskInput, policy *orderv1.RiskPolicy, side orderv1.Side, fieldName string) error {
	if side == orderv1.Side_BUY || in == nil || in.TrailingStop == nil || in.TrailingStop.LimitPrice == nil ||
		!in.TrailingStop.LimitPrice.IsSet() || policy.GetTrailingStop().GetLimitPriceTicks() != 0 {
		return nil
	}
	fieldName += ".trailing_stop"
	return trailingLimitError(fieldName, orderv1.ErrorCode_ERROR_CODE_TRIGGER_BUY_REQUIRES_LIMIT, "buy_required",
		fieldName+".limit_price of 0 would be sent as no maximum: set the maximum price the buy-back pays when the parent order sells; leave it unset when the parent order buys")
}

// validateTrailingLimitForSide applies the parent-side rule of an attached
// trailing stop's buy-back limit: a sell parent's trailing stop buys back and
// needs its maximum price (ERROR_CODE_TRIGGER_BUY_REQUIRES_LIMIT), while a buy
// parent's sells with a market child and takes none
// (ERROR_CODE_TRAILING_LIMIT_PRICE_BUY_ONLY, as the API's order check
// answers it). The API's order check applies it
// last, after the attached risk's own fields. Paths that do not know the
// parent's side leave this rule to the server.
func validateTrailingLimitForSide(policy *orderv1.RiskPolicy, side orderv1.Side, fieldName string) error {
	trailing := policy.GetTrailingStop()
	if trailing == nil {
		return nil
	}
	switch {
	case side == orderv1.Side_SELL && trailing.GetLimitPriceTicks() == 0:
		return trailingLimitError(fieldName+".trailing_stop", orderv1.ErrorCode_ERROR_CODE_TRIGGER_BUY_REQUIRES_LIMIT, "buy_required",
			fieldName+".trailing_stop.limit_price is required when the parent order sells: the maximum price its buy-back pays")
	case side == orderv1.Side_BUY && trailing.GetLimitPriceTicks() != 0:
		return trailingLimitError(fieldName+".trailing_stop", orderv1.ErrorCode_ERROR_CODE_TRAILING_LIMIT_PRICE_BUY_ONLY, "sell_unset",
			fieldName+".trailing_stop.limit_price must be unset when the parent order buys")
	}
	return nil
}

// trailingLimitError refuses an attached trailing stop's buy-back maximum with
// code, naming its Connect field path and the rule ID.
// fieldName is "attached_risk.trailing_stop" (create, preview, batch create:
// the field sits under the request's order) or
// "new_attached_risk.trailing_stop" (modify, batch replace).
func trailingLimitError(fieldName string, code orderv1.ErrorCode, ruleID, msg string) error {
	path := fieldName + ".limit_price_ticks"
	if strings.HasPrefix(fieldName, "attached_risk.") {
		path = "order." + path
	}
	return fieldRefusal(code, msg, path, ruleID)
}

// ReplacementRiskPolicyToProto encodes the new_attached_risk of a modify or a
// batch replace item. With clear it is an empty RiskPolicy, which removes the
// order's take-profit, stop-loss and trailing-stop legs; clear with a non-nil
// newRisk is refused. Without clear, newRisk is encoded as RiskPolicyToProto
// does: nil leaves the legs unchanged, and an empty one is refused.
func ReplacementRiskPolicyToProto(newRisk *models.AttachedRiskInput, clear bool, symbol string) (*orderv1.RiskPolicy, error) {
	return replacementRiskPolicyToProto(newRisk, clear, symbol, "new_attached_risk", refuseItemMistakes)
}

// replacementRiskPolicyToProto is ReplacementRiskPolicyToProto with the
// field path refusals name: "new_attached_risk" for a modify or a single
// item, "items[i].new_attached_risk" for an item of a whole batch request.
// checks names the mistakes it sends for the API to answer on the item.
func replacementRiskPolicyToProto(newRisk *models.AttachedRiskInput, clear bool, symbol, riskField string, checks itemChecks) (*orderv1.RiskPolicy, error) {
	if !clear {
		return riskPolicyToProto(newRisk, riskField, symbol, checks)
	}
	if newRisk != nil {
		return nil, &errors.ValidationError{Msg: "set " + riskField + " or clear_attached_risk, not both"}
	}
	return &orderv1.RiskPolicy{}, nil
}
