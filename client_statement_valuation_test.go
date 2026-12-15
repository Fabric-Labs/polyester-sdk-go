package polyester

import (
	"context"
	stderrors "errors"
	"testing"
	"time"

	sdkerrors "github.com/Fabric-Labs/polyester-sdk-go/errors"
	ledgerrdv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/ledger/read/v1"
	"github.com/Fabric-Labs/polyester-sdk-go/models"
	"github.com/Fabric-Labs/polyester-sdk-go/services"
)

// CreateExport sends the reporting currency and the file format; unset, both
// stay unset, so the file is the unvalued CSV it always was.
func TestStatementsCreateExportSendsReportingCurrencyAndFormat(t *testing.T) {
	fake := &fakeStatementExports{}
	client := newStatementExportsClient(t, fake, nil)
	start, end := time.Unix(1_790_000_000, 0), time.Unix(1_790_086_400, 0)
	lastCreate := func() *ledgerrdv1.CreateStatementExportRequest {
		fake.mu.Lock()
		defer fake.mu.Unlock()
		return fake.creates[len(fake.creates)-1]
	}

	opts := services.CreateStatementExportOptions{Type: models.StatementExportTypeBalances, StartTime: start, EndTime: end, IdempotencyKey: "plain"}
	if _, err := client.Statements.CreateExport(context.Background(), opts); err != nil {
		t.Fatal(err)
	}
	if got := lastCreate(); got.GetReportingCurrency() != "" || got.GetFormat() != ledgerrdv1.StatementExportFormat_STATEMENT_EXPORT_FORMAT_UNSPECIFIED {
		t.Fatalf("unset sent reporting_currency %q format %v", got.GetReportingCurrency(), got.GetFormat())
	}

	opts.ReportingCurrency, opts.Format, opts.IdempotencyKey = "USD", models.StatementExportFormatCSV, "valued"
	if _, err := client.Statements.CreateExport(context.Background(), opts); err != nil {
		t.Fatal(err)
	}
	if got := lastCreate(); got.GetReportingCurrency() != "USD" || got.GetFormat() != ledgerrdv1.StatementExportFormat_CSV {
		t.Fatalf("valued sent reporting_currency %q format %v", got.GetReportingCurrency(), got.GetFormat())
	}

	opts = services.CreateStatementExportOptions{Type: models.StatementExportTypeAccountStatement, Format: models.StatementExportFormatPDF, StartTime: start, EndTime: end, IdempotencyKey: "pdf"}
	if _, err := client.Statements.CreateExport(context.Background(), opts); err != nil {
		t.Fatal(err)
	}
	if got := lastCreate(); got.GetFormat() != ledgerrdv1.StatementExportFormat_PDF || got.GetType() != ledgerrdv1.StatementExportType_ACCOUNT_STATEMENT {
		t.Fatalf("pdf sent format %v type %v", got.GetFormat(), got.GetType())
	}
}

// A PDF of anything but an account statement, an unknown format, and a
// reporting currency the contract does not accept are refused before sending.
func TestStatementsCreateExportRefusesBadValuationBeforeSending(t *testing.T) {
	fake := &fakeStatementExports{}
	client := newStatementExportsClient(t, fake, nil)
	start, end := time.Unix(1_790_000_000, 0), time.Unix(1_790_086_400, 0)
	for name, opts := range map[string]services.CreateStatementExportOptions{
		"ledger pdf":      {Type: models.StatementExportTypeLedger, Format: models.StatementExportFormatPDF},
		"balances pdf":    {Type: models.StatementExportTypeBalances, Format: models.StatementExportFormatPDF},
		"unknown format":  {Type: models.StatementExportTypeAccountStatement, Format: "xls"},
		"upper xlsx":      {Type: models.StatementExportTypeAccountStatement, Format: "XLSX"},
		"upper format":    {Type: models.StatementExportTypeAccountStatement, Format: "PDF"},
		"other currency":  {Type: models.StatementExportTypeBalances, ReportingCurrency: "EUR"},
		"lower currency":  {Type: models.StatementExportTypeBalances, ReportingCurrency: "usd"},
		"padded currency": {Type: models.StatementExportTypeBalances, ReportingCurrency: " USD"},
	} {
		opts.StartTime, opts.EndTime, opts.IdempotencyKey = start, end, "refused"
		_, err := client.Statements.CreateExport(context.Background(), opts)
		var validation *sdkerrors.ValidationError
		if !stderrors.As(err, &validation) {
			t.Fatalf("%s: err = %v, want a ValidationError", name, err)
		}
	}
	fake.mu.Lock()
	defer fake.mu.Unlock()
	if len(fake.creates) != 0 {
		t.Fatalf("sent %d creates", len(fake.creates))
	}
}

