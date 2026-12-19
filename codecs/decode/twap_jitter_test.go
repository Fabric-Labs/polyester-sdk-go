package decode

import (
	"testing"

	orderv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/orders/v1"
	triggersv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/triggers/v1"
	"github.com/Fabric-Labs/polyester-sdk-go/internal/ordercode"
)

// A TWAP's jitter flag and slice size variance read back from its
// configuration; twap_state carries neither.
func TestTwapReadsJitterAndSliceSizeVariance(t *testing.T) {
	for _, tc := range []struct {
		jitter   bool
		variance int32
	}{{false, 0}, {true, 0}, {false, 2000}, {true, 750}} {
		trigger, err := TriggerFromProto(&triggersv1.Trigger{
			TriggerId: 5,
			Configuration: &triggersv1.Trigger_Twap{Twap: &triggersv1.TwapTrigger{
				Side: orderv1.Side_BUY, DurationMs: 60000, SliceIntervalMs: 10000,
				Execution:     &triggersv1.TwapTrigger_MarketIoc{MarketIoc: &triggersv1.TwapMarketIoc{}},
				JitterEnabled: tc.jitter, SliceSizeVarianceBps: tc.variance,
			}},
			RuntimeDetails: &triggersv1.Trigger_TwapState{TwapState: &triggersv1.TwapDetails{TwapDurationMs: 60000, TwapSliceIntervalMs: 10000, SliceCount: 6}},
		})
		if err != nil {
			t.Fatal(err)
		}
		d := trigger.Details
		if d == nil || d.Case != "twap" || d.JitterEnabled != tc.jitter || d.SliceSizeVarianceBps != tc.variance || d.SliceCount != 6 {
			t.Fatalf("jitter=%v variance=%d: details %+v", tc.jitter, tc.variance, d)
		}
	}
}

// TRIGGER_FAILURE_REASON_TWAP_SIZE_VARIANCE_INVALID (329) and
// ERROR_CODE_TWAP_SIZE_VARIANCE_INVALID (343) read by number.
func TestTwapSizeVarianceInvalidIsNamedByNumber(t *testing.T) {
	if got := TriggerFailureReasonLabel(triggersv1.TriggerFailureReason(329)); got != "twap_size_variance_invalid" {
		t.Fatalf("failure reason 329 = %q", got)
	}
	if got := orderRejectReasonLabel(orderv1.ErrorCode(343)); got != "twap_size_variance_invalid" {
		t.Fatalf("reject reason 343 = %q", got)
	}
	if got := ordercode.Name(orderv1.ErrorCode(343)); got != "ERROR_CODE_TWAP_SIZE_VARIANCE_INVALID" {
		t.Fatalf("Name(343) = %q", got)
	}
	trigger, err := TriggerFromProto(&triggersv1.Trigger{
		TriggerId:      5,
		TerminalReason: &triggersv1.Trigger_FailureReason{FailureReason: triggersv1.TriggerFailureReason(329)},
	})
	if err != nil {
		t.Fatal(err)
	}
	if trigger.FailureReason != "twap_size_variance_invalid" {
		t.Fatalf("trigger failure reason = %q", trigger.FailureReason)
	}
}
