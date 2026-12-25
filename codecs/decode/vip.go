package decode

import (
	"fmt"
	"regexp"
	"strings"

	sdkerrors "github.com/Fabric-Labs/polyester-sdk-go/errors"
	vipv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/vip/v1"
	"github.com/Fabric-Labs/polyester-sdk-go/models"
)

func cloneOptionalString(src *string) *string {
	if src == nil {
		return nil
	}
	v := *src
	return &v
}

// aopThreshold is the contract's AOP threshold: a positive decimal of at
// most 40 characters.
var aopThreshold = regexp.MustCompile(`^(0[.][0-9]{1,18}|[1-9][0-9]{0,20}([.][0-9]{1,18})?)$`)

func vipContractError(operation, format string, args ...any) error {
	return &sdkerrors.ResponseContractError{Operation: operation, Msg: fmt.Sprintf(format, args...)}
}

// requireVIPText refuses a field the contract requires (min_len 1); blank is
// as absent.
func requireVIPText(operation, field, value string) error {
	if strings.TrimSpace(value) == "" {
		return vipContractError(operation, "missing %s", field)
	}
	return nil
}

// VIPTierFromProto decodes one VIP catalog row. AopThresholdUsd stays nil when
// unset (VIP0). VIP1 to VIP10 without an AOP threshold, a malformed AOP
// threshold, or an empty volume threshold or fee rate returns a
// *errors.ResponseContractError.
func VIPTierFromProto(msg *vipv1.VIPTier) (models.VIPTier, error) {
	if msg == nil {
		return models.VIPTier{}, nil
	}
	if aop := msg.AopThresholdUsd; aop != nil {
		if len(*aop) > 40 || !aopThreshold.MatchString(*aop) {
			return models.VIPTier{}, vipContractError("ListVIPTiers", "VIP%d aop_threshold_usd %q is not a positive decimal", msg.GetTier(), *aop)
		}
	} else if msg.GetTier() >= 1 {
		return models.VIPTier{}, vipContractError("ListVIPTiers", "VIP%d has no aop_threshold_usd", msg.GetTier())
	}
	for _, field := range []struct{ name, value string }{
		{"volume_threshold_usd", msg.GetVolumeThresholdUsd()},
		{"maker_fee_rate_percent", msg.GetMakerFeeRatePercent()},
		{"taker_fee_rate_percent", msg.GetTakerFeeRatePercent()},
	} {
		if err := requireVIPText("ListVIPTiers", fmt.Sprintf("VIP%d %s", msg.GetTier(), field.name), field.value); err != nil {
			return models.VIPTier{}, err
		}
	}
	return models.VIPTier{
		Tier:                msg.GetTier(),
		VolumeThresholdUsd:  msg.GetVolumeThresholdUsd(),
		AopThresholdUsd:     cloneOptionalString(msg.AopThresholdUsd),
		MakerFeeRatePercent: msg.GetMakerFeeRatePercent(),
		TakerFeeRatePercent: msg.GetTakerFeeRatePercent(),
		SubaccountLimit:     msg.GetSubaccountLimit(),
	}, nil
}

// VIPTiersListFromProto decodes ListVIPTiersResponse. A retention threshold
// outside 1 to 10000 basis points, no effective_from, or a tier
// VIPTierFromProto refuses returns a *errors.ResponseContractError.
func VIPTiersListFromProto(msg *vipv1.ListVIPTiersResponse) (models.VIPTiersList, error) {
	if bp := msg.GetRetentionThresholdBp(); bp < 1 || bp > 10_000 {
		return models.VIPTiersList{}, vipContractError("ListVIPTiers", "retention_threshold_bp %d is outside 1..10000", bp)
	}
	if msg.GetEffectiveFrom() == nil {
		return models.VIPTiersList{}, vipContractError("ListVIPTiers", "missing effective_from")
	}
	tiers := msg.GetTiers()
	out := make([]models.VIPTier, 0, len(tiers))
	for _, item := range tiers {
		if item == nil {
			continue
		}
		tier, err := VIPTierFromProto(item)
		if err != nil {
			return models.VIPTiersList{}, err
		}
		out = append(out, tier)
	}
	return models.VIPTiersList{
		PolicyVersion:        msg.GetPolicyVersion(),
		EffectiveFrom:        timestampTime(msg.GetEffectiveFrom()),
		RetentionThresholdBp: msg.GetRetentionThresholdBp(),
		Tiers:                out,
	}, nil
}

