package marketoverview

import (
	"errors"
	"testing"

	sdkerrors "github.com/Fabric-Labs/polyester-sdk-go/errors"
	"github.com/Fabric-Labs/polyester-sdk-go/models"
)

func rows(id uint32) []models.MarketOverviewEntry {
	return []models.MarketOverviewEntry{{SymbolID: id}}
}

// With OnEvent set, a queue nobody has read keeps the newest views; reading
// it through Updates() restores the fail-closed overflow.
func TestEnqueueKeepsTheNewestViewsUntilUpdatesIsRead(t *testing.T) {
	sub := NewSubscription(nil)
	sub.SetOnEventSet(true)
	for id := uint32(1); id <= 60; id++ {
		if !sub.Enqueue(rows(id)) {
			t.Fatalf("view %d refused: %v", id, sub.Err())
		}
	}
	updates := sub.Updates()
	if first := <-updates; first[0].SymbolID != 11 {
		t.Fatalf("oldest kept view %d, want 11", first[0].SymbolID)
	}
	if !sub.Enqueue(rows(61)) {
		t.Fatal("a free slot refused a view")
	}
	if sub.Enqueue(rows(62)) {
		t.Fatal("a full queue that is read accepted a view")
	}
	var overflow *sdkerrors.QueueOverflowError
	if !errors.As(sub.Err(), &overflow) {
		t.Fatalf("want QueueOverflowError, got %v", sub.Err())
	}
}

func TestEnqueueWithoutOnEventFailsOnOverflow(t *testing.T) {
	sub := NewSubscription(nil)
	for id := uint32(1); id <= 50; id++ {
		sub.Enqueue(rows(id))
	}
	if sub.Enqueue(rows(51)) {
		t.Fatal("a full queue accepted a view")
	}
	var overflow *sdkerrors.QueueOverflowError
	if !errors.As(sub.Err(), &overflow) {
		t.Fatalf("want QueueOverflowError, got %v", sub.Err())
	}
}
