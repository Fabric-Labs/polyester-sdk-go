package orderbook

import (
	"testing"

	"github.com/Fabric-Labs/polyester-sdk-go/models"
)

func restartingReset() models.OrderBookDeltaUpdate {
	return models.OrderBookDeltaUpdate{
		BookSeqStart: "0", BookSeqEnd: "1", Reset: true,
		Bids: []models.PriceQtyPair{{PriceTicks: 100, QtyScaled: 1}},
	}
}

func TestApplyDeltaLiveResetRestartingTheSequenceReplacesTheBook(t *testing.T) {
	bids, asks := BookSide{100: 101}, BookSide{101: 2}
	seq, outOfSequence := ApplyDelta(bids, asks, 101, restartingReset())
	if seq != 1 || outOfSequence {
		t.Fatalf("seq=%d outOfSequence=%v", seq, outOfSequence)
	}
	if len(bids) != 1 || bids[100] != 1 || len(asks) != 0 {
		t.Fatalf("bids=%v asks=%v", bids, asks)
	}
}

func TestApplyBufferedDeltaResetBehindTheSnapshotIsDropped(t *testing.T) {
	bids, asks := BookSide{100: 101}, BookSide{101: 2}
	seq, outOfSequence := ApplyBufferedDelta(bids, asks, 101, restartingReset())
	if seq != 101 || outOfSequence {
		t.Fatalf("seq=%d outOfSequence=%v", seq, outOfSequence)
	}
	if len(bids) != 1 || bids[100] != 101 || len(asks) != 1 || asks[101] != 2 {
		t.Fatalf("bids=%v asks=%v", bids, asks)
	}
}
