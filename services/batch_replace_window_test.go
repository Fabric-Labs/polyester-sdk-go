package services

import (
	"os"
	"strings"
	"testing"
	"time"
)

// The batch replace status window is the one the contract states for
// GetBatchReplaceStatus: 90 seconds from acceptance.
func TestBatchReplaceStatusWindowIsTheContracts(t *testing.T) {
	docs, err := os.ReadFile("../gen/orders/v1/ordersv1connect/orders_read.connect.go")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(docs), "retained\n\t// for 90 seconds from its acceptance") {
		t.Fatal("the contract no longer states a 90 second batch replace status window")
	}
	if batchReplaceStatusWindow != 90*time.Second {
		t.Fatalf("batchReplaceStatusWindow = %v, want 90s", batchReplaceStatusWindow)
	}
}
