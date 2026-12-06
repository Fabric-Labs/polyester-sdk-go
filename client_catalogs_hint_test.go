package polyester_test

import (
	"context"
	stderrors "errors"
	"strings"
	"testing"

	polyester "github.com/Fabric-Labs/polyester-sdk-go"
	"github.com/Fabric-Labs/polyester-sdk-go/auth"
	sdkerrors "github.com/Fabric-Labs/polyester-sdk-go/errors"
	"github.com/Fabric-Labs/polyester-sdk-go/services"
)

// With SkipCatalogHydration set, a call that names a market by symbol cannot
// resolve it. The refusal tells a Go caller how to load the catalogs. A managed book needs them even with a SymbolID, for its quantity scale.
func TestSymbolRefusalWithoutCatalogsNamesBothRemedies(t *testing.T) {
	client, err := polyester.New(polyester.Config{
		// Closed loopback ports: nothing can be reached, and nothing must be.
		APIURL:               "http://127.0.0.1:9",
		WSURL:                "ws://127.0.0.1:9",
		SkipCatalogHydration: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = client.Close() }()
	ctx := context.Background()

	_, subscribeErr := client.Orderbook.CreateSubscription(ctx, services.CreateSubscriptionOptions{Symbol: "BTC-USDT", Depth: 50})
	id := uint32(1)
	_, byIDErr := client.Orderbook.CreateSubscription(ctx, services.CreateSubscriptionOptions{Symbol: "BTC-USDT", SymbolID: &id, Depth: 50})
	_, getErr := client.Orderbook.Get(ctx, "BTC-USDT", 50)
	for _, tc := range []struct {
		name     string
		err      error
		remedies []string
	}{
		{"Orderbook.CreateSubscription", subscribeErr, []string{"SkipCatalogHydration unset", "WaitForCatalogs", "SymbolID does not replace the catalog"}},
		{"Orderbook.CreateSubscription with SymbolID", byIDErr, []string{"SkipCatalogHydration unset", "WaitForCatalogs"}},
		{"Orderbook.Get", getErr, []string{"SkipCatalogHydration unset", "WaitForCatalogs"}},
	} {
		name, err := tc.name, tc.err
		if err == nil {
			t.Fatalf("%s by symbol without catalogs succeeded", name)
		}
		for _, remedy := range tc.remedies {
			if !strings.Contains(err.Error(), remedy) {
				t.Errorf("%s: %q does not name %q", name, err, remedy)
			}
		}
	}
}

// With SkipCatalogHydration set, a call given both a symbol and a symbol_id
// cannot check that they name one market, so it is refused before sending
// rather than reading the symbol_id's market, which could be another one.
func TestSymbolAndIDWithoutCatalogsAreRefusedBeforeSending(t *testing.T) {
	client, err := polyester.New(polyester.Config{
		// Closed loopback ports: a request sent would fail with a transport
		// error, not a validation error.
		APIKeyID:             "ak_test",
		APIPrivateKey:        auth.GenerateEd25519Keypair().SecretKeyHex,
		APIURL:               "http://127.0.0.1:9",
		WSURL:                "ws://127.0.0.1:9",
		SkipCatalogHydration: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = client.Close() }()
	ctx := context.Background()
	symbol, id := "LTC-USDT", uint32(5)

	_, tradesErr := client.Trades.List(ctx, nil, nil, &symbol, &id, 0, nil, nil)
	_, statsErr := client.ProfitAndLoss.GetTradingStatistics(ctx, services.ProfitAndLossParams{Window: "days_7", Symbol: &symbol, SymbolID: &id})
	for name, err := range map[string]error{"Trades.List": tradesErr, "ProfitAndLoss.GetTradingStatistics": statsErr} {
		var validation *sdkerrors.ValidationError
		if !stderrors.As(err, &validation) {
			t.Fatalf("%s with LTC-USDT and symbol_id 5 without catalogs: %v; want *errors.ValidationError", name, err)
		}
		for _, remedy := range []string{"symbol or symbol_id", "SkipCatalogHydration unset", "WaitForCatalogs"} {
			if !strings.Contains(err.Error(), remedy) {
				t.Errorf("%s: %q does not name %q", name, err, remedy)
			}
		}
	}
}
