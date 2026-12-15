package polyester

import (
	"context"
	stderrors "errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/Fabric-Labs/polyester-sdk-go/auth"
	sdkerrors "github.com/Fabric-Labs/polyester-sdk-go/errors"
	"github.com/Fabric-Labs/polyester-sdk-go/models"
	"github.com/Fabric-Labs/polyester-sdk-go/services"
)

// After Close, every call on every service, signed or public, an order create
// and cancel included, returns an SDK error before anything is sent, through
// service handles taken before the close too. Close stays idempotent.
func TestCallsAfterCloseAreRefusedBeforeAnythingIsSent(t *testing.T) {
	var requests atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests.Add(1)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusNotImplemented)
		_, _ = io.WriteString(w, `{"code":"unimplemented","message":"test server"}`)
	}))
	t.Cleanup(srv.Close)
	keypair := auth.GenerateEd25519Keypair()
	client, err := New(Config{APIURL: srv.URL, APIKeyID: "ak_close", APIPrivateKey: keypair.SecretKeyHex, SkipCatalogHydration: true})
	if err != nil {
		t.Fatal(err)
	}
	if err := client.Catalogs.HydrateSpotConfig(map[string]any{"pairs": []any{
		map[string]any{"symbol": "BTC-USDT", "symbol_id": float64(1), "base_quantity_scale": float64(8), "quote_quantity_scale": float64(6)},
	}}); err != nil {
		t.Fatal(err)
	}
	orders, triggers := client.Orders, client.Triggers
	if err := client.Close(); err != nil {
		t.Fatal(err)
	}
	if err := client.Close(); err != nil {
		t.Fatalf("second Close: %v", err)
	}

	ctx := context.Background()
	symbol := "BTC-USDT"
	price := models.PriceFromDecimal("100")
	calls := map[string]func() error{
		"Orders.Create": func() error {
			_, err := orders.Create(ctx, models.CreateOrderRequest{
				Symbol: &symbol, Side: "buy", OrderType: "limit", Qty: models.QtyFromDecimal("0.01"), Price: &price,
			}, nil)
			return err
		},
		"Orders.Cancel": func() error {
			_, err := orders.Cancel(ctx, nil, models.OrderKeyByID("ord_A"), nil, nil, nil)
			return err
		},
		"Triggers.Cancel": func() error {
			_, err := triggers.Cancel(ctx, nil, "trg_A", nil)
			return err
		},
		"StopAllTrading": func() error {
			_, err := client.StopAllTrading(ctx, nil, services.StopAllTradingScope{})
			return err
		},
		"Balances.List": func() error {
			_, err := client.Balances.List(ctx, nil, nil)
			return err
		},
		"MarketData.GetSpotConfig": func() error {
			_, err := client.MarketData.GetSpotConfig(ctx)
			return err
		},
	}
	for name, call := range calls {
		err := call()
		if err == nil || !strings.Contains(err.Error(), "client is closed") {
			t.Errorf("%s after Close: err = %v, want the client is closed", name, err)
		}
		if !stderrors.Is(err, sdkerrors.ErrPolyester) {
			t.Errorf("%s after Close: err %T is not an SDK error", name, err)
		}
		if !stderrors.Is(err, sdkerrors.ErrClientClosed) {
			t.Errorf("%s after Close: err %T is not ErrClientClosed", name, err)
		}
		// Nothing was sent: the outcome is known, and this client won't send it.
		if sdkerrors.MutationOutcomeUnknown(err) || sdkerrors.IsRetryable(err) {
			t.Errorf("%s after Close: outcome unknown %v, retryable %v; want neither", name,
				sdkerrors.MutationOutcomeUnknown(err), sdkerrors.IsRetryable(err))
		}
	}
	if n := requests.Load(); n != 0 {
		t.Fatalf("%d requests reached the server after Close", n)
	}
}