// An export reads back its reporting currency and format.
func TestStatementsExportEchoesReportingCurrencyAndFormat(t *testing.T) {
	fake := &fakeStatementExports{reply: func(req *ledgerrdv1.CreateStatementExportRequest) *ledgerrdv1.StatementExport {
		return &ledgerrdv1.StatementExport{ExportId: 9, Type: req.GetType(), ReportingCurrency: req.GetReportingCurrency(), Format: req.GetFormat()}
	}}
	client := newStatementExportsClient(t, fake, nil)
	start, end := time.Unix(1_790_000_000, 0), time.Unix(1_790_086_400, 0)
	for format, want := range map[string]string{"": "", models.StatementExportFormatCSV: "csv", models.StatementExportFormatPDF: "pdf"} {
		export, err := client.Statements.CreateExport(context.Background(), services.CreateStatementExportOptions{
			Type: models.StatementExportTypeAccountStatement, ReportingCurrency: "USD", Format: format,
			StartTime: start, EndTime: end, IdempotencyKey: "echo-" + format + "x",
		})
		if err != nil {
			t.Fatal(err)
		}
		if export.ReportingCurrency != "USD" || export.Format != want {
			t.Fatalf("format %q read reporting currency %q format %q, want USD %q", format, export.ReportingCurrency, export.Format, want)
		}
	}
}

func strOrNil(s *string) string {
	if s == nil {
		return "<nil>"
	}
	return *s
}

// A valued account statement appends its valuation columns: a price, value
// or time the server could not set is empty in the file and nil here, never
// zero. Amounts stay exact decimal strings.
func TestParseStatementCSVReadsValuationColumns(t *testing.T) {
	text := "time,entry_id,type,account,asset,amount,fee,balance,link_id,flow_id,reporting_currency,price,value,fee_value,price_time\n" +
		"2026-11-01T10:00:00.000001Z,xfr_2,trade,trading,BTC,0.5,0.0001,0.5,7,,USD,90000.123456789012345678,45000.061728394506172839,9.0000123456789012,2026-11-01T10:00:00Z\n" +
		"2026-11-01T11:00:00Z,xfr_3,deposit,funding,NEW,10,0,10,,f1,USD,,,0,\n"
	rows, err := models.ParseStatementCSV(text)
	if err != nil {
		t.Fatal(err)
	}
	r := rows[0]
	if r.ReportingCurrency != "USD" || strOrNil(r.Price) != "90000.123456789012345678" || strOrNil(r.Value) != "45000.061728394506172839" || strOrNil(r.FeeValue) != "9.0000123456789012" || r.PriceTime == nil || !r.PriceTime.Equal(time.Date(2026, 11, 1, 10, 0, 0, 0, time.UTC)) {
		t.Fatalf("valued row = %+v", r)
	}
	r = rows[1]
	if r.ReportingCurrency != "USD" || r.Price != nil || r.Value != nil || strOrNil(r.FeeValue) != "0" || r.PriceTime != nil {
		t.Fatalf("unpriced row = %+v (price %s value %s)", r, strOrNil(r.Price), strOrNil(r.Value))
	}

	// An unvalued statement reads as before, with no valuation.
	rows, err = models.ParseStatementCSV("time,entry_id,type,account,asset,amount,fee,balance,link_id\n2026-11-01T10:00:00Z,xfr_2,trade,trading,BTC,0.5,0,0.5,\n")
	if err != nil || rows[0].ReportingCurrency != "" || rows[0].Price != nil || rows[0].Value != nil || rows[0].FeeValue != nil || rows[0].PriceTime != nil {
		t.Fatalf("unvalued = %+v, err = %v", rows, err)
	}

	_, err = models.ParseStatementCSV("time,entry_id,type,account,asset,amount,fee,balance,link_id,reporting_currency,price,value,fee_value,price_time\n2026-11-01T10:00:00Z,xfr_2,trade,trading,BTC,0.5,0,0.5,,USD,1,0.5,0,yesterday\n")
	var contract *sdkerrors.ResponseContractError
	if !stderrors.As(err, &contract) {
		t.Fatalf("malformed price_time: err = %v, want a ResponseContractError", err)
	}
}

