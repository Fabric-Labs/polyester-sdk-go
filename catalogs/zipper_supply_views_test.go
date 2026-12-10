package catalogs

import (
	"testing"
	"time"

	"github.com/Fabric-Labs/polyester-sdk-go/models"
)

var (
	supplyLoadedAt  = time.Date(2026, 12, 9, 20, 49, 2, 19609000, time.UTC)
	supplyUpdatedAt = time.Date(2026, 12, 9, 20, 49, 54, 929442000, time.UTC)
)

// supplyViewsManager is a manager whose funding config lists routes 3 and 8,
// both available since supplyLoadedAt, and any extra variants.
func supplyViewsManager(t *testing.T, extra ...models.ZipperAssetChainVariant) *Manager {
	t.Helper()
	loaded := supplyLoadedAt
	m := NewManager()
	err := m.HydrateDepositWithdrawConfig(&models.DepositWithdrawConfig{
		Chains: []models.ZipperChainConfig{{ChainID: 1, Code: "eth", Name: "Ethereum"}},
		Assets: []models.ZipperAssetConfig{{
			Asset: "USDT", LedgerID: 42, QuantityScale: 6,
			Variants: append([]models.ZipperAssetChainVariant{
				{ZippedAssetID: 3, ChainID: 1, Supply: "26731161.624958", SupplyStatus: models.SupplyStatusAvailable, SupplyObservedAt: &loaded},
				{ZippedAssetID: 8, ChainID: 1, Supply: "7772628.683075", SupplyStatus: models.SupplyStatusAvailable, SupplyObservedAt: &loaded},
			}, extra...),
		}},
		TsMs: 1_796_849_342_000,
	})
	if err != nil {
		t.Fatal(err)
	}
	return m
}

type supplyView struct {
	supply, status string
	observedAt     time.Time
}

func viewOf(supply, status string, observedAt *time.Time) supplyView {
	v := supplyView{supply: supply, status: status}
	if observedAt != nil {
		v.observedAt = *observedAt
	}
	return v
}

// supplyViews is route id's supply in each view of the funding config: the
// typed zipper catalog, DepositWithdrawConfig and the ZipperConfig map.
func supplyViews(t *testing.T, m *Manager, id uint32) map[string]supplyView {
	t.Helper()
	views := map[string]supplyView{}
	for _, asset := range m.Zipper.Assets {
		for _, chain := range asset.Chains {
			if chain.ZippedAssetID == id {
				views["zipper"] = viewOf(chain.Supply, chain.SupplyStatus, chain.SupplyObservedAt)
			}
		}
	}
	for _, asset := range m.DepositWithdrawConfig.Assets {
		for _, variant := range asset.Variants {
			if variant.ZippedAssetID == id {
				views["deposit_withdraw_config"] = viewOf(variant.Supply, variant.SupplyStatus, variant.SupplyObservedAt)
			}
		}
	}
	raw, ok := m.ZipperConfig()["assets"].([]models.ZipperAssetConfig)
	if !ok {
		t.Fatalf("ZipperConfig assets: %T", m.ZipperConfig()["assets"])
	}
	for _, asset := range raw {
		for _, variant := range asset.Variants {
			if variant.ZippedAssetID == id {
				views["zipper_config"] = viewOf(variant.Supply, variant.SupplyStatus, variant.SupplyObservedAt)
			}
		}
	}
	return views
}

func requireEveryView(t *testing.T, m *Manager, id uint32, want supplyView) {
	t.Helper()
	views := supplyViews(t, m, id)
	for _, name := range []string{"zipper", "deposit_withdraw_config", "zipper_config"} {
		got, ok := views[name]
		if !ok {
			t.Fatalf("route %d missing from %s", id, name)
		}
		if got.supply != want.supply || got.status != want.status || !got.observedAt.Equal(want.observedAt) {
			t.Errorf("route %d in %s = %+v, want %+v", id, name, got, want)
		}
	}
}

