package orderbook

import (
	"errors"
	"strconv"
	"testing"

	sdkerrors "github.com/Fabric-Labs/polyester-sdk-go/errors"
	"github.com/Fabric-Labs/polyester-sdk-go/models"
)

func TestOrderbookEnqueueFailsOnOverflow(t *testing.T) {
	sub := &Subscription{
		updates: make(chan models.OrderbookData, 1),
	}
	if !sub.Enqueue(models.OrderbookData{Symbol: "BTCUSDT"}) {
		t.Fatal("expected first enqueue to succeed")
	}
	if sub.Enqueue(models.OrderbookData{Symbol: "ETHUSDT"}) {
		t.Fatal("expected overflow to fail")
	}
	var overflow *sdkerrors.QueueOverflowError
	if !errors.As(sub.Err(), &overflow) {
		t.Fatalf("expected QueueOverflowError, got %v", sub.Err())
	}
}

// With OnEvent set, a queue nobody has read keeps the newest views; reading
// it through Updates() restores the fail-closed overflow.
func TestOrderbookEnqueueKeepsTheNewestViewsUntilUpdatesIsRead(t *testing.T) {
	sub := NewSubscription(nil, nil)
	sub.SetOnEventSet(true)
	view := func(n int) models.OrderbookData { return models.OrderbookData{Symbol: strconv.Itoa(n)} }
	for n := 1; n <= 230; n++ {
		if !sub.Enqueue(view(n)) {
			t.Fatalf("view %d refused: %v", n, sub.Err())
		}
	}
	updates := sub.Updates()
	if first := <-updates; first.Symbol != "31" {
		t.Fatalf("oldest kept view %s, want 31", first.Symbol)
	}
	if !sub.Enqueue(view(231)) {
		t.Fatal("a free slot refused a view")
	}
	if sub.Enqueue(view(232)) {
		t.Fatal("a full queue that is read accepted a view")
	}
	var overflow *sdkerrors.QueueOverflowError
	if !errors.As(sub.Err(), &overflow) {
		t.Fatalf("want QueueOverflowError, got %v", sub.Err())
	}
}
