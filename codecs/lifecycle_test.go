package codecs_test

import (
	"testing"

	"github.com/Fabric-Labs/polyester-sdk-go/codecs"
	lifecyclev1 "github.com/Fabric-Labs/polyester-sdk-go/gen/chain/lifecycle/v1"
)

func TestTxLookupKindFromLabel(t *testing.T) {
	if got, err := codecs.TxLookupKindFromLabel("any"); err != nil || got != lifecyclev1.TxLookupKind_TX_ANY {
		t.Fatalf("any: got %v, %v", got, err)
	}
	if got, err := codecs.TxLookupKindFromLabel("source"); err != nil || got != lifecyclev1.TxLookupKind_TX_SOURCE {
		t.Fatalf("source: got %v, %v", got, err)
	}
	for _, label := range []string{"", "soruce", "SOURCE", "TX_ANY", "unspecified", "any "} {
		if got, err := codecs.TxLookupKindFromLabel(label); err == nil {
			t.Errorf("%q: got %v, want a refusal", label, got)
		}
	}
}
