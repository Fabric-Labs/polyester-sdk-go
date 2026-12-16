package services

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"connectrpc.com/connect"
	"github.com/Fabric-Labs/polyester-sdk-go/auth"
	"github.com/Fabric-Labs/polyester-sdk-go/catalogs"
	sdkerrors "github.com/Fabric-Labs/polyester-sdk-go/errors"
	ledgerrdv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/ledger/read/v1"
	"github.com/Fabric-Labs/polyester-sdk-go/gen/ledger/read/v1/ledgerrdv1connect"
	"github.com/Fabric-Labs/polyester-sdk-go/internal/hardening"
	"github.com/Fabric-Labs/polyester-sdk-go/models"
	"github.com/Fabric-Labs/polyester-sdk-go/transport"
	"google.golang.org/protobuf/proto"
)

// marketFilterExports records each create and answers with the export the
// request describes, its market filter included.
type marketFilterExports struct {
	ledgerrdv1connect.UnimplementedStatementExportServiceHandler

	mu      sync.Mutex
	creates []*ledgerrdv1.CreateStatementExportRequest
}

func (f *marketFilterExports) CreateStatementExport(_ context.Context, req *connect.Request[ledgerrdv1.CreateStatementExportRequest]) (*connect.Response[ledgerrdv1.CreateStatementExportResponse], error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.creates = append(f.creates, proto.Clone(req.Msg).(*ledgerrdv1.CreateStatementExportRequest))
	return connect.NewResponse(&ledgerrdv1.CreateStatementExportResponse{Export: &ledgerrdv1.StatementExport{
		ExportId: 7000000001,
		Status:   ledgerrdv1.StatementExportStatus_STATEMENT_EXPORT_STATUS_QUEUED,
		Type:     req.Msg.GetType(),
		SymbolId: req.Msg.GetSymbolId(),
	}}), nil
}

func (f *marketFilterExports) sent() []*ledgerrdv1.CreateStatementExportRequest {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]*ledgerrdv1.CreateStatementExportRequest(nil), f.creates...)
}

// newMarketFilterStatements is a statements service whose loaded spot
// catalog names BTC-USDT as symbol 5.
func newMarketFilterStatements(t *testing.T, fake *marketFilterExports) *StatementsService {
	t.Helper()
	mux := http.NewServeMux()
	path, handler := ledgerrdv1connect.NewStatementExportServiceHandler(fake)
	mux.Handle(path, handler)
	srv := hardening.NewTestServer(mux)
	t.Cleanup(srv.Close)
	creds, err := auth.LoadCredentials("ak_test", auth.GenerateEd25519Keypair().SecretKeyHex.Reveal(), false)
	if err != nil {
		t.Fatal(err)
	}
	cfg := transport.DefaultConfig()
	cfg.APIURL = srv.URL
	cats := catalogs.NewManager()
	if err := cats.HydrateSpotConfig(map[string]any{"pairs": []any{map[string]any{
		"symbol": "BTC-USDT", "symbol_id": float64(5), "base_quantity_scale": float64(8),
	}}}); err != nil {
		t.Fatal(err)
	}
	return NewStatementsService(transport.NewFactory(cfg, creds, nil), cats, nil)
}

func historyExportOptions(exportType string) CreateStatementExportOptions {
	start := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	return CreateStatementExportOptions{Type: exportType, StartTime: start, EndTime: start.AddDate(0, 1, 0), IdempotencyKey: "history-" + exportType}
}

// An order or trade history export keeps one market, named by Symbol through
// the loaded catalogs or by SymbolID, and sends it as symbol_id. Neither
// sends 0, every market. The export read back carries the market it keeps.
func TestStatementsCreateExportFiltersHistoryByMarket(t *testing.T) {
	symbol := " BTC-USDT "
	id := uint32(5)
	zero := uint32(0)
	for _, exportType := range []string{models.StatementExportTypeOrderHistory, models.StatementExportTypeTradeHistory} {
		cases := []struct {
			name     string
			symbol   *string
			symbolID *uint32
			want     uint32
		}{
			{"symbol", &symbol, nil, 5},
			{"symbol id", nil, &id, 5},
			{"symbol and its id", &symbol, &id, 5},
			{"every market", nil, nil, 0},
			{"symbol id 0 is every market", nil, &zero, 0},
		}
		for _, tc := range cases {
			t.Run(exportType+"/"+tc.name, func(t *testing.T) {
				fake := &marketFilterExports{}
				svc := newMarketFilterStatements(t, fake)
				opts := historyExportOptions(exportType)
				opts.Symbol, opts.SymbolID = tc.symbol, tc.symbolID
				export, err := svc.CreateExport(context.Background(), opts)
				if err != nil {
					t.Fatal(err)
				}
				sent := fake.sent()
				if len(sent) != 1 || sent[0].GetSymbolId() != tc.want || sent[0].GetType().String() != strings.ToUpper(exportType) {
					t.Fatalf("requests = %v, want one %s with symbol_id %d", sent, exportType, tc.want)
				}
				if export.SymbolID != tc.want || export.Type != exportType {
					t.Fatalf("export = %+v, want type %s and SymbolID %d", export, exportType, tc.want)
				}
			})
		}
	}
}

// The public contract keeps symbol_id to order and trade history, and
// asset_id and reporting_currency to the other types
// (create_statement_export.history_filters). Each mix it refuses is refused
// before sending, as an unknown market name is.
func TestStatementsCreateExportRefusesMarketFilterMixesBeforeSending(t *testing.T) {
	symbol := "BTC-USDT"
	unknown := "DOGE-USDT"
	id := uint32(5)
	cases := map[string]func() CreateStatementExportOptions{
		"symbol on a ledger": func() CreateStatementExportOptions {
			opts := historyExportOptions(models.StatementExportTypeLedger)
			opts.Symbol = &symbol
			return opts
		},
		"symbol id on an account statement": func() CreateStatementExportOptions {
			opts := historyExportOptions(models.StatementExportTypeAccountStatement)
			opts.SymbolID = &id
			return opts
		},
		"symbol id on balances": func() CreateStatementExportOptions {
			opts := historyExportOptions(models.StatementExportTypeBalances)
			opts.SymbolID = &id
			return opts
		},
		"asset on order history": func() CreateStatementExportOptions {
			opts := historyExportOptions(models.StatementExportTypeOrderHistory)
			opts.AssetID = 3
			return opts
		},
		"reporting currency on trade history": func() CreateStatementExportOptions {
			opts := historyExportOptions(models.StatementExportTypeTradeHistory)
			opts.ReportingCurrency = "USD"
			return opts
		},
		"unknown symbol": func() CreateStatementExportOptions {
			opts := historyExportOptions(models.StatementExportTypeTradeHistory)
			opts.Symbol = &unknown
			return opts
		},
	}
	for name, build := range cases {
		t.Run(name, func(t *testing.T) {
			fake := &marketFilterExports{}
			svc := newMarketFilterStatements(t, fake)
			_, err := svc.CreateExport(context.Background(), build())
			var validation *sdkerrors.ValidationError
			if !errors.As(err, &validation) {
				t.Fatalf("err = %v, want a ValidationError", err)
			}
			if sent := fake.sent(); len(sent) != 0 {
				t.Fatalf("sent %v", sent)
			}
		})
	}
}
