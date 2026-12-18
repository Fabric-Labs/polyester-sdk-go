package services

import (
	"context"
	"fmt"
	"iter"
	"strings"
	"time"

	"github.com/Fabric-Labs/polyester-sdk-go/catalogs"
	"github.com/Fabric-Labs/polyester-sdk-go/codecs"
	"github.com/Fabric-Labs/polyester-sdk-go/codecs/decode"
	"github.com/Fabric-Labs/polyester-sdk-go/errors"
	ledgerrdv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/ledger/read/v1"
	"github.com/Fabric-Labs/polyester-sdk-go/gen/ledger/read/v1/ledgerrdv1connect"
	"github.com/Fabric-Labs/polyester-sdk-go/models"
	"github.com/Fabric-Labs/polyester-sdk-go/transport"
	"google.golang.org/protobuf/types/known/timestamppb"
)

// StatementsService exports an account's balance movements for a period as
// one CSV, XLSX or PDF file produced in the background: an account
// statement, with fees and the balance after each entry, a ledger, one row
// per transfer leg, or the account's balances at both ends of the period.
// It also exports the account's spot order history or trade history for a
// period, of every market or of one.
// An API key's policy needs READ_STATEMENTS for an account statement,
// ledger or balances export (READ_BALANCES and READ_INTERNAL_TRANSFERS do
// not grant it), and READ_SPOT with EXPORT_ORDER_HISTORY for an order history
// export or with EXPORT_TRADE_HISTORY for a trade history export, to create,
// read, download or cancel it.
type StatementsService struct {
	transport *transport.Factory
	catalogs  *catalogs.Manager
	scoped    ScopedSubAccount
}

// NewStatementsService takes the catalogs that resolve
// CreateStatementExportOptions.Symbol. Nil gives an empty catalog.
func NewStatementsService(factory *transport.Factory, cats *catalogs.Manager, defaultSubAccountID *string) *StatementsService {
	if cats == nil {
		cats = catalogs.NewManager()
	}
	return &StatementsService{transport: factory, catalogs: cats, scoped: ScopedSubAccount{DefaultSubAccountID: defaultSubAccountID}}
}

// CreateStatementExportOptions asks for a whole-period account statement,
// ledger, balances, order history or trade history file of one account.
type CreateStatementExportOptions struct {
	// Type is the kind of file to produce, and is required:
	// models.StatementExportTypeAccountStatement (the account statement),
	// models.StatementExportTypeLedger, models.StatementExportTypeBalances,
	// models.StatementExportTypeOrderHistory or
	// models.StatementExportTypeTradeHistory.
	// Every type has the same period, limits and lifecycle. Order and trade
	// history take a market filter (Symbol or SymbolID) and the other types
	// take an asset filter (AssetID). A
	// balances period must also start inside the account history, or the
	// create is refused with errors.CodeStatementHistoryUnavailable and
	// errors.APIError.HistoryAvailableFrom says where it starts. An empty or
	// unknown type is refused before sending; repeating an IdempotencyKey
	// with another type is refused with ERROR_CODE_IDEMPOTENCY_KEY_REUSED.
	Type string
	// Account and SubAccountID select the account as for Transfers.List:
	// pass one or neither. With neither, the client's DefaultSubAccountID is
	// used, and without one the statement covers the account the credentials
	// authenticate (a sub-account-scoped key's own sub-account).
	Account      AccountScope
	SubAccountID *string
	// StartTime (inclusive) and EndTime (exclusive) bound the period: EndTime
	// after StartTime and at most codecs.StatementExportMaxPeriod (366 days)
	// after it. Both are required. A period still open when the export is
	// created ends then; see models.StatementExport.CompleteThrough.
	StartTime time.Time
	EndTime   time.Time
	// AssetID keeps one asset. 0 covers every asset. An order or trade
	// history export takes no asset, so a set AssetID with either type is
	// refused before sending.
	AssetID uint32
	// Symbol or SymbolID keeps one market of an order or trade history
	// export, sent as symbol_id. Neither, or a SymbolID of 0, keeps every
	// market. Given both, they must name the same market, which needs the
	// loaded catalogs to check. A Symbol is resolved through the loaded
	// catalogs, and a name they don't list is refused before sending. A
	// SymbolID is sent as given, and the API refuses an unknown one. The
	// contract keeps the market filter to these two types, so a market with
	// any other type is refused before sending. It is part of the request,
	// as ReportingCurrency is.
	Symbol   *string
	SymbolID *uint32
	// IdempotencyKey is required: 1 to 64 characters of letters, digits and
	// ".", "_", ":" or "-", unique per root account. Repeating a create with
	// the same key returns the same export; the same key with other fields is
	// refused with ERROR_CODE_IDEMPOTENCY_KEY_REUSED.
	IdempotencyKey string
	// ReportingCurrency values every row in that currency: "USD", or empty
	// for none (the file is then unchanged). An order or trade history export
	// takes no reporting currency, so a set one with either type is refused
	// before sending. A valued file appends its
	// valuation columns, which the models.Parse*CSV functions read, and stays
	// "queued" until the prices of its whole period are final. A currency the
	// contract does not accept is refused before sending. It is part of the
	// request: the same IdempotencyKey with another currency is refused with
	// ERROR_CODE_IDEMPOTENCY_KEY_REUSED.
	ReportingCurrency string
	// Format is the file's format: models.StatementExportFormatCSV or
	// models.StatementExportFormatXLSX for every type, or
	// models.StatementExportFormatPDF for an account statement only; empty is
	// CSV. Another format, or a PDF of another type, is refused before
	// sending. It is part of the request, as ReportingCurrency is.
	Format string
}

