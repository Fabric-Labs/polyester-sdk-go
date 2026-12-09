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
func RiskPolicyToProto(in *models.AttachedRiskInput, fieldName, symbol string) (*orderv1.RiskPolicy, error) {
	return riskPolicyToProto(in, fieldName, symbol, refuseItemMistakes)
}

// riskPolicyToProto is RiskPolicyToProto refusing the mistakes checks names:
// with sendCreateItemMistakes, a batch create item's risk is sent as written
// unless the wire can't carry it (two stop legs, two distances or two
// slippage caps, a malformed price or an unknown trigger price source) or
// would carry it as something else: a risk with no leg is no risk on the
// wire, and an activation price of 0 none.
func riskPolicyToProto(in *models.AttachedRiskInput, fieldName, symbol string, checks itemChecks) (*orderv1.RiskPolicy, error) {
	if in == nil {
		return nil, nil
	}
	refuse := checks != sendCreateItemMistakes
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
	// The OCO shape is checked before the legs, as the API checks it on
	// every path.
	if in.OCO && (in.TakeProfit == nil || !hasStop) && refuse {
		path, rule := ocoShapeRule(fieldName)
		return nil, schemaError(fieldName+".oco requires take_profit and exactly one stop leg (stop_loss or trailing_stop)", path, rule)
	}
	policy := &orderv1.RiskPolicy{Oco: in.OCO}
	if in.TakeProfit != nil {
		ticks, source, child, err := riskLegToProto(*in.TakeProfit, fieldName+".take_profit", symbol, refuse)
		if err != nil {
			return nil, err
		}
		policy.TakeProfit = &orderv1.TakeProfitPolicy{TriggerPriceTicks: ticks, TriggerPriceSource: source, Child: child}
	}
	if in.StopLoss != nil {
		ticks, source, child, err := riskLegToProto(*in.StopLoss, fieldName+".stop_loss", symbol, refuse)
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

// riskLegToProto encodes an attached take-profit or stop-loss leg. With
// refuse false (a batch create item) a price that is not positive is sent
// as written, for the API to answer on the item.
func riskLegToProto(leg models.RiskLegInput, fieldName, symbol string, refuse bool) (int64, orderv1.TriggerPriceSource, *orderv1.RiskExecution, error) {
	// A leg's prices are refused with the codes the Orders API answers for
	// them: ERROR_CODE_TRIGGER_PRICE_INVALID and ERROR_CODE_BAD_PRICE.
	trigger, err := positiveOrSentPriceTicks(leg.TriggerPrice, fieldName+".trigger_price", symbol, refuse)
	if err != nil {
		return 0, 0, nil, coded(err, orderv1.ErrorCode_ERROR_CODE_TRIGGER_PRICE_INVALID)
	}
	source, err := triggerPriceSourceToProto(leg.TriggerPriceSource, fieldName+".trigger_price_source")
	if err != nil {
		return 0, 0, nil, err
	}
	if leg.LimitPrice == nil {
		return trigger, source, &orderv1.RiskExecution{Execution: &orderv1.RiskExecution_MarketIoc{MarketIoc: &orderv1.RiskMarketIoc{}}}, nil
	}
	limit, err := positiveOrSentPriceTicks(*leg.LimitPrice, fieldName+".limit_price", symbol, refuse)
	if err != nil {
		return 0, 0, nil, coded(err, orderv1.ErrorCode_ERROR_CODE_BAD_PRICE)
	}
	return trigger, source, &orderv1.RiskExecution{Execution: &orderv1.RiskExecution_LimitGtc{LimitGtc: &orderv1.RiskLimitGtc{PriceTicks: limit}}}, nil
}

// trailingStopToProto encodes an attached trailing stop, refusing its
// distance, slippage cap and activation price with the codes a standalone
// trailing stop answers for the same mistake, as the API answers them on
// every transport. checks names the mistakes it sends instead: with
// sendReplaceItemMistakes no distance and a 10000 bps slippage cap, and with
// sendCreateItemMistakes every one but two distances or two slippage caps,
// which the wire can't carry, a malformed price or trigger price source, and
// an activation price of 0, which the wire reads as none.
func trailingStopToProto(in models.TrailingStopInput, fieldName, symbol string, checks itemChecks) (*orderv1.TrailingStopPolicy, error) {
	refuse := checks != sendCreateItemMistakes
	noDistance := in.DistanceTicks == nil && in.DistanceBps == nil
	bothDistances := in.DistanceTicks != nil && in.DistanceBps != nil
	if bothDistances || (noDistance && checks == refuseItemMistakes) {
		msg := fieldName + " requires exactly one of distance_ticks or distance_bps"
		if in.DistanceTicks == nil {
			return nil, refusal(orderv1.ErrorCode_ERROR_CODE_TRAILING_DISTANCE_INVALID, msg)
		}
		return nil, &errors.ValidationError{Msg: msg}
	}
	if in.MaxSlippageTicks != nil && in.MaxSlippageBps != nil {
		return nil, refusal(orderv1.ErrorCode_ERROR_CODE_SLIPPAGE_BOUNDS_CONFLICT, fieldName+" allows at most one of max_slippage_ticks or max_slippage_bps")
	}
	out := &orderv1.TrailingStopPolicy{}
	switch {
	case in.DistanceTicks != nil:
		if *in.DistanceTicks <= 0 && refuse {
			return nil, &errors.ValidationError{Msg: fieldName + ".distance_ticks must be positive", Code: orderv1.ErrorCode_ERROR_CODE_TRAILING_DISTANCE_INVALID.String()}
		}
		out.TrailingDistance = &orderv1.TrailingStopPolicy_TrailingDistanceTicks{TrailingDistanceTicks: *in.DistanceTicks}
	case in.DistanceBps != nil:
		if err := validateBps(fieldName+".distance_bps", *in.DistanceBps, false); err != nil && refuse {
			return nil, coded(err, orderv1.ErrorCode_ERROR_CODE_TRAILING_DISTANCE_INVALID)
		}
		out.TrailingDistance = &orderv1.TrailingStopPolicy_TrailingDistanceBps{TrailingDistanceBps: *in.DistanceBps}
	}
	if in.MaxSlippageTicks != nil {
		if *in.MaxSlippageTicks <= 0 && refuse {
			return nil, &errors.ValidationError{Msg: fieldName + ".max_slippage_ticks must be positive", Code: orderv1.ErrorCode_ERROR_CODE_SLIPPAGE_TICKS_INVALID.String()}
		}
		out.MaxSlippage = &orderv1.TrailingStopPolicy_MaxSlippageTicks{MaxSlippageTicks: *in.MaxSlippageTicks}
	}
	if in.MaxSlippageBps != nil {
		// An attached trailing stop takes no 100% cap on either parent side.
		// A batch replace item's 10000, which the schema allows, is sent:
		// the API answers it on the item.
		sent := !refuse || (*in.MaxSlippageBps == MaxSlippageBpsLimit && checks == sendReplaceItemMistakes)
		if err := validateBpsAtMost(fieldName+".max_slippage_bps", *in.MaxSlippageBps, false, MaxSellingSlippageBps); err != nil && !sent {
			// Not positive: SLIPPAGE_BPS_INVALID; 10000 or more:
			// MAX_SLIPPAGE_INVALID.
			switch {
			case *in.MaxSlippageBps < 1:
				return nil, coded(err, orderv1.ErrorCode_ERROR_CODE_SLIPPAGE_BPS_INVALID)
			case *in.MaxSlippageBps <= MaxSlippageBpsLimit:
				// The schema allows 10000: the handler refuses it.
				return nil, handlerCheck(coded(err, orderv1.ErrorCode_ERROR_CODE_MAX_SLIPPAGE_INVALID))
			}
			return nil, coded(err, orderv1.ErrorCode_ERROR_CODE_MAX_SLIPPAGE_INVALID)
		}
		out.MaxSlippage = &orderv1.TrailingStopPolicy_MaxSlippageBps{MaxSlippageBps: *in.MaxSlippageBps}
	}
	if in.ActivationPrice != nil && in.ActivationPrice.IsSet() {
		ticks, err := positivePriceTicks(*in.ActivationPrice, fieldName+".activation_price", symbol)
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
	if in.LimitPrice != nil && in.LimitPrice.IsSet() {
		ticks, err := orderPriceTicks(*in.LimitPrice, fieldName+".limit_price", symbol)
		if err != nil {
			return nil, err
		}
		// A zero maximum is no maximum on the wire. Where the parent's side is
		// known (create, preview, batch create) the side rule then decides: a
		// selling parent needs one (TRIGGER_BUY_REQUIRES_LIMIT, buy_required).
		sideRuleDecides := ticks == 0 && strings.HasPrefix(fieldName, "attached_risk.")
		switch {
		case !refuse:
			out.LimitPriceTicks = ticks
		case sideRuleDecides:
		case ticks <= 0:
			// Modify and batch replace don't know the parent's side. Name both
			// sides of the contract's rule instead of a bare positivity check.
			refused := trailingLimitError(fieldName, orderv1.ErrorCode_ERROR_CODE_TRIGGER_BUY_REQUIRES_LIMIT, "buy_required",
				fieldName+".limit_price must be positive: it is the maximum price the buy-back pays, required when the parent order sells; leave it unset when the parent order buys")
			// 0 is no maximum on the wire, which the handler refuses; a
			// negative one, the schema.
			if ticks == 0 {
				return nil, handlerCheck(refused)
			}
			return nil, refused
		case out.ActivationPriceTicks > ticks:
			return nil, handlerCheck(trailingLimitError(fieldName, orderv1.ErrorCode_ERROR_CODE_BAD_PRICE, "buy_at_least_activation",
				fieldName+".limit_price must be at least activation_price"))
		default:
			out.LimitPriceTicks = ticks
		}
	}
	source, err := triggerPriceSourceToProto(in.TriggerPriceSource, fieldName+".trigger_price_source")
	if err != nil {
		return nil, err
	}
	out.TriggerPriceSource = source
	return out, nil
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

// validateTrailingLimitForSide applies the parent-side rule of an attached
// trailing stop's buy-back limit: a sell parent's trailing stop buys back and
// needs its maximum price (ERROR_CODE_TRIGGER_BUY_REQUIRES_LIMIT), while a buy
// parent's sells with a market child and takes none
// (ERROR_CODE_TRAILING_CHILD_NOT_MARKET). Paths
// that do not know the parent's side leave this rule to the server.
func validateTrailingLimitForSide(policy *orderv1.RiskPolicy, side orderv1.Side, fieldName string) error {
	trailing := policy.GetTrailingStop()
	if trailing == nil {
		return nil
	}
	switch {
	case side == orderv1.Side_SELL && trailing.GetLimitPriceTicks() == 0:
		return handlerCheck(trailingLimitError(fieldName+".trailing_stop", orderv1.ErrorCode_ERROR_CODE_TRIGGER_BUY_REQUIRES_LIMIT, "buy_required",
			fieldName+".trailing_stop.limit_price is required when the parent order sells: the maximum price its buy-back pays"))
	case side == orderv1.Side_BUY && trailing.GetLimitPriceTicks() != 0:
		return handlerCheck(trailingLimitError(fieldName+".trailing_stop", orderv1.ErrorCode_ERROR_CODE_TRAILING_CHILD_NOT_MARKET, "sell_unset",
			fieldName+".trailing_stop.limit_price must be unset when the parent order buys"))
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