// NextVIPTierThresholdsFromProto decodes next-tier entry thresholds. A tier
// of 0 or an empty threshold returns a *errors.ResponseContractError.
func NextVIPTierThresholdsFromProto(msg *vipv1.NextVIPTierThresholds) (models.NextVIPTierThresholds, error) {
	if msg == nil {
		return models.NextVIPTierThresholds{}, nil
	}
	if msg.GetTier() < 1 {
		return models.NextVIPTierThresholds{}, vipContractError("GetVIPStatus", "next_tier_thresholds.tier is 0")
	}
	for _, field := range []struct{ name, value string }{
		{"next_tier_thresholds.volume_threshold_usd", msg.GetVolumeThresholdUsd()},
		{"next_tier_thresholds.aop_threshold_usd", msg.GetAopThresholdUsd()},
	} {
		if err := requireVIPText("GetVIPStatus", field.name, field.value); err != nil {
			return models.NextVIPTierThresholds{}, err
		}
	}
	return models.NextVIPTierThresholds{
		Tier:               msg.GetTier(),
		VolumeThresholdUsd: msg.GetVolumeThresholdUsd(),
		AopThresholdUsd:    msg.GetAopThresholdUsd(),
	}, nil
}

// VIPStatusFromProto decodes GetVIPStatusResponse. Optional oneofs stay nil
// when unset. No policy_effective_from, an empty settled volume or average
// AOP, or next-tier thresholds NextVIPTierThresholdsFromProto refuses returns
// a *errors.ResponseContractError.
func VIPStatusFromProto(msg *vipv1.GetVIPStatusResponse) (models.VIPStatus, error) {
	if msg == nil {
		return models.VIPStatus{}, nil
	}
	if msg.GetPolicyEffectiveFrom() == nil {
		return models.VIPStatus{}, vipContractError("GetVIPStatus", "missing policy_effective_from")
	}
	for _, field := range []struct {
		name  string
		value *string
	}{
		{"settled_volume_30d_usd", msg.SettledVolume_30DUsd},
		{"average_aop_30d_usd", msg.AverageAop_30DUsd},
	} {
		if field.value != nil {
			if err := requireVIPText("GetVIPStatus", field.name, *field.value); err != nil {
				return models.VIPStatus{}, err
			}
		}
	}
	out := models.VIPStatus{
		Tier:                msg.GetTier(),
		VolumeTier:          msg.GetVolumeTier(),
		AopTier:             msg.GetAopTier(),
		SettledVolume30DUsd: cloneOptionalString(msg.SettledVolume_30DUsd),
		AverageAop30DUsd:    cloneOptionalString(msg.AverageAop_30DUsd),
		PolicyVersion:       msg.GetPolicyVersion(),
		PolicyEffectiveFrom: timestampTime(msg.GetPolicyEffectiveFrom()),
		EffectiveFrom:       timestampTime(msg.EffectiveFrom),
		EvaluatedAt:         timestampTime(msg.EvaluatedAt),
		MetricsAsOf:         timestampTime(msg.MetricsAsOf),
	}
	if next := msg.NextTierThresholds; next != nil {
		decoded, err := NextVIPTierThresholdsFromProto(next)
		if err != nil {
			return models.VIPStatus{}, err
		}
		out.NextTierThresholds = &decoded
	}
	out.SettledVolumeQuality = vipMetricQualityFromProto(msg.GetSettledVolumeQuality())
	out.AverageAopQuality = vipMetricQualityFromProto(msg.GetAverageAopQuality())
	return out, nil
}

func vipMetricQualityFromProto(msg *vipv1.VIPMetricQuality) *models.VIPMetricQuality {
	if msg == nil {
		return nil
	}
	status := ""
	switch msg.GetStatus() {
	case vipv1.VIPMetricStatus_COMPLETE:
		status = "complete"
	case vipv1.VIPMetricStatus_PRICE_UNAVAILABLE:
		status = "price_unavailable"
	case vipv1.VIPMetricStatus_INCOMPLETE_HISTORY:
		status = "incomplete_history"
	default:
		status = fmt.Sprintf("unknown(%d)", msg.GetStatus())
	}
	return &models.VIPMetricQuality{Status: status, IncompleteHours: msg.GetIncompleteHours()}
}
