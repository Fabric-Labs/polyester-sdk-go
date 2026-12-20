package decode_test

import (
	"testing"

	"github.com/Fabric-Labs/polyester-sdk-go/codecs/decode"
	zipperv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/chain/zipper/v1"
)

// A route carries its zipped-asset group ID as the server sends it, the ID
// GetZippedAssetSupplyGroup reads; a route without one keeps it empty.
func TestDepositWithdrawConfigRouteCarriesItsGroupID(t *testing.T) {
	cfg, err := decode.DepositWithdrawConfigFromProto(&zipperv1.GetDepositWithdrawConfigResponse{
		Assets: []*zipperv1.AssetConfig{{
			Asset:    "USDT",
			LedgerId: 11,
			Variants: []*zipperv1.AssetChainVariant{
				{ZippedAssetId: 11, ChainId: 1, GroupId: "usdt-stable-group"},
				{ZippedAssetId: 12, ChainId: 2},
			},
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	variants := cfg.Assets[0].Variants
	if variants[0].GroupID != "usdt-stable-group" || variants[1].GroupID != "" {
		t.Fatalf("group IDs = %q, %q", variants[0].GroupID, variants[1].GroupID)
	}
}
