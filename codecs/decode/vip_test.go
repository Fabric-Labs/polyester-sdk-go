package decode_test

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/Fabric-Labs/polyester-sdk-go/codecs/decode"
	sdkerrors "github.com/Fabric-Labs/polyester-sdk-go/errors"
	vipv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/vip/v1"
	"google.golang.org/protobuf/types/known/timestamppb"
)

func TestVIPTiersPreserveOptionalAopAndTimestamps(t *testing.T) {
	aop := "50000.5"
	msg := &vipv1.ListVIPTiersResponse{
		PolicyVersion:        7,
		EffectiveFrom:        &timestamppb.Timestamp{Seconds: 1_700_000_000, Nanos: 250_000_000},
		RetentionThresholdBp: 9500,
		Tiers: []*vipv1.VIPTier{
			{
				Tier:                0,
				VolumeThresholdUsd:  "0",
				MakerFeeRatePercent: "0.02",
				TakerFeeRatePercent: "0.05",
			},
			{
				Tier:                1,
				VolumeThresholdUsd:  "100000",
				AopThresholdUsd:     &aop,
				MakerFeeRatePercent: "0.01",
				TakerFeeRatePercent: "0.04",
				SubaccountLimit:     5,
			},
		},
	}
	result, err := decode.VIPTiersListFromProto(msg)
	if err != nil {
		t.Fatal(err)
	}
	if result.PolicyVersion != 7 || result.RetentionThresholdBp != 9500 {
		t.Fatalf("catalog=%+v", result)
	}
	wantFrom := time.Unix(1_700_000_000, 250_000_000).UTC()
	if result.EffectiveFrom == nil || !result.EffectiveFrom.Equal(wantFrom) {
		t.Fatalf("effective_from=%v want %v", result.EffectiveFrom, wantFrom)
	}
	if len(result.Tiers) != 2 {
		t.Fatalf("tiers=%d", len(result.Tiers))
	}
	if result.Tiers[0].AopThresholdUsd != nil {
		t.Fatalf("VIP0 aop should be nil, got %v", result.Tiers[0].AopThresholdUsd)
	}
	if result.Tiers[1].AopThresholdUsd == nil || *result.Tiers[1].AopThresholdUsd != "50000.5" {
		t.Fatalf("VIP1 aop=%v", result.Tiers[1].AopThresholdUsd)
	}
	if result.Tiers[0].SubaccountLimit != 0 || result.Tiers[1].SubaccountLimit != 5 {
		t.Fatalf("sub-account limits=%d, %d", result.Tiers[0].SubaccountLimit, result.Tiers[1].SubaccountLimit)
	}
	if result.Tiers[1].VolumeThresholdUsd != "100000" {
		t.Fatalf("volume=%q", result.Tiers[1].VolumeThresholdUsd)
	}
}

func TestVIPStatusOmitsUnsetQualificationFields(t *testing.T) {
	msg := &vipv1.GetVIPStatusResponse{
		Tier:                0,
		VolumeTier:          0,
		AopTier:             0,
		PolicyVersion:       1,
		PolicyEffectiveFrom: &timestamppb.Timestamp{Seconds: 1_700_000_100},
	}
	status, err := decode.VIPStatusFromProto(msg)
	if err != nil {
		t.Fatal(err)
	}
	if status.Tier != 0 {
		t.Fatalf("tier=%d", status.Tier)
	}
	if status.SettledVolume30DUsd != nil || status.AverageAop30DUsd != nil {
		t.Fatalf("metrics should be nil: %+v", status)
	}
	if status.EffectiveFrom != nil || status.EvaluatedAt != nil || status.MetricsAsOf != nil {
		t.Fatalf("optional timestamps should be nil: %+v", status)
	}
	if status.NextTierThresholds != nil {
		t.Fatalf("next_tier_thresholds=%+v", status.NextTierThresholds)
	}
	wantPolicyFrom := time.Unix(1_700_000_100, 0).UTC()
	if status.PolicyEffectiveFrom == nil || !status.PolicyEffectiveFrom.Equal(wantPolicyFrom) {
		t.Fatalf("policy_effective_from=%v", status.PolicyEffectiveFrom)
	}
}

