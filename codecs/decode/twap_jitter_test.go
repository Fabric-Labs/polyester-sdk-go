package decode

import (
	"strings"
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

// TRIGGER_FAILURE_REASON_TWAP_SIZE_VARIANCE_INVALID and
// ERROR_CODE_TWAP_SIZE_VARIANCE_INVALID (both 343) read by number.
func TestTwapSizeVarianceInvalidIsNamedByNumber(t *testing.T) {
	if got := TriggerFailureReasonLabel(triggersv1.TriggerFailureReason(343)); got != "twap_size_variance_invalid" {
		t.Fatalf("failure reason 343 = %q", got)
	}
	if got := orderRejectReasonLabel(orderv1.ErrorCode(343)); got != "twap_size_variance_invalid" {
		t.Fatalf("reject reason 343 = %q", got)
	}
	if got := ordercode.Name(orderv1.ErrorCode(343)); got != "ERROR_CODE_TWAP_SIZE_VARIANCE_INVALID" {
		t.Fatalf("Name(343) = %q", got)
	}
	trigger, err := TriggerFromProto(&triggersv1.Trigger{
		TriggerId:      5,
		TerminalReason: &triggersv1.Trigger_FailureReason{FailureReason: triggersv1.TriggerFailureReason(343)},
	})
	if err != nil {
		t.Fatal(err)
	}
	if trigger.FailureReason != "twap_size_variance_invalid" {
		t.Fatalf("trigger failure reason = %q", trigger.FailureReason)
	}
}

// A trigger failure reason is the order error code of the same number, with
// the same name after its prefix: the contract keeps the two enums in step,
// so one reason reads as the code a placed order would be refused with.
func TestTriggerFailureReasonsAreTheOrderErrorCodesOfTheirNumbers(t *testing.T) {
	for number, name := range triggersv1.TriggerFailureReason_name {
		if number == 0 {
			continue
		}
		code, ok := orderv1.ErrorCode_name[number]
		if !ok || strings.TrimPrefix(code, "ERROR_CODE_") != strings.TrimPrefix(name, "TRIGGER_FAILURE_REASON_") {
			t.Fatalf("failure reason %d is %s, but error code %d is %q", number, name, number, code)
		}
		if got, want := TriggerFailureReasonLabel(triggersv1.TriggerFailureReason(number)), orderRejectReasonLabel(orderv1.ErrorCode(number)); got != want {
			t.Fatalf("%s reads %q, error code %s reads %q", name, got, code, want)
		}
	}
}
