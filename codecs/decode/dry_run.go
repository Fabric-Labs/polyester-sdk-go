package decode

import (
	"github.com/Fabric-Labs/polyester-sdk-go/codecs"
	orderv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/orders/v1"
	"github.com/Fabric-Labs/polyester-sdk-go/internal/ordercode"
	"github.com/Fabric-Labs/polyester-sdk-go/models"
)

// DryRunResultFromProto decodes the dry_run_result of a write sent as a dry
// run; nil when the reply carries none.
func DryRunResultFromProto(msg *orderv1.DryRunResult) *models.DryRunResult {
	if msg == nil {
		return nil
	}
	out := &models.DryRunResult{
		Admissible:            msg.GetAdmissible(),
		EvaluatedAtTsNs:       pairedTsNs(0, msg.GetEvaluatedAt()),
		Holds:                 make([]models.DryRunHold, 0, len(msg.GetHolds())),
		Orders:                make([]models.DryRunOrderEffect, 0, len(msg.GetOrders())),
		Triggers:              make([]models.DryRunTriggerEffect, 0, len(msg.GetTriggers())),
		EndedOrderListIDs:     codecs.PublicIDs(msg, "ended_order_list_ids"),
		UnplacedLegs:          make([]models.DryRunUnplacedLeg, 0, len(msg.GetUnplacedLegs())),
		MarketChecks:          make([]models.MarketCheck, 0, len(msg.GetMarketChecks())),
		ReplaysEarlierRequest: msg.GetReplaysEarlierRequest(),
		ModifyAction:          modifyActionName(msg.GetModifyAction()),
	}
	if out.EndedOrderListIDs == nil {
		out.EndedOrderListIDs = []string{}
	}
	if rejection := msg.GetRejection(); rejection != nil {
		out.Rejection = &models.DryRunRejection{
			Code:       ordercode.Name(rejection.GetCode()),
			Violations: fieldViolationsFromProto(rejection),
		}
		if cause := rejection.GetCauseCode(); cause != orderv1.ErrorCode_ERROR_CODE_UNSPECIFIED {
			out.Rejection.CauseCode = ordercode.Name(cause)
		}
	}
	for _, hold := range msg.GetHolds() {
		out.Holds = append(out.Holds, models.DryRunHold{
			AssetID:    hold.GetAssetId(),
			Reserve:    hold.GetReserve(),
			FeeReserve: hold.GetFeeReserve(),
			Release:    hold.GetRelease(),
			FeeRelease: hold.GetFeeRelease(),
		})
	}
	for _, effect := range msg.GetOrders() {
		out.Orders = append(out.Orders, models.DryRunOrderEffect{
			OrderID: codecs.PublicID(effect, "order_id"),
			Effect:  codecs.ProtoEnumName(effect.GetEffect(), effect.GetEffect().Number()),
		})
	}
	for _, effect := range msg.GetTriggers() {
		decoded := models.DryRunTriggerEffect{
			TriggerID:         codecs.PublicID(effect, "trigger_id"),
			Effect:            codecs.ProtoEnumName(effect.GetEffect(), effect.GetEffect().Number()),
			Leg:               codecs.ProtoEnumName(effect.GetLeg(), effect.GetLeg().Number()),
			IfUnfilled:        effect.GetIfUnfilled(),
			PauseKept:         effect.GetPauseKept(),
			ReplacesTriggerID: codecs.PublicID(effect, "replaces_trigger_id"),
			SelfTradePreventionMode: codecs.ProtoEnumName(
				effect.GetSelfTradePreventionMode(), effect.GetSelfTradePreventionMode().Number(),
			),
		}
		if effect.TriggerPriceTicks != nil {
			price := codecs.DecodePriceTicks(effect.GetTriggerPriceTicks(), "")
			decoded.TriggerPrice = &price
		}
		out.Triggers = append(out.Triggers, decoded)
	}
	for _, leg := range msg.GetUnplacedLegs() {
		out.UnplacedLegs = append(out.UnplacedLegs, models.DryRunUnplacedLeg{
			Leg:  codecs.ProtoEnumName(leg.GetLeg(), leg.GetLeg().Number()),
			Code: ordercode.Name(leg.GetCode()),
		})
	}
	for _, check := range msg.GetMarketChecks() {
		decoded := models.MarketCheck{
			Kind:           codecs.ProtoEnumName(check.GetKind(), check.GetKind().Number()),
			Result:         codecs.ProtoEnumName(check.GetResult(), check.GetResult().Number()),
			ObservedAtTsNs: pairedTsNs(0, check.GetObservedAt()),
		}
		if check.PriceTicks != nil {
			price := codecs.DecodePriceTicks(check.GetPriceTicks(), "")
			decoded.Price = &price
		}
		out.MarketChecks = append(out.MarketChecks, decoded)
	}
	return out
}
