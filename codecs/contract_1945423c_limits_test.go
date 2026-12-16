package codecs

import (
	"fmt"
	"math"
	"testing"
	"time"

	chainlifecyclev1 "github.com/Fabric-Labs/polyester-sdk-go/gen/chain/lifecycle/v1"
	ledgerrdv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/ledger/read/v1"
	"google.golang.org/protobuf/reflect/protoreflect"
)

// The page, batch and period limits are the published contract's: its
// validation rules, and for the statement export period the CEL rules rebuilt
// from the SDK's constant.
func TestContract1945423cLimitsAreTheContracts(t *testing.T) {
	if BatchInternalTransferLegsMin != 1 || BatchInternalTransferLegsMax != math.MaxInt {
		t.Fatalf("batch legs = %d..%d; want 1 and no maximum", BatchInternalTransferLegsMin, BatchInternalTransferLegsMax)
	}
	if ListAccountFlowsLimitMax != 500 || ListDustConversionsLimitMax != 100 || ListStatementExportsLimitMax != 100 {
		t.Fatalf("page maximums = %d, %d, %d; want 500, 100, 100", ListAccountFlowsLimitMax, ListDustConversionsLimitMax, ListStatementExportsLimitMax)
	}
	for _, field := range []protoreflect.Name{"polyester_chain_ids", "zipped_asset_ids", "unified_asset_ids"} {
		if _, high := contractRepeatedItems(&chainlifecyclev1.ListAccountFlowsRequest{}, field); high != ListAccountFlowsFilterIDsMax || high != 100 {
			t.Fatalf("%s holds at most %d IDs; want the shared 100", field, high)
		}
	}
	// The period is two rules: the end after the start, and at most
	// StatementExportMaxPeriod between them, which the contract checks only
	// for times it can subtract (after 1970 and before 2262).
	order := "this.end_time > this.start_time"
	window := fmt.Sprintf("this.start_time <= timestamp('1970-01-01T00:00:00Z') || this.end_time > timestamp('2262-04-11T23:47:16Z') || this.end_time <= this.start_time || this.end_time - this.start_time <= duration('%dh')", int(StatementExportMaxPeriod/time.Hour))
	// The PDF rule is the one Statements.CreateExport checks before sending:
	// format PDF (2) only with type ACCOUNT_STATEMENT (1).
	pdf := "this.format != 2 || this.type == 1"
	if ledgerrdv1.StatementExportFormat_PDF != 2 || ledgerrdv1.StatementExportType_ACCOUNT_STATEMENT != 1 {
		t.Fatal("PDF or ACCOUNT_STATEMENT changed number")
	}
	// The history filters rule is the backend's alone: an ORDER_HISTORY (4) or
	// TRADE_HISTORY (5) export takes no asset or reporting currency, and any
	// other type no symbol. The SDK sends no symbol, so only the first half
	// can refuse its requests.
	history := "this.type in [4, 5] ? this.asset_id == 0u && this.reporting_currency == '' : this.symbol_id == 0u"
	if ledgerrdv1.StatementExportType_ORDER_HISTORY != 4 || ledgerrdv1.StatementExportType_TRADE_HISTORY != 5 {
		t.Fatal("ORDER_HISTORY or TRADE_HISTORY changed number")
	}
	rules := messageCEL(&ledgerrdv1.CreateStatementExportRequest{})
	if len(rules) != 4 || rules[0] != [2]string{"create_statement_export.period_order", order} || rules[1] != [2]string{"create_statement_export.period_window", window} || rules[2] != [2]string{"create_statement_export.pdf_account_statement_only", pdf} || rules[3] != [2]string{"create_statement_export.history_filters", history} {
		t.Fatalf("CreateStatementExportRequest CEL = %v, want %q, %q, %q and %q", rules, order, window, pdf, history)
	}
	if StatementExportMaxPeriod != 366*24*time.Hour {
		t.Fatalf("statement export period = %v; want 366 days", StatementExportMaxPeriod)
	}
}

// A field whose contract lists its values accepts only those.
func TestCheckContractStringReadsTheContractsAllowedValues(t *testing.T) {
	msg := &ledgerrdv1.CreateStatementExportRequest{}
	for value, ok := range map[string]bool{"": true, "USD": true, "usd": false, "EUR": false, " USD": false} {
		err := CheckContractString(msg, "reporting_currency", value, "ReportingCurrency")
		if (err == nil) != ok {
			t.Fatalf("reporting_currency %q: err = %v, want ok=%v", value, err, ok)
		}
	}
}

func TestCheckContractStringReadsTheContractsRules(t *testing.T) {
	msg := &ledgerrdv1.CreateStatementExportRequest{}
	for value, ok := range map[string]bool{
		"statement-2026":    true,
		"a.b_c:d-e":         true,
		"":                  false,
		"with space":        false,
		"slash/not-allowed": false,
		"énergie":           false,
	} {
		err := CheckContractString(msg, "idempotency_key", value, "idempotency_key")
		if (err == nil) != ok {
			t.Fatalf("%q: err = %v, want ok=%v", value, err, ok)
		}
	}
}

// ListFlowsFilterValuesMax is read from one field; the contract gives the kind
// and state filters of both flow lists that same maximum, so the SDK's one
// check holds for all four. A field whose maximum differs fails here.
func TestFlowKindAndStateFiltersShareOneLimit(t *testing.T) {
	for _, filter := range []struct {
		msg   string
		field protoreflect.Name
		max   int
	}{
		{"ListFlowsRequest", "flow_kinds", maxItems(&chainlifecyclev1.ListFlowsRequest{}, "flow_kinds")},
		{"ListFlowsRequest", "flow_states", maxItems(&chainlifecyclev1.ListFlowsRequest{}, "flow_states")},
		{"ListAccountFlowsRequest", "flow_kinds", maxItems(&chainlifecyclev1.ListAccountFlowsRequest{}, "flow_kinds")},
		{"ListAccountFlowsRequest", "flow_states", maxItems(&chainlifecyclev1.ListAccountFlowsRequest{}, "flow_states")},
	} {
		if filter.max != ListFlowsFilterValuesMax {
			t.Errorf("%s.%s takes at most %d entries, ListFlowsFilterValuesMax is %d", filter.msg, filter.field, filter.max, ListFlowsFilterValuesMax)
		}
	}
	if ListFlowsFilterValuesMax != 100 {
		t.Fatalf("ListFlowsFilterValuesMax = %d, want the contract's 100", ListFlowsFilterValuesMax)
	}
}

func maxItems(msg interface{ ProtoReflect() protoreflect.Message }, field protoreflect.Name) int {
	_, high := contractRepeatedItems(msg, field)
	return high
}