// A supply update the stream patches into the catalogs reaches every view of
// the funding config; a route the update does not name keeps its values in
// all of them, and the config's TsMs stays the server's.
func TestPatchZipperSupplyReachesEveryView(t *testing.T) {
	m := supplyViewsManager(t)
	before := m.ZipperConfig()["assets"].([]models.ZipperAssetConfig)
	updated := supplyUpdatedAt
	if !m.PatchZipperSupply([]models.ZippedAssetSupplyUpdate{{
		ZippedAssetID: 3, Supply: "26731157.344958", Status: models.SupplyStatusAvailable, ObservedAt: &updated,
	}}) {
		t.Fatal("PatchZipperSupply reported no change")
	}
	requireEveryView(t, m, 3, supplyView{"26731157.344958", models.SupplyStatusAvailable, supplyUpdatedAt})
	requireEveryView(t, m, 8, supplyView{"7772628.683075", models.SupplyStatusAvailable, supplyLoadedAt})
	if m.DepositWithdrawConfig.TsMs != 1_796_849_342_000 {
		t.Errorf("TsMs = %d, want the server's", m.DepositWithdrawConfig.TsMs)
	}
	// A view read before the patch is not changed under its reader.
	if before[0].Variants[0].Supply != "26731161.624958" {
		t.Errorf("an earlier ZipperConfig changed: %s", before[0].Variants[0].Supply)
	}
}

// A stale update reads stale in every view.
func TestPatchZipperSupplyStaleReachesEveryView(t *testing.T) {
	m := supplyViewsManager(t)
	loaded := supplyLoadedAt
	m.PatchZipperSupply([]models.ZippedAssetSupplyUpdate{{
		ZippedAssetID: 8, Supply: "7772628.683075", Status: models.SupplyStatusStale, ObservedAt: &loaded,
	}})
	requireEveryView(t, m, 8, supplyView{"7772628.683075", models.SupplyStatusStale, supplyLoadedAt})
}

// An update that changes nothing leaves the config as it was.
func TestPatchZipperSupplyUnchangedKeepsTheConfig(t *testing.T) {
	m := supplyViewsManager(t)
	before := m.DepositWithdrawConfig
	loaded := supplyLoadedAt
	if m.PatchZipperSupply([]models.ZippedAssetSupplyUpdate{{
		ZippedAssetID: 3, Supply: "26731161.624958", Status: models.SupplyStatusAvailable, ObservedAt: &loaded,
	}}) {
		t.Fatal("PatchZipperSupply reported a change")
	}
	if m.DepositWithdrawConfig != before {
		t.Error("an unchanged update replaced DepositWithdrawConfig")
	}
}

// A route on a chain the config does not list is in DepositWithdrawConfig and
// ZipperConfig but not in the typed zipper catalog. An update naming only it
// still patches the config and reports a change.
func TestPatchZipperSupplyReachesARouteOnAnUnlistedChain(t *testing.T) {
	loaded := supplyLoadedAt
	m := supplyViewsManager(t, models.ZipperAssetChainVariant{
		ZippedAssetID: 9, ChainID: 99, Supply: "5", SupplyStatus: models.SupplyStatusAvailable, SupplyObservedAt: &loaded,
	})
	if _, ok := supplyViews(t, m, 9)["zipper"]; ok {
		t.Fatal("route 9 on unlisted chain 99 is in the typed zipper catalog")
	}
	updated := supplyUpdatedAt
	if !m.PatchZipperSupply([]models.ZippedAssetSupplyUpdate{{
		ZippedAssetID: 9, Supply: "6", Status: models.SupplyStatusAvailable, ObservedAt: &updated,
	}}) {
		t.Fatal("PatchZipperSupply reported no change")
	}
	views := supplyViews(t, m, 9)
	want := supplyView{"6", models.SupplyStatusAvailable, supplyUpdatedAt}
	for _, name := range []string{"deposit_withdraw_config", "zipper_config"} {
		got, ok := views[name]
		if !ok {
			t.Fatalf("route 9 missing from %s", name)
		}
		if got.supply != want.supply || got.status != want.status || !got.observedAt.Equal(want.observedAt) {
			t.Errorf("route 9 in %s = %+v, want %+v", name, got, want)
		}
	}
	requireEveryView(t, m, 3, supplyView{"26731161.624958", models.SupplyStatusAvailable, supplyLoadedAt})
}