// ListStatementExportsOptions selects a page of one account's exports.
type ListStatementExportsOptions struct {
	// Account and SubAccountID select the account as for CreateExport.
	Account      AccountScope
	SubAccountID *string
	// Limit is the page size; 0 uses the server's default of 20. At most
	// codecs.ListStatementExportsLimitMax.
	Limit int
	// PageToken continues from an earlier page's NextPageToken.
	PageToken string
}

func (s *StatementsService) exportsClient() ledgerrdv1connect.StatementExportServiceClient {
	return ledgerrdv1connect.NewStatementExportServiceClient(s.transport.HTTP, s.transport.Config.APIURL, s.transport.ConnectOptions(true)...)
}

// CreateExport asks for a whole-period account statement, ledger,
// balances, order history or trade history file, as opts.Type says,
// produced in the background as one file, or returns the
// export already created under the same idempotency key. Poll it with
// GetExport until its Status is "ready" or "failed", then download the file
// over REST (see models.StatementExport).
// A root account has at most 5 exports queued or processing; another create
// is refused with ERROR_CODE_STATEMENT_EXPORT_LIMIT_REACHED, which is not
// retryable until one of them finishes. An API key needs READ_STATEMENTS
// for models.StatementExportTypeAccountStatement, StatementExportTypeLedger
// and StatementExportTypeBalances, and READ_SPOT with EXPORT_ORDER_HISTORY
// for StatementExportTypeOrderHistory or with EXPORT_TRADE_HISTORY for
// StatementExportTypeTradeHistory.
func (s *StatementsService) CreateExport(ctx context.Context, opts CreateStatementExportOptions) (models.StatementExport, error) {
	if opts.StartTime.IsZero() || opts.EndTime.IsZero() {
		return models.StatementExport{}, &errors.ValidationError{Msg: "statement export requires StartTime and EndTime"}
	}
	if !opts.EndTime.After(opts.StartTime) || opts.EndTime.Sub(opts.StartTime) > codecs.StatementExportMaxPeriod {
		return models.StatementExport{}, &errors.ValidationError{Msg: "statement export EndTime must be after StartTime and at most 366 days after it"}
	}
	exportType, err := statementExportType(opts.Type)
	if err != nil {
		return models.StatementExport{}, err
	}
	format, err := statementExportFormat(opts.Format, exportType)
	if err != nil {
		return models.StatementExport{}, err
	}
	symbolID, err := s.statementExportSymbolID(ctx, opts, exportType)
	if err != nil {
		return models.StatementExport{}, err
	}
	req := &ledgerrdv1.CreateStatementExportRequest{
		Type:              exportType,
		StartTime:         timestamppb.New(opts.StartTime),
		EndTime:           timestamppb.New(opts.EndTime),
		AssetId:           opts.AssetID,
		IdempotencyKey:    opts.IdempotencyKey,
		ReportingCurrency: opts.ReportingCurrency,
		Format:            format,
		SymbolId:          symbolID,
	}
	if err := codecs.CheckContractString(req, "idempotency_key", opts.IdempotencyKey, "idempotency_key"); err != nil {
		return models.StatementExport{}, err
	}
	if err := codecs.CheckContractString(req, "reporting_currency", opts.ReportingCurrency, "ReportingCurrency"); err != nil {
		return models.StatementExport{}, err
	}
	if err := s.scoped.ApplyOptionalSubaccountIDPtr(&req.SubaccountId, opts.Account, opts.SubAccountID); err != nil {
		return models.StatementExport{}, err
	}
	return UnaryAuthDecoded(ctx, s.transport, s.exportsClient().CreateStatementExport, req, decode.StatementExportFromCreate)
}

