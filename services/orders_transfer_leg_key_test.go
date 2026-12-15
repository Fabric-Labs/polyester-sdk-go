package services

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"connectrpc.com/connect"
	"github.com/Fabric-Labs/polyester-sdk-go/auth"
	ledgerv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/ledger/v1"
	orderv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/orders/v1"
	"github.com/Fabric-Labs/polyester-sdk-go/gen/orders/v1/ordersv1connect"
	"github.com/Fabric-Labs/polyester-sdk-go/internal/hardening"
	"github.com/Fabric-Labs/polyester-sdk-go/models"
	"github.com/Fabric-Labs/polyester-sdk-go/transport"
)

// sharedTxIDPages lists, on its second page, the first page's leg again and
// two legs that share its tx_id but differ in IsDebit or AccountCode.
type sharedTxIDPages struct {
	ordersv1connect.UnimplementedOrdersReadServiceHandler
}

func leg(isDebit bool, account ledgerv1.AccountCode, txID string) *orderv1.OrderTransfer {
	return &orderv1.OrderTransfer{MatchId: 77, SymbolId: 1, AssetId: 2, IsDebit: isDebit, AccountCode: account, TxId: txID}
}

func (sharedTxIDPages) GetOrder(_ context.Context, r *connect.Request[orderv1.GetOrderRequest]) (*connect.Response[orderv1.GetOrderResponse], error) {
	order := &orderv1.Order{OrderId: 9, Status: orderv1.OrderStatus_FILLED, CumQtyScaled: 100}
	trading := ledgerv1.AccountCode_TRADING
	if r.Msg.GetPageToken() == "" {
		return connect.NewResponse(&orderv1.GetOrderResponse{
			Order:         order,
			Trades:        []*orderv1.UserTrade{{OrderId: 9, MatchId: 77, SymbolId: 1, QtyScaled: 60}},
			Transfers:     []*orderv1.OrderTransfer{leg(true, trading, "tx-7")},
			NextPageToken: "p2",
		}), nil
	}
	return connect.NewResponse(&orderv1.GetOrderResponse{
		Order:  order,
		Trades: []*orderv1.UserTrade{{OrderId: 9, MatchId: 78, SymbolId: 1, QtyScaled: 40}},
		Transfers: []*orderv1.OrderTransfer{
			// The same leg again: kept once.
			leg(true, trading, "tx-7"),
			// Same tx_id, the other side: a different leg.
			leg(false, trading, "tx-7"),
			// Same tx_id and side, another account bucket: a different leg.
			leg(true, ledgerv1.AccountCode_FUNDING, "tx-7"),
			// No tx_id: never merged.
			leg(true, trading, ""),
		},
		ExecutionsComplete: true,
	}), nil
}

// Legs read across execution pages are kept once by their leg key
// (tx_id, account_code, is_debit): legs that share a tx_id but differ in
// IsDebit or AccountCode are all kept.
func TestWaitForOrderTradesCompleteKeysLegsByTxIDAccountAndSide(t *testing.T) {
	_, h := ordersv1connect.NewOrdersReadServiceHandler(sharedTxIDPages{})
	srv := hardening.NewTestServer(h)
	defer srv.Close()
	creds, err := auth.LoadCredentials("ak_test", auth.GenerateEd25519Keypair().SecretKeyHex.Reveal(), false)
	if err != nil {
		t.Fatal(err)
	}
	cfg := transport.DefaultConfig()
	cfg.APIURL = srv.URL
	service := NewOrdersService(transport.NewFactory(cfg, creds, nil), nil, nil, nil, nil, nil, nil)
	result, err := service.WaitForOrderTradesComplete(context.Background(), nil, models.OrderKeyByID("ord_A"), nil, 3*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, l := range result.Transfers {
		got = append(got, fmt.Sprintf("%s/%d/%t", l.TxID, l.AccountCode, l.IsDebit))
	}
	trading, funding := int32(ledgerv1.AccountCode_TRADING), int32(ledgerv1.AccountCode_FUNDING)
	want := []string{
		fmt.Sprintf("tx-7/%d/true", trading),
		fmt.Sprintf("tx-7/%d/false", trading),
		fmt.Sprintf("tx-7/%d/true", funding),
		fmt.Sprintf("/%d/true", trading),
	}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("transfers = %v, want %v", got, want)
	}
}
