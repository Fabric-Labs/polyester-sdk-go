package polyester

import (
	"context"
	stderrors "errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/Fabric-Labs/polyester-sdk-go/errors"
	"github.com/Fabric-Labs/polyester-sdk-go/models"
)

// The client's catalogs floor a quantity, and an order on another pair
// refuses the result before sending.
func TestClientCatalogsFloorAQuantityForOnePair(t *testing.T) {
	var requests atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		http.Error(w, "unexpected request", http.StatusTeapot)
	}))
	t.Cleanup(srv.Close)
	client, err := New(Config{APIURL: srv.URL, SkipCatalogHydration: true})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = client.Close() })

	_, err = client.Catalogs.FloorQuantityForSymbol("DOGE-USDT", models.QtyFromDecimal("1"))
	var validation *errors.ValidationError
	if !stderrors.As(err, &validation) || validation.Code != "" || !strings.Contains(validation.Msg, "spot catalog is not loaded") {
		t.Fatalf("before the catalog is loaded: err=%v, want an uncoded not-loaded refusal", err)
	}

	if err := client.Catalogs.HydrateSpotConfig(map[string]any{"pairs": []any{
		map[string]any{"symbol": "DOGE-USDT", "symbol_id": float64(7), "base_quantity_scale": float64(8), "step_size": "0.000001"},
		map[string]any{"symbol": "BTC-USDT", "symbol_id": float64(1), "base_quantity_scale": float64(8), "step_size": "0.00001"},
	}}); err != nil {
		t.Fatal(err)
	}
	qty, err := client.Catalogs.FloorQuantityForSymbol("DOGE-USDT", models.QtyFromDecimal("123.45678912"))
	if err != nil {
		t.Fatal(err)
	}
	if qty.Scaled() != 12_345_678_900 {
		t.Fatalf("Scaled() = %d, want 12345678900", qty.Scaled())
	}

	btc := "BTC-USDT"
	_, err = client.Orders.Create(context.Background(), models.CreateOrderRequest{
		Symbol: &btc, Side: "sell", OrderType: "market", Qty: models.QtyFromScaled(qty),
	}, nil)
	if !stderrors.As(err, &validation) || !strings.Contains(validation.Msg, "symbol mismatch") {
		t.Fatalf("a BTC-USDT order with a DOGE-USDT quantity: err=%v, want a symbol mismatch", err)
	}
	if n := requests.Load(); n != 0 {
		t.Fatalf("%d requests were sent, want none", n)
	}
}