// statementExportType maps a models.StatementExportType* label to the
// contract's type. The server refuses the unspecified type, so an empty or
// unknown label is refused here.
func statementExportType(label string) (ledgerrdv1.StatementExportType, error) {
	value, ok := ledgerrdv1.StatementExportType_value[strings.ToUpper(strings.TrimSpace(label))]
	if !ok || value == 0 {
		return 0, &errors.ValidationError{Msg: fmt.Sprintf("statement export requires Type %q, %q, %q, %q or %q; got %q", models.StatementExportTypeAccountStatement, models.StatementExportTypeLedger, models.StatementExportTypeBalances, models.StatementExportTypeOrderHistory, models.StatementExportTypeTradeHistory, label)}
	}
	return ledgerrdv1.StatementExportType(value), nil
}

// statementExportSymbolID resolves the market an order or trade history
// export keeps: 0 for every market. The contract's
// create_statement_export.history_filters rule keeps symbol_id to these two
// types and asset_id and reporting_currency to the others, so a mix it
// refuses is refused here, before any catalog wait.
func (s *StatementsService) statementExportSymbolID(ctx context.Context, opts CreateStatementExportOptions, exportType ledgerrdv1.StatementExportType) (uint32, error) {
	const label = "statement export"
	history := exportType == ledgerrdv1.StatementExportType_ORDER_HISTORY || exportType == ledgerrdv1.StatementExportType_TRADE_HISTORY
	if !history {
		if opts.Symbol != nil || (opts.SymbolID != nil && *opts.SymbolID != 0) {
			return 0, &errors.ValidationError{Msg: fmt.Sprintf("statement export Symbol and SymbolID are for Type %q or %q only", models.StatementExportTypeOrderHistory, models.StatementExportTypeTradeHistory)}
		}
		return 0, nil
	}
	if opts.AssetID != 0 || opts.ReportingCurrency != "" {
		return 0, &errors.ValidationError{Msg: fmt.Sprintf("statement export Type %q takes no AssetID or ReportingCurrency", strings.ToLower(exportType.String()))}
	}
	if err := checkOptionalSymbol(opts.Symbol, label); err != nil {
		return 0, err
	}
	if namesSymbol(opts.Symbol) {
		if err := awaitCatalogs(ctx, s.catalogs, true); err != nil {
			return 0, err
		}
	}
	return ResolveOptionalSymbolID(s.catalogs, opts.Symbol, opts.SymbolID, label)
}

// statementExportFormat maps a models.StatementExportFormat* label to the
// contract's format: empty is unset, which the server reads as CSV. CSV and
// XLSX are for every type, a PDF for an account statement only.
func statementExportFormat(label string, exportType ledgerrdv1.StatementExportType) (ledgerrdv1.StatementExportFormat, error) {
	switch label {
	case "":
		return ledgerrdv1.StatementExportFormat_STATEMENT_EXPORT_FORMAT_UNSPECIFIED, nil
	case models.StatementExportFormatCSV:
		return ledgerrdv1.StatementExportFormat_CSV, nil
	case models.StatementExportFormatXLSX:
		return ledgerrdv1.StatementExportFormat_XLSX, nil
	case models.StatementExportFormatPDF:
		if exportType != ledgerrdv1.StatementExportType_ACCOUNT_STATEMENT {
			return 0, &errors.ValidationError{Msg: fmt.Sprintf("statement export Format %q is for Type %q only", models.StatementExportFormatPDF, models.StatementExportTypeAccountStatement)}
		}
		return ledgerrdv1.StatementExportFormat_PDF, nil
	default:
		return 0, &errors.ValidationError{Msg: fmt.Sprintf("statement export Format must be %q, %q, %q or empty; got %q", models.StatementExportFormatCSV, models.StatementExportFormatXLSX, models.StatementExportFormatPDF, label)}
	}
}

// GetExport reads one statement export by its public ID. An API key needs
// the permissions of the export's type, as for CreateExport.
func (s *StatementsService) GetExport(ctx context.Context, exportID string) (models.StatementExport, error) {
	id, err := codecs.ParseFieldID((*ledgerrdv1.GetStatementExportRequest)(nil), "export_id", exportID, "export_id")
	if err != nil {
		return models.StatementExport{}, err
	}
	req := &ledgerrdv1.GetStatementExportRequest{ExportId: id}
	return UnaryAuthDecoded(ctx, s.transport, s.exportsClient().GetStatementExport, req, echoed("GetStatementExport", "export_id", codecs.PublicID(req, "export_id"), func(msg *ledgerrdv1.GetStatementExportResponse) (string, bool) {
		return codecs.PublicID(msg.GetExport(), "export_id"), msg.GetExport() != nil
	}, decode.StatementExportFromGet))
}

