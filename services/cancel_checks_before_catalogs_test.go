package services

import (
	"context"
	"errors"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Fabric-Labs/polyester-sdk-go/auth"
	"github.com/Fabric-Labs/polyester-sdk-go/catalogs"
	sdkerrors "github.com/Fabric-Labs/polyester-sdk-go/errors"
	"github.com/Fabric-Labs/polyester-sdk-go/internal/hardening"
	"github.com/Fabric-Labs/polyester-sdk-go/transport"
)

// newCatalogStateOrders builds an OrdersService against a server that counts
// every request, with a catalog load that failed or never finishes.
func newCatalogStateOrders(t *testing.T, state string) (*OrdersService, *atomic.Int64) {
	t.Helper()
	var sent atomic.Int64
	srv := hardening.NewTestServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		sent.Add(1)
		w.WriteHeader(http.StatusInternalServerError)
	}))
	t.Cleanup(srv.Close)
	creds, err := auth.LoadCredentials("ak_test", auth.GenerateEd25519Keypair().SecretKeyHex.Reveal(), false)
	if err != nil {
		t.Fatal(err)
	}
	cfg := transport.DefaultConfig()
	cfg.APIURL = srv.URL
	cats := catalogs.NewManager()
	_ = cats.BeginHydration()
	done := make(chan struct{})
	lastError := func() error { return nil }
	if state == "failed" {
		close(done)
		lastError = func() error { return errors.New("spot config unavailable") }
	}
	return NewOrdersService(transport.NewFactory(cfg, creds, nil), cats, nil, nil, nil, done, lastError), &sent
}

// An input the SDK refuses on its own is refused before the catalogs are
// awaited, also when a symbol is given: a failed or pending catalog load
// must never hide the refusal behind a catalog error or a wait.
func TestCancelAllInputChecksRunBeforeTheCatalogWait(t *testing.T) {
	symbol := "BTC-USDT"
	str := func(v string) *string { return &v }
	cases := map[string]func(context.Context, *OrdersService) error{
		"CancelAllWith side empty": func(ctx context.Context, s *OrdersService) error {
			_, err := s.CancelAllWith(ctx, nil, CancelAllParams{Symbol: &symbol, Side: str(""), DryRun: true})
			return err
		},
		"CancelAllWith side both": func(ctx context.Context, s *OrdersService) error {
			_, err := s.CancelAllWith(ctx, nil, CancelAllParams{Symbols: []string{symbol}, Side: str("both"), DryRun: true})
			return err
		},
		"CancelAllWith sub-account": func(ctx context.Context, s *OrdersService) error {
			_, err := s.CancelAllWith(ctx, nil, CancelAllParams{Symbol: &symbol, SubAccountID: str("not-an-id!"), DryRun: true})
			return err
		},
		"CancelAllAfterWith side empty": func(ctx context.Context, s *OrdersService) error {
			_, err := s.CancelAllAfterWith(ctx, nil, CancelAllAfterParams{TimeoutSec: 30, Symbol: &symbol, Side: str("")})
			return err
		},
		"CancelAllAfterWith side both": func(ctx context.Context, s *OrdersService) error {
			_, err := s.CancelAllAfterWith(ctx, nil, CancelAllAfterParams{TimeoutSec: 30, Symbol: &symbol, Side: str("both")})
			return err
		},
		"CancelAllAfterWith timeout": func(ctx context.Context, s *OrdersService) error {
			_, err := s.CancelAllAfterWith(ctx, nil, CancelAllAfterParams{TimeoutSec: 5, Symbol: &symbol})
			return err
		},
		"CancelAllAfterWith sub-account": func(ctx context.Context, s *OrdersService) error {
			_, err := s.CancelAllAfterWith(ctx, nil, CancelAllAfterParams{TimeoutSec: 30, Symbol: &symbol, SubAccountID: str("not-an-id!")})
			return err
		},
		"CancelAllAfterWith request ID": func(ctx context.Context, s *OrdersService) error {
			_, err := s.CancelAllAfterWith(ctx, nil, CancelAllAfterParams{TimeoutSec: 30, Symbol: &symbol, RequestID: str("bad!key")})
			return err
		},
	}
	for _, state := range []string{"failed", "pending"} {
		for name, call := range cases {
			t.Run(state+"/"+name, func(t *testing.T) {
				orders, sent := newCatalogStateOrders(t, state)
				ctx, cancel := context.WithTimeout(context.Background(), time.Second)
				defer cancel()
				err := call(ctx, orders)
				var validation *sdkerrors.ValidationError
				if !errors.As(err, &validation) {
					t.Fatalf("err = %v, want *errors.ValidationError before the catalog wait", err)
				}
				if n := sent.Load(); n != 0 {
					t.Fatalf("sent %d requests", n)
				}
			})
		}
	}
}
