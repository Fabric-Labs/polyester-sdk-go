package decode

import (
	"testing"

	orderv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/orders/v1"
	typev1 "github.com/Fabric-Labs/polyester-sdk-go/gen/polyester/type/v1"
	triggersv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/triggers/v1"
)

// A live trigger's read says what it holds of the trading balance: the asset
// and an exact 18-decimal amount, past 64 bits too.
func TestTriggerReadsItsHold(t *testing.T) {
	trigger, err := TriggerFromProto(&triggersv1.Trigger{
		TriggerId: 5, Status: triggersv1.TriggerStatus_STATUS_RUNNING,
		Hold: &triggersv1.TriggerHold{AssetId: 7, Amount: &typev1.U128{Hi: 9, Lo: 12_390_706_187_967_438_848}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if trigger.Hold == nil || trigger.Hold.AssetID != 7 {
		t.Fatalf("hold = %+v", trigger.Hold)
	}
	if text, err := trigger.Hold.Amount.Format(); err != nil || text != "178.411402851353403392" {
		t.Fatalf("amount = %q %v", text, err)
	}
}

// A hold of nothing is a zero amount; no hold is not reported, never zero.
func TestTriggerTellsAZeroHoldFromNone(t *testing.T) {
	for name, hold := range map[string]*triggersv1.TriggerHold{
		"zero":      {AssetId: 7, Amount: &typev1.U128{}},
		"no amount": {AssetId: 7},
	} {
		trigger, err := TriggerFromProto(&triggersv1.Trigger{TriggerId: 5, Hold: hold})
		if err != nil {
			t.Fatal(err)
		}
		if trigger.Hold == nil || trigger.Hold.AssetID != 7 {
			t.Fatalf("%s: hold = %+v", name, trigger.Hold)
		}
		if text, err := trigger.Hold.Amount.Format(); err != nil || text != "0" {
			t.Fatalf("%s: amount = %q %v", name, text, err)
		}
	}
	ended, err := TriggerFromProto(&triggersv1.Trigger{TriggerId: 5, Status: triggersv1.TriggerStatus_STATUS_COMPLETED})
	if err != nil {
		t.Fatal(err)
	}
	if ended.Hold != nil || ended.FireRefusalReason != "" {
		t.Fatalf("hold = %+v, reason = %q", ended.Hold, ended.FireRefusalReason)
	}
}

// A waiting exit names why on the trigger and on its event, and stays live.
func TestTriggerReadsWhyItsLatestFireWasRefused(t *testing.T) {
	for reason, want := range map[triggersv1.TriggerFailureReason]string{
		triggersv1.TriggerFailureReason_TRIGGER_FAILURE_REASON_EXIT_PRICE_OUT_OF_BOUNDS: "exit_price_out_of_bounds",
		triggersv1.TriggerFailureReason_TRIGGER_FAILURE_REASON_EXIT_MARGIN_INSUFFICIENT: "exit_margin_insufficient",
	} {
		trigger, err := TriggerFromProto(&triggersv1.Trigger{
			TriggerId: 5, Status: triggersv1.TriggerStatus_STATUS_ARMED, FireRefusalReason: &reason,
		})
		if err != nil {
			t.Fatal(err)
		}
		if trigger.FireRefusalReason != want || trigger.Status != "armed" || trigger.FailureReason != "" {
			t.Fatalf("trigger = %+v, want %s on a live trigger", trigger, want)
		}
		event := TriggerEventMessageFromProto(&triggersv1.TriggerEvent{
			TriggerId: 5, EventType: triggersv1.TriggerEventType_EVENT_FIRE_REFUSED, FireRefusalReason: &reason,
		})
		if event.FireRefusalReason != want || event.FailureReason != "" {
			t.Fatalf("event = %+v, want %s", event, want)
		}
	}
}

// An order canceled because the account's margin may not cover it says so.
func TestOrderReadsTheMarginGuardCancel(t *testing.T) {
	order := mustDecoded(OrderFromProto(&orderv1.Order{
		OrderId: 7, SymbolId: 1,
		CancelReason: orderv1.CancelReason_CANCEL_REASON_MARGIN_GUARD,
	}))
	if order.CancelReason != "margin_guard" {
		t.Fatalf("cancel reason = %q", order.CancelReason)
	}
}
