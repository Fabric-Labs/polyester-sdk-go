package decode

import (
	"testing"

	orderv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/orders/v1"
	triggersv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/triggers/v1"
	"github.com/Fabric-Labs/polyester-sdk-go/internal/ordercode"
)

// ERROR_CODE_CELL_BOOK_FULL (338) and TRIGGER_FAILURE_REASON_CELL_BOOK_FULL
// (322) are read before the generated protos name them: an order's reject
// reason and a trigger's failure reason read "cell_book_full", and the code
// keeps its full name. A number this SDK does not know still reads as
// unknown.
func TestCellBookFullIsNamedBeforeTheGeneratedProtosNameIt(t *testing.T) {
	if got := orderRejectReasonLabel(orderv1.ErrorCode(338)); got != "cell_book_full" {
		t.Fatalf("reject reason 338 = %q", got)
	}
	if got := orderRejectReasonLabel(orderv1.ErrorCode(9999)); got != "UNKNOWN_ERROR_CODE(9999)" {
		t.Fatalf("reject reason 9999 = %q", got)
	}
	if got := TriggerFailureReasonLabel(triggersv1.TriggerFailureReason(322)); got != "cell_book_full" {
		t.Fatalf("failure reason 322 = %q", got)
	}
	if got := TriggerFailureReasonLabel(triggersv1.TriggerFailureReason(9999)); got != "unknown(9999)" {
		t.Fatalf("failure reason 9999 = %q", got)
	}
	if got := ordercode.Name(orderv1.ErrorCode(338)); got != ordercode.CellBookFull {
		t.Fatalf("Name(338) = %q", got)
	}
	for _, name := range []string{"CELL_BOOK_FULL", "ERROR_CODE_CELL_BOOK_FULL"} {
		if got := ordercode.FromName(name); got != ordercode.CellBookFull {
			t.Fatalf("FromName(%q) = %q", name, got)
		}
	}
	order, err := TriggerFromProto(&triggersv1.Trigger{
		TriggerId:      5,
		TerminalReason: &triggersv1.Trigger_FailureReason{FailureReason: triggersv1.TriggerFailureReason(322)},
	})
	if err != nil {
		t.Fatal(err)
	}
	if order.FailureReason != "cell_book_full" {
		t.Fatalf("trigger failure reason = %q", order.FailureReason)
	}
}

// A fire refused because the book was full reads cell_book_full too.
func TestAFireRefusedForAFullBookReadsCellBookFull(t *testing.T) {
	reason := triggersv1.TriggerFailureReason(322)
	event := TriggerEventMessageFromProto(&triggersv1.TriggerEvent{
		TriggerId:         5,
		EventType:         triggersv1.TriggerEventType_EVENT_FIRE_REFUSED,
		FireRefusalReason: &reason,
	})
	if event.FireRefusalReason != "cell_book_full" {
		t.Fatalf("fire refusal reason = %q", event.FireRefusalReason)
	}
}
