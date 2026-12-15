package polyester

import (
	"context"
	"testing"
	"time"

	ledgerrdv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/ledger/read/v1"
	"github.com/Fabric-Labs/polyester-sdk-go/models"
	"github.com/Fabric-Labs/polyester-sdk-go/publicid"
	"github.com/Fabric-Labs/polyester-sdk-go/services"
)

// The contract offers XLSX for every export type, valued or not: CreateExport
// sends XLSX and reads the created export back as "xlsx".
func TestStatementsCreateExportSendsXLSXForEveryType(t *testing.T) {
	fake := &fakeStatementExports{reply: func(req *ledgerrdv1.CreateStatementExportRequest) *ledgerrdv1.StatementExport {
		return &ledgerrdv1.StatementExport{ExportId: 9, Type: req.GetType(), ReportingCurrency: req.GetReportingCurrency(), Format: req.GetFormat()}
	}}
	client := newStatementExportsClient(t, fake, nil)
	start, end := time.Unix(1_790_000_000, 0), time.Unix(1_790_086_400, 0)
	types := map[string]ledgerrdv1.StatementExportType{
		models.StatementExportTypeAccountStatement: ledgerrdv1.StatementExportType_ACCOUNT_STATEMENT,
		models.StatementExportTypeLedger:           ledgerrdv1.StatementExportType_LEDGER,
		models.StatementExportTypeBalances:         ledgerrdv1.StatementExportType_BALANCES,
	}
	for label, wantType := range types {
		for _, currency := range []string{"", "USD"} {
			export, err := client.Statements.CreateExport(context.Background(), services.CreateStatementExportOptions{
				Type: label, Format: models.StatementExportFormatXLSX, ReportingCurrency: currency,
				StartTime: start, EndTime: end, IdempotencyKey: "xlsx-" + label + "-" + currency,
			})
			if err != nil {
				t.Fatalf("%s %q: %v", label, currency, err)
			}
			fake.mu.Lock()
			sent := fake.creates[len(fake.creates)-1]
			fake.mu.Unlock()
			if sent.GetFormat() != ledgerrdv1.StatementExportFormat_XLSX || sent.GetType() != wantType || sent.GetReportingCurrency() != currency {
				t.Fatalf("%s %q sent format %v type %v currency %q", label, currency, sent.GetFormat(), sent.GetType(), sent.GetReportingCurrency())
			}
			if export.Format != "xlsx" || export.Type != label || export.ReportingCurrency != currency {
				t.Fatalf("%s %q read format %q type %q currency %q", label, currency, export.Format, export.Type, export.ReportingCurrency)
			}
		}
	}
}

// Every read of an XLSX export names its format "xlsx".
func TestStatementsExportReadsXLSX(t *testing.T) {
	const id = 7000000001
	xlsx := func() *ledgerrdv1.StatementExport {
		return &ledgerrdv1.StatementExport{
			ExportId: id, Type: ledgerrdv1.StatementExportType_LEDGER, Format: ledgerrdv1.StatementExportFormat_XLSX,
			Status: ledgerrdv1.StatementExportStatus_STATEMENT_EXPORT_STATUS_CANCELED,
		}
	}
	fake := &fakeStatementExports{
		get:    &ledgerrdv1.GetStatementExportResponse{Export: xlsx()},
		cancel: &ledgerrdv1.CancelStatementExportResponse{Export: xlsx()},
		list:   &ledgerrdv1.ListStatementExportsResponse{Exports: []*ledgerrdv1.StatementExport{xlsx()}},
	}
	client := newStatementExportsClient(t, fake, nil)
	ctx := context.Background()

	got, err := client.Statements.GetExport(ctx, publicid.Format(publicid.StatementExport, id))
	if err != nil || got.Format != "xlsx" || got.Type != models.StatementExportTypeLedger {
		t.Fatalf("GetExport = %+v, %v", got, err)
	}
	canceled, err := client.Statements.CancelExport(ctx, publicid.Format(publicid.StatementExport, id))
	if err != nil || canceled.Format != "xlsx" {
		t.Fatalf("CancelExport = %+v, %v", canceled, err)
	}
	page, err := client.Statements.ListExports(ctx, services.ListStatementExportsOptions{})
	if err != nil || len(page.Exports) != 1 || page.Exports[0].Format != "xlsx" {
		t.Fatalf("ListExports = %+v, %v", page, err)
	}
}