// CancelExport stops a "queued" or "processing" export: it becomes
// "canceled" at once, no longer counts toward the root account's exports in
// progress, and its partial file is deleted. Canceling a "canceled" export
// again returns it unchanged; a "ready", "failed" or "expired" one is refused
// with ERROR_CODE_STATEMENT_EXPORT_NOT_CANCELABLE. An API key needs the
// permissions of the export's type, as for CreateExport.
func (s *StatementsService) CancelExport(ctx context.Context, exportID string) (models.StatementExport, error) {
	id, err := codecs.ParseFieldID((*ledgerrdv1.CancelStatementExportRequest)(nil), "export_id", exportID, "export_id")
	if err != nil {
		return models.StatementExport{}, err
	}
	req := &ledgerrdv1.CancelStatementExportRequest{ExportId: id}
	return UnaryAuthDecoded(ctx, s.transport, s.exportsClient().CancelStatementExport, req, func(msg *ledgerrdv1.CancelStatementExportResponse) (models.StatementExport, error) {
		return decode.StatementExportFromCancel(msg, id)
	})
}

// GetExportDownloadURL returns a URL of a "ready" export's file that needs no
// credentials, valid for 60 seconds from signing (or until the file expires,
// if sooner), so a browser can save the file straight to disk. Ask for it
// right before downloading; each call returns a new URL. The URL is a
// models.Secret: never log, store or share it. Before the file is ready the
// call is refused with ERROR_CODE_STATEMENT_EXPORT_NOT_READY, after a
// failure with ERROR_CODE_STATEMENT_EXPORT_FAILED, for a canceled export with
// ERROR_CODE_STATEMENT_EXPORT_CANCELED, and once the file has expired (or has
// less than 5 seconds left) with ERROR_CODE_STATEMENT_EXPORT_EXPIRED. An API
// key needs the permissions of the export's type, as for CreateExport.
func (s *StatementsService) GetExportDownloadURL(ctx context.Context, exportID string) (models.StatementExportDownloadURL, error) {
	id, err := codecs.ParseFieldID((*ledgerrdv1.GetStatementExportDownloadUrlRequest)(nil), "export_id", exportID, "export_id")
	if err != nil {
		return models.StatementExportDownloadURL{}, err
	}
	req := &ledgerrdv1.GetStatementExportDownloadUrlRequest{ExportId: id}
	return UnaryAuthDecoded(ctx, s.transport, s.exportsClient().GetStatementExportDownloadUrl, req, decode.StatementExportDownloadURLFromProto)
}

// GetHistory reads the earliest instant a balances or PDF statement export
// may start at, so a caller can offer a period CreateExport accepts. The
// instant is the same for every account and subaccount, and nil while no
// balance history is available yet. An API key needs READ_STATEMENTS.
func (s *StatementsService) GetHistory(ctx context.Context) (models.StatementHistory, error) {
	return UnaryAuthDecoded(ctx, s.transport, s.exportsClient().GetStatementHistory, &ledgerrdv1.GetStatementHistoryRequest{}, decode.StatementHistoryFromProto)
}

// ListExports reads one page of an account's statement exports, newest
// first, with the root account's exports in progress and its limit.
func (s *StatementsService) ListExports(ctx context.Context, opts ListStatementExportsOptions) (models.StatementExportsList, error) {
	limit, err := PaginationLimit(opts.Limit, "limit")
	if err != nil {
		return models.StatementExportsList{}, err
	}
	req := &ledgerrdv1.ListStatementExportsRequest{Limit: limit, PageToken: opts.PageToken}
	if err := codecs.CheckPageLimit(req); err != nil {
		return models.StatementExportsList{}, err
	}
	if err := s.scoped.ApplyOptionalSubaccountIDPtr(&req.SubaccountId, opts.Account, opts.SubAccountID); err != nil {
		return models.StatementExportsList{}, err
	}
	return UnaryAuthDecoded(ctx, s.transport, s.exportsClient().ListStatementExports, req, decode.StatementExportsListFromProto)
}

// Exports iterates an account's statement exports from opts.PageToken (or
// the newest), following each page's NextPageToken. It stops at the first
// error.
func (s *StatementsService) Exports(ctx context.Context, opts ListStatementExportsOptions) iter.Seq2[models.StatementExport, error] {
	return paginate(opts.PageToken, func(token string) ([]models.StatementExport, string, error) {
		page := opts
		page.PageToken = token
		list, err := s.ListExports(ctx, page)
		return list.Exports, list.NextPageToken, err
	})
}
