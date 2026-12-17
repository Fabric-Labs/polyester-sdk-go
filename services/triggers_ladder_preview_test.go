package services

import (
	"context"
	"slices"
	"testing"

	"github.com/Fabric-Labs/polyester-sdk-go/auth"
	"github.com/Fabric-Labs/polyester-sdk-go/catalogs"
	"github.com/Fabric-Labs/polyester-sdk-go/codecs"
	"github.com/Fabric-Labs/polyester-sdk-go/models"
	"github.com/Fabric-Labs/polyester-sdk-go/transport"
)

// PreviewLadder reads the pair's tick, step and minimums from the loaded
// catalogs and sends nothing: the service has no API to reach.
func TestPreviewLadderUsesThePairConstraints(t *testing.T) {
	cats := catalogs.NewManager()
	if err := cats.HydrateSpotConfig(map[string]any{"pairs": []any{map[string]any{
		"symbol": "BTC-USDT", "symbol_id": float64(5), "base_quantity_scale": float64(8), "quote_quantity_scale": float64(6),
		"tick_size": "0.01", "step_size": "0.001", "min_qty_base": "0.001", "min_notional_quote": "10",
		"max_open_orders_per_pair": float64(200),
	}}}); err != nil {
		t.Fatal(err)
	}
	creds, err := auth.LoadCredentials("ak_test", auth.GenerateEd25519Keypair().SecretKeyHex.Reveal(), false)
	if err != nil {
		t.Fatal(err)
	}
	cfg := transport.DefaultConfig()
	cfg.APIURL = "http://127.0.0.1:1"
	service := NewTriggersService(transport.NewFactory(cfg, creds, nil), cats, nil, nil, nil, nil, nil)
	low, high := models.PriceFromDecimal("59000"), models.PriceFromDecimal("61000")
	opts := codecs.CreateTriggerOptions{LadderPriceMin: &low, LadderPriceMax: &high, LadderLevels: new(int32(3)), LadderDistribution: new("exponential"), LadderRatioBps: new(uint32(20_000))}
	levels, err := service.PreviewLadder(context.Background(), "BTC-USDT", "buy", models.QtyFromDecimal("0.11"), false, opts)
	if err != nil {
		t.Fatal(err)
	}
	want := []codecs.LadderLevelPreview{{PriceTicks: 59_000_000_000_000, QtyScaled: 1_600_000}, {PriceTicks: 60_000_000_000_000, QtyScaled: 3_100_000}, {PriceTicks: 61_000_000_000_000, QtyScaled: 6_300_000}}
	if !slices.Equal(levels, want) {
		t.Fatalf("levels %+v, want %+v", levels, want)
	}
	// 0.0005 BTC is off the 0.001 step.
	if _, err := service.PreviewLadder(context.Background(), "BTC-USDT", "buy", models.QtyFromDecimal("0.0105"), false, opts); err == nil {
		t.Fatal("an off-step total previewed")
	}
}
