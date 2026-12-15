package polyester_test

import (
	"context"
	stderrors "errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	polyester "github.com/Fabric-Labs/polyester-sdk-go"
	"github.com/Fabric-Labs/polyester-sdk-go/auth"
	sdkerrors "github.com/Fabric-Labs/polyester-sdk-go/errors"
	"github.com/Fabric-Labs/polyester-sdk-go/models"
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
// Given the symbol_id alone, the same call needs no catalog and is sent.
func TestSymbolAndIDWithoutCatalogsAreRefusedBeforeSending(t *testing.T) {
	var requests atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests.Add(1)
		http.Error(w, "unexpected request", http.StatusServiceUnavailable)
	}))
	defer srv.Close()
	client, err := polyester.New(polyester.Config{
		APIKeyID:             "ak_test",
		APIPrivateKey:        auth.GenerateEd25519Keypair().SecretKeyHex,
		APIURL:               srv.URL,
		WSURL:                "ws" + strings.TrimPrefix(srv.URL, "http"),
		SkipCatalogHydration: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = client.Close() }()
	ctx := context.Background()
	ltc := "LTC-USDT"

	calls := map[string]func(symbol *string, id *uint32) error{
		"Trades.List": func(symbol *string, id *uint32) error {
			_, err := client.Trades.List(ctx, nil, nil, symbol, id, 0, nil, nil)
			return err
		},
		"ProfitAndLoss.Get": func(symbol *string, id *uint32) error {
			_, err := client.ProfitAndLoss.Get(ctx, services.ProfitAndLossParams{Window: "days_7", Symbol: symbol, SymbolID: id})
			return err
		},
		"ProfitAndLoss.GetTradingStatistics": func(symbol *string, id *uint32) error {
			_, err := client.ProfitAndLoss.GetTradingStatistics(ctx, services.ProfitAndLossParams{Window: "days_7", Symbol: symbol, SymbolID: id})
			return err
		},
		"Alerts.List": func(symbol *string, id *uint32) error {
			_, err := client.Alerts.List(ctx, services.ListAlertsParams{Symbol: symbol, SymbolID: id})
			return err
		},
		"Heatmap.Get": func(symbol *string, id *uint32) error {
			_, err := client.Heatmap.Get(ctx, symbol, id, "1m", 50, 10, "close", nil, nil, nil)
			return err
		},
		"Orders.Cancel": func(symbol *string, id *uint32) error {
			_, err := client.Orders.Cancel(ctx, nil, models.OrderKeyByID("ord_2"), symbol, id, nil)
			return err
		},
		"Orders.ListHistory": func(symbol *string, id *uint32) error {
			_, err := client.Orders.ListHistory(ctx, nil, nil, symbol, id, nil, 0, false, false, nil)
			return err
		},
	}
	for name, call := range calls {
		t.Run(name, func(t *testing.T) {
			id := uint32(5)
			before := requests.Load()
			err := call(&ltc, &id)
			if sent := requests.Load() - before; sent != 0 {
				t.Fatalf("sent %d requests for LTC-USDT and symbol_id 5 without catalogs", sent)
			}
			var validation *sdkerrors.ValidationError
			if !stderrors.As(err, &validation) {
				t.Fatalf("LTC-USDT and symbol_id 5 without catalogs: %v; want *errors.ValidationError", err)
			}
			for _, remedy := range []string{"symbol or symbol_id", "SkipCatalogHydration unset", "WaitForCatalogs"} {
				if !strings.Contains(err.Error(), remedy) {
					t.Errorf("%q does not name %q", err, remedy)
				}
			}
			before = requests.Load()
			idErr := call(nil, &id)
			if requests.Load() == before {
				t.Fatalf("symbol_id 5 alone without catalogs was not sent: %v", idErr)
			}
		})
	}
}
