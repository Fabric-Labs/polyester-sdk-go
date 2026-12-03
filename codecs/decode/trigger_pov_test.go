package decode_test

import (
	"encoding/json"
	"errors"
	"math"
	"testing"
	"time"

	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/Fabric-Labs/polyester-sdk-go/codecs/decode"
	sdkerrors "github.com/Fabric-Labs/polyester-sdk-go/errors"
	orderv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/orders/v1"
	typev1 "github.com/Fabric-Labs/polyester-sdk-go/gen/polyester/type/v1"
	triggersv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/triggers/v1"
	"github.com/Fabric-Labs/polyester-sdk-go/models"
)

var povExpiresAt = time.Date(2026, 12, 3, 9, 0, 0, 0, time.UTC)

func povTrigger(state *triggersv1.PovDetails) *triggersv1.Trigger {
	msg := &triggersv1.Trigger{
		TriggerId: 9, SymbolId: 1, QtyScaled: 100_000_000, Status: triggersv1.TriggerStatus_STATUS_RUNNING,
		ClientTriggerId: "pov-1",
		Configuration: &triggersv1.Trigger_Pov{Pov: &triggersv1.PovTrigger{
			Side: orderv1.Side_SELL, LimitPriceTicks: 65_000_000_000_000, ParticipationRateBps: 1000, DurationMs: 3_600_000,
		}},
	}
	if state != nil {
		msg.RuntimeDetails = &triggersv1.Trigger_PovState{PovState: state}
	}
	return msg
}

// A POV reads as trigger type "pov" with its side and limit price, an IOC
// limit order type (its slices), and details carrying its configuration and
// progress: the eligible volume exact past 64 bits.
func TestTriggerFromProtoDecodesPov(t *testing.T) {
	scales := func(symbolID uint32) (int, bool) { return 8, symbolID == 1 }
	trigger := decode.ScaleTrigger(mustDecoded(decode.TriggerFromProto(povTrigger(&triggersv1.PovDetails{
		ExecutedQtyScaled:    25_000_000,
		EligibleVolumeScaled: &typev1.U128{Hi: 1, Lo: 5},
		SlicesPlaced:         3,
		BeyondLimit:          true,
		ExpiresAt:            timestamppb.New(povExpiresAt),
	}))), scales)
	if trigger.TriggerType != "pov" || trigger.Side != "sell" || trigger.OrderType != "limit" || trigger.TimeInForce != "ioc" || trigger.PostOnly {
		t.Fatalf("projection = type %q side %q order type %q tif %q post only %v", trigger.TriggerType, trigger.Side, trigger.OrderType, trigger.TimeInForce, trigger.PostOnly)
	}
	if trigger.LimitPrice.Ticks() != 65_000_000_000_000 || trigger.MaxSlippage.Ticks() != 0 || trigger.MaxSlippageBps != 0 {
		t.Fatalf("limit price %d, slippage %d / %d bps", trigger.LimitPrice.Ticks(), trigger.MaxSlippage.Ticks(), trigger.MaxSlippageBps)
	}
	d := trigger.Details
	if d == nil || d.Case != "pov" {
		t.Fatalf("details = %+v, want case pov", d)
	}
	if d.PovParticipationRateBps != 1000 || d.PovDurationMs != 3_600_000 {
		t.Fatalf("configuration = %d bps, %d ms", d.PovParticipationRateBps, d.PovDurationMs)
	}
	if got, err := d.ExecutedQty.Format(); err != nil || got != "0.25" {
		t.Fatalf("ExecutedQty = %q, %v", got, err)
	}
	if d.EligibleVolumeScaled != "18446744073709551621" || d.SlicesPlaced != 3 || !d.BeyondLimit {
		t.Fatalf("progress = eligible %q, slices %d, beyond limit %v", d.EligibleVolumeScaled, d.SlicesPlaced, d.BeyondLimit)
	}
	if d.ExpiresAt == nil || !d.ExpiresAt.Equal(povExpiresAt) {
		t.Fatalf("ExpiresAt = %v", d.ExpiresAt)
	}
	raw, err := json.Marshal(d)
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]any
	if err := json.Unmarshal(raw, &fields); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"pov_participation_rate_bps", "pov_duration_ms", "eligible_volume_scaled", "slices_placed", "beyond_limit", "expires_at"} {
		if _, ok := fields[key]; !ok {
			t.Fatalf("JSON details lack %s: %s", key, raw)
		}
	}
}

// Before any progress is published a POV still reads its configuration, with
// nothing executed and no eligible volume.
func TestTriggerFromProtoDecodesPovWithoutState(t *testing.T) {
	for name, state := range map[string]*triggersv1.PovDetails{"no state": nil, "empty state": {}} {
		trigger := mustDecoded(decode.TriggerFromProto(povTrigger(state)))
		d := trigger.Details
		if d == nil || d.Case != "pov" || d.PovParticipationRateBps != 1000 || d.PovDurationMs != 3_600_000 {
			t.Fatalf("%s: details = %+v", name, d)
		}
		if d.EligibleVolumeScaled != "0" || d.ExecutedQty.Scaled() != 0 || d.SlicesPlaced != 0 || d.ExpiresAt != nil {
			t.Fatalf("%s: progress = %+v", name, d)
		}
		if _, ok := d.Participation(); ok {
			t.Fatalf("%s: participation reported before any volume", name)
		}
	}
}