func TestVIPStatusSurfacesNextTierAndMetrics(t *testing.T) {
	settled := "250000.12"
	aop := "80000"
	msg := &vipv1.GetVIPStatusResponse{
		Tier:                 2,
		VolumeTier:           2,
		AopTier:              1,
		SettledVolume_30DUsd: &settled,
		AverageAop_30DUsd:    &aop,
		PolicyVersion:        3,
		PolicyEffectiveFrom:  &timestamppb.Timestamp{Seconds: 10},
		EffectiveFrom:        &timestamppb.Timestamp{Seconds: 20},
		EvaluatedAt:          &timestamppb.Timestamp{Seconds: 30},
		MetricsAsOf:          &timestamppb.Timestamp{Seconds: 40},
		NextTierThresholds: &vipv1.NextVIPTierThresholds{
			Tier:               3,
			VolumeThresholdUsd: "500000",
			AopThresholdUsd:    "150000",
		},
	}
	status, err := decode.VIPStatusFromProto(msg)
	if err != nil {
		t.Fatal(err)
	}
	if status.SettledVolume30DUsd == nil || *status.SettledVolume30DUsd != "250000.12" {
		t.Fatalf("settled=%v", status.SettledVolume30DUsd)
	}
	if status.NextTierThresholds == nil || status.NextTierThresholds.Tier != 3 {
		t.Fatalf("next=%+v", status.NextTierThresholds)
	}
	wantMetrics := time.Unix(40, 0).UTC()
	if status.MetricsAsOf == nil || !status.MetricsAsOf.Equal(wantMetrics) {
		t.Fatalf("metrics_as_of=%v", status.MetricsAsOf)
	}
}

func TestVIPStatusFromProtoMetricQuality(t *testing.T) {
	policyFrom := &timestamppb.Timestamp{Seconds: 10}
	status, err := decode.VIPStatusFromProto(&vipv1.GetVIPStatusResponse{
		Tier:                2,
		PolicyEffectiveFrom: policyFrom,
		SettledVolumeQuality: &vipv1.VIPMetricQuality{
			Status:          vipv1.VIPMetricStatus_PRICE_UNAVAILABLE,
			IncompleteHours: 3,
		},
		AverageAopQuality: &vipv1.VIPMetricQuality{Status: vipv1.VIPMetricStatus_COMPLETE},
	})
	if err != nil {
		t.Fatal(err)
	}
	if q := status.SettledVolumeQuality; q == nil || q.Status != "price_unavailable" || q.IncompleteHours != 3 {
		t.Fatalf("settled volume quality %+v", q)
	}
	if q := status.AverageAopQuality; q == nil || q.Status != "complete" || q.IncompleteHours != 0 {
		t.Fatalf("average AOP quality %+v", q)
	}
	if none, err := decode.VIPStatusFromProto(&vipv1.GetVIPStatusResponse{PolicyEffectiveFrom: policyFrom}); err != nil || none.SettledVolumeQuality != nil || none.AverageAopQuality != nil {
		t.Fatalf("absent quality must stay nil: %+v", none)
	}
}

// vipCatalog keeps the contract: VIP0 without an AOP threshold, VIP1 to
// VIP10 with one.
func vipCatalog() *vipv1.ListVIPTiersResponse {
	msg := &vipv1.ListVIPTiersResponse{
		PolicyVersion:        1,
		EffectiveFrom:        &timestamppb.Timestamp{Seconds: 1_700_000_000},
		RetentionThresholdBp: 8000,
	}
	for tier := uint32(0); tier <= 10; tier++ {
		row := &vipv1.VIPTier{Tier: tier, VolumeThresholdUsd: fmt.Sprint(tier * 100_000), MakerFeeRatePercent: "0.02", TakerFeeRatePercent: "0.05"}
		if tier > 0 {
			aop := fmt.Sprintf("%d.5", tier*10_000)
			row.AopThresholdUsd = &aop
		}
		msg.Tiers = append(msg.Tiers, row)
	}
	return msg
}

func vipStatus() *vipv1.GetVIPStatusResponse {
	settled, average := "100", "50"
	return &vipv1.GetVIPStatusResponse{
		Tier: 1, VolumeTier: 1, AopTier: 1,
		SettledVolume_30DUsd: &settled, AverageAop_30DUsd: &average,
		PolicyVersion: 1, PolicyEffectiveFrom: &timestamppb.Timestamp{Seconds: 10},
		NextTierThresholds: &vipv1.NextVIPTierThresholds{Tier: 2, VolumeThresholdUsd: "500000", AopThresholdUsd: "150000"},
	}
}

