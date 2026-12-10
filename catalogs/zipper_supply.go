package catalogs

import (
	"time"

	"github.com/Fabric-Labs/polyester-sdk-go/models"
)

func sameTime(a, b *time.Time) bool {
	return (a == nil) == (b == nil) && (a == nil || a.Equal(*b))
}

// PatchZipperCatalogSupply returns a catalog copy with supply updates
// applied: each route's Supply, SupplyStatus and SupplyObservedAt.
func PatchZipperCatalogSupply(catalog *models.ZipperCatalogData, updates []models.ZippedAssetSupplyUpdate) *models.ZipperCatalogData {
	if catalog == nil || len(updates) == 0 {
		return catalog
	}
	byID := map[uint32]models.ZippedAssetSupplyUpdate{}
	for _, u := range updates {
		byID[u.ZippedAssetID] = u
	}
	changed := false
	assets := make([]models.ZipperEnrichedAssetConfig, len(catalog.Assets))
	copy(assets, catalog.Assets)
	for i, asset := range assets {
		chains := make([]models.ZipperEnrichedAssetChain, len(asset.Chains))
		copy(chains, asset.Chains)
		for j, chain := range chains {
			update, ok := byID[chain.ZippedAssetID]
			if !ok {
				continue
			}
			patched := chain
			patched.Supply = update.Supply
			patched.SupplyStatus = update.Status
			patched.SupplyObservedAt = update.ObservedAt
			if patched.Supply != chain.Supply || patched.SupplyStatus != chain.SupplyStatus || !sameTime(patched.SupplyObservedAt, chain.SupplyObservedAt) {
				chains[j] = patched
				changed = true
			}
		}
		assets[i].Chains = chains
	}
	if !changed {
		return catalog
	}
	out := *catalog
	out.Assets = assets
	return &out
}

// PatchDepositWithdrawConfigSupply returns config with each updated route's
// Supply, SupplyStatus and SupplyObservedAt, as PatchZipperCatalogSupply
// patches the typed catalog built from it. It returns config itself when
// nothing changes. The patched config is a copy: a slice handed out earlier
// is never changed under its reader. TsMs stays the server's.
func PatchDepositWithdrawConfigSupply(config *models.DepositWithdrawConfig, updates []models.ZippedAssetSupplyUpdate) *models.DepositWithdrawConfig {
	if config == nil || len(updates) == 0 {
		return config
	}
	byID := map[uint32]models.ZippedAssetSupplyUpdate{}
	for _, u := range updates {
		byID[u.ZippedAssetID] = u
	}
	changed := false
	assets := make([]models.ZipperAssetConfig, len(config.Assets))
	copy(assets, config.Assets)
	for i, asset := range assets {
		var variants []models.ZipperAssetChainVariant
		for j, variant := range asset.Variants {
			update, ok := byID[variant.ZippedAssetID]
			if !ok || (update.Supply == variant.Supply && update.Status == variant.SupplyStatus && sameTime(update.ObservedAt, variant.SupplyObservedAt)) {
				continue
			}
			if variants == nil {
				variants = make([]models.ZipperAssetChainVariant, len(asset.Variants))
				copy(variants, asset.Variants)
			}
			variants[j].Supply = update.Supply
			variants[j].SupplyStatus = update.Status
			variants[j].SupplyObservedAt = update.ObservedAt
		}
		if variants != nil {
			assets[i].Variants = variants
			changed = true
		}
	}
	if !changed {
		return config
	}
	out := *config
	out.Assets = assets
	return &out
}