// A negative executed quantity breaks the contract, as for a TWAP.
func TestTriggerFromProtoRefusesANegativePovExecutedQty(t *testing.T) {
	_, err := decode.TriggerFromProto(povTrigger(&triggersv1.PovDetails{ExecutedQtyScaled: -1}))
	var contract *sdkerrors.ResponseContractError
	if !errors.As(err, &contract) {
		t.Fatalf("err = %v, want a ResponseContractError", err)
	}
}

// Participation so far is executed / (executed + eligible volume), from the
// exact integers.
func TestPovParticipation(t *testing.T) {
	for _, tc := range []struct {
		name     string
		executed int64
		eligible *typev1.U128
		want     float64
		ok       bool
	}{
		{"a quarter", 25, &typev1.U128{Lo: 75}, 0.25, true},
		{"all executed", 40, nil, 1, true},
		{"nothing executed", 0, &typev1.U128{Lo: 10}, 0, true},
		{"nothing yet", 0, nil, 0, false},
		{"eligible past 64 bits", 1 << 62, &typev1.U128{Hi: 1}, 0.2, true},
	} {
		d := mustDecoded(decode.TriggerFromProto(povTrigger(&triggersv1.PovDetails{ExecutedQtyScaled: tc.executed, EligibleVolumeScaled: tc.eligible}))).Details
		got, ok := d.Participation()
		if ok != tc.ok || math.Abs(got-tc.want) > 1e-12 {
			t.Fatalf("%s: Participation() = %v, %v; want %v, %v", tc.name, got, ok, tc.want, tc.ok)
		}
	}
	twap := mustDecoded(decode.TriggerFromProto(twapTrigger(10))).Details
	if _, ok := twap.Participation(); ok {
		t.Fatal("a TWAP reports a participation")
	}
	var none *models.TriggerDetails
	if _, ok := none.Participation(); ok {
		t.Fatal("nil details report a participation")
	}
}

// A POV's slices name their parent's type; its new end reasons read as the
// other reasons do.
func TestPovSlicesAndReasonsDecode(t *testing.T) {
	order := mustDecoded(decode.OrderFromProto(&orderv1.Order{
		OrderId: 11, SymbolId: 1, Status: orderv1.OrderStatus_CANCELED, OrderType: orderv1.OrderType_LIMIT,
		Origin: &orderv1.OrderOrigin{Scope: orderv1.OrderOriginScope_STANDALONE_TRIGGER, TriggerType: orderv1.OrderTriggerType_POV, TriggerId: uint64Ptr(9), ChildSeq: 4},
	}))
	if order.Origin == nil || order.Origin.TriggerType != "pov" || order.Origin.ChildSeq != 4 {
		t.Fatalf("origin = %+v", order.Origin)
	}
	for reason, want := range map[triggersv1.TriggerCancelReason]string{
		triggersv1.TriggerCancelReason_TRIGGER_CANCEL_REASON_EXPIRED:        "expired",
		triggersv1.TriggerCancelReason_TRIGGER_CANCEL_REASON_PAIR_DRAIN_POV: "pair_drain_pov",
	} {
		msg := povTrigger(nil)
		msg.Status, msg.TerminalReason = triggersv1.TriggerStatus_STATUS_CANCELED, &triggersv1.Trigger_CancelReason{CancelReason: reason}
		if got := mustDecoded(decode.TriggerFromProto(msg)).CancelReason; got != want {
			t.Fatalf("cancel reason %v = %q, want %q", reason, got, want)
		}
	}
	for reason, want := range map[triggersv1.TriggerFailureReason]string{
		triggersv1.TriggerFailureReason_TRIGGER_FAILURE_REASON_POV_RATE_INVALID:     "pov_rate_invalid",
		triggersv1.TriggerFailureReason_TRIGGER_FAILURE_REASON_POV_DURATION_INVALID: "pov_duration_invalid",
	} {
		msg := povTrigger(nil)
		msg.Status, msg.TerminalReason = triggersv1.TriggerStatus_STATUS_FAILED, &triggersv1.Trigger_FailureReason{FailureReason: reason}
		if got := mustDecoded(decode.TriggerFromProto(msg)).FailureReason; got != want {
			t.Fatalf("failure reason %v = %q, want %q", reason, got, want)
		}
	}
	if got := decode.TriggerTypeLabel(triggersv1.TriggerType_POV); got != "pov" {
		t.Fatalf("TriggerTypeLabel(POV) = %q", got)
	}
}
