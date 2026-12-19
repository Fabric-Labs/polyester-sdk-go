package decode

import (
	"testing"

	overviewpb "github.com/Fabric-Labs/polyester-sdk-go/gen/marketoverview/v1"
	"google.golang.org/protobuf/encoding/protojson"
)

// A row's version reads exactly from binary and from ProtoJSON, where it is a
// decimal string, and is 0 when the server does not send it.
func TestMarketOverviewVersionReads(t *testing.T) {
	const version = uint64(1_800_000_000_123_456_789)
	message := &overviewpb.MarketOverview{SymbolId: 1, Version: version}
	entry, err := MarketOverviewEntryFromProto(message, nil)
	if err != nil || entry.Version != version {
		t.Fatalf("binary: version %d, err %v", entry.Version, err)
	}
	parsed := &overviewpb.MarketOverview{}
	if err := protojson.Unmarshal([]byte(`{"symbolId":1,"version":"1800000000123456789"}`), parsed); err != nil {
		t.Fatal(err)
	}
	if entry, err := MarketOverviewEntryFromProto(parsed, nil); err != nil || entry.Version != version {
		t.Fatalf("ProtoJSON: version %d, err %v", entry.Version, err)
	}
	if entry, err := MarketOverviewEntryFromProto(&overviewpb.MarketOverview{SymbolId: 1}, nil); err != nil || entry.Version != 0 {
		t.Fatalf("unset: version %d, err %v", entry.Version, err)
	}
}