func TestParseLedgerCSVReadsValuationColumns(t *testing.T) {
	head := "time,transfer_id,account,asset,type,side,amount,counterparty,balance,link_id,flow_id"
	text := head + ",reporting_currency,price,value,price_time\n" +
		"2026-11-01T10:00:00Z,xfr_6,trading,BTC,trade_base,credit,0.5,trading_account,0.5,7,,USD,90000,45000,2026-11-01T10:00:00Z\n" +
		"2026-11-01T10:00:00Z,xfr_7,trading,NEW,deposit,credit,0,external_address,0,,,USD,,0,\n"
	rows, err := models.ParseLedgerCSV(text)
	if err != nil {
		t.Fatal(err)
	}
	if r := rows[0]; r.ReportingCurrency != "USD" || strOrNil(r.Price) != "90000" || strOrNil(r.Value) != "45000" || r.PriceTime == nil {
		t.Fatalf("valued row = %+v", r)
	}
	// A zero amount values at 0 even without a price.
	if r := rows[1]; r.Price != nil || strOrNil(r.Value) != "0" || r.PriceTime != nil {
		t.Fatalf("unpriced zero row = %+v", r)
	}
	rows, err = models.ParseLedgerCSV(head + "\n2026-11-01T10:00:00Z,xfr_6,trading,BTC,trade_base,credit,0.5,trading_account,0.5,7,\n")
	if err != nil || rows[0].ReportingCurrency != "" || rows[0].Price != nil || rows[0].Value != nil || rows[0].PriceTime != nil {
		t.Fatalf("unvalued = %+v, err = %v", rows, err)
	}
}

func TestParseBalancesCSVReadsValuationColumns(t *testing.T) {
	head := "account,asset,opening_balance,credits,debits,closing_balance,movements"
	text := head + ",reporting_currency,opening_price,opening_value,credits_value,debits_value,closing_price,closing_value,revaluation,opening_price_time,closing_price_time\n" +
		"trading,BTC,1,0.5,0.25,1.25,3,USD,80000,80000,45000,22000,90000,112500,9500,2026-11-01T00:00:00Z,2026-12-01T00:00:00Z\n" +
		"funding,NEW,0,10,0,10,1,USD,,0,,0,,,,,\n"
	rows, err := models.ParseBalancesCSV(text)
	if err != nil {
		t.Fatal(err)
	}
	r := rows[0]
	if r.ReportingCurrency != "USD" || strOrNil(r.OpeningPrice) != "80000" || strOrNil(r.OpeningValue) != "80000" || strOrNil(r.CreditsValue) != "45000" ||
		strOrNil(r.DebitsValue) != "22000" || strOrNil(r.ClosingPrice) != "90000" || strOrNil(r.ClosingValue) != "112500" || strOrNil(r.Revaluation) != "9500" ||
		r.OpeningPriceTime == nil || r.ClosingPriceTime == nil || !r.ClosingPriceTime.Equal(time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)) {
		t.Fatalf("valued row = %+v", r)
	}
	r = rows[1]
	if r.OpeningPrice != nil || strOrNil(r.OpeningValue) != "0" || r.CreditsValue != nil || strOrNil(r.DebitsValue) != "0" || r.ClosingPrice != nil || r.ClosingValue != nil || r.Revaluation != nil || r.OpeningPriceTime != nil || r.ClosingPriceTime != nil {
		t.Fatalf("unpriced row = %+v", r)
	}
	rows, err = models.ParseBalancesCSV(head + "\ntrading,BTC,1,0.5,0.25,1.25,3\n")
	if err != nil || rows[0].ReportingCurrency != "" || rows[0].OpeningPrice != nil || rows[0].Revaluation != nil || rows[0].ClosingPriceTime != nil {
		t.Fatalf("unvalued = %+v, err = %v", rows, err)
	}
}