// The contract's rules on the tier catalog and status that the TypeScript
// SDK enforces too, and the AOP threshold's own pattern: each breach is a
// *errors.ResponseContractError, never returned.
func TestVIPCatalogAndStatusRefuseWhatTheContractForbids(t *testing.T) {
	if _, err := decode.VIPTiersListFromProto(vipCatalog()); err != nil {
		t.Fatalf("control catalog: %v", err)
	}
	if _, err := decode.VIPStatusFromProto(vipStatus()); err != nil {
		t.Fatalf("control status: %v", err)
	}
	str := func(s string) *string { return &s }
	catalog := map[string]func(*vipv1.ListVIPTiersResponse){
		"retention 0":           func(m *vipv1.ListVIPTiersResponse) { m.RetentionThresholdBp = 0 },
		"retention above 10000": func(m *vipv1.ListVIPTiersResponse) { m.RetentionThresholdBp = 10_001 },
		"empty AOP":             func(m *vipv1.ListVIPTiersResponse) { m.Tiers[1].AopThresholdUsd = str("") },
		"AOP over 40 characters": func(m *vipv1.ListVIPTiersResponse) {
			m.Tiers[1].AopThresholdUsd = str(strings.Repeat("1", 21) + "." + strings.Repeat("1", 19))
		},
		"AOP of 0":          func(m *vipv1.ListVIPTiersResponse) { m.Tiers[1].AopThresholdUsd = str("0") },
		"AOP with a sign":   func(m *vipv1.ListVIPTiersResponse) { m.Tiers[1].AopThresholdUsd = str("-5") },
		"VIP1 without AOP":  func(m *vipv1.ListVIPTiersResponse) { m.Tiers[1].AopThresholdUsd = nil },
		"VIP10 without AOP": func(m *vipv1.ListVIPTiersResponse) { m.Tiers[10].AopThresholdUsd = nil },
		"blank volume":      func(m *vipv1.ListVIPTiersResponse) { m.Tiers[2].VolumeThresholdUsd = " " },
		"blank maker rate":  func(m *vipv1.ListVIPTiersResponse) { m.Tiers[2].MakerFeeRatePercent = "" },
		"blank taker rate":  func(m *vipv1.ListVIPTiersResponse) { m.Tiers[2].TakerFeeRatePercent = "" },
		"no effective_from": func(m *vipv1.ListVIPTiersResponse) { m.EffectiveFrom = nil },
	}
	for name, edit := range catalog {
		msg := vipCatalog()
		edit(msg)
		_, err := decode.VIPTiersListFromProto(msg)
		var contractErr *sdkerrors.ResponseContractError
		if !errors.As(err, &contractErr) || contractErr.Operation != "ListVIPTiers" {
			t.Errorf("%s: err=%v, want ResponseContractError", name, err)
		}
	}
	status := map[string]func(*vipv1.GetVIPStatusResponse){
		"no policy_effective_from": func(m *vipv1.GetVIPStatusResponse) { m.PolicyEffectiveFrom = nil },
		"blank settled volume":     func(m *vipv1.GetVIPStatusResponse) { m.SettledVolume_30DUsd = str(" ") },
		"blank average AOP":        func(m *vipv1.GetVIPStatusResponse) { m.AverageAop_30DUsd = str("") },
		"next tier 0":              func(m *vipv1.GetVIPStatusResponse) { m.NextTierThresholds.Tier = 0 },
		"next tier blank volume":   func(m *vipv1.GetVIPStatusResponse) { m.NextTierThresholds.VolumeThresholdUsd = "" },
		"next tier blank AOP":      func(m *vipv1.GetVIPStatusResponse) { m.NextTierThresholds.AopThresholdUsd = " " },
	}
	for name, edit := range status {
		msg := vipStatus()
		edit(msg)
		_, err := decode.VIPStatusFromProto(msg)
		var contractErr *sdkerrors.ResponseContractError
		if !errors.As(err, &contractErr) || contractErr.Operation != "GetVIPStatus" {
			t.Errorf("%s: err=%v, want ResponseContractError", name, err)
		}
	}
}
