package services

import (
	"context"
	"errors"
	"testing"

	"github.com/Fabric-Labs/polyester-sdk-go/catalogs"
	sdkerrors "github.com/Fabric-Labs/polyester-sdk-go/errors"
	orderv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/orders/v1"
	"github.com/Fabric-Labs/polyester-sdk-go/publicid"
)

func requireRefusal(t *testing.T, name string, err error, code orderv1.ErrorCode, msg string) {
	t.Helper()
	var validation *sdkerrors.ValidationError
	if !errors.As(err, &validation) {
		t.Fatalf("%s: err = %T %v, want a *ValidationError", name, err, err)
	}
	want := ""
	if code != orderv1.ErrorCode_ERROR_CODE_UNSPECIFIED {
		want = code.String()
	}
	if validation.Code != want || validation.Msg != msg {
		t.Errorf("%s: (Code, Msg) = (%q, %q), want (%q, %q)", name, validation.Code, validation.Msg, want, msg)
	}
}

// An explicit sub-account 0 on a batch trigger cancel is refused with
// ERROR_CODE_INVALID_ARGUMENT; on any other call it keeps no code.
func TestBatchCancelTriggersRefusesSubAccountZeroWithInvalidArgument(t *testing.T) {
	handler := &ocoHandler{}
	service := newTriggerControlServiceWith(t, handler)
	zero := publicid.Format(publicid.Account, 0)
	_, err := service.BatchCancel(context.Background(), nil, []string{publicid.Format(publicid.Trigger, 12)}, &zero, nil)
	requireRefusal(t, "batch cancel", err, orderv1.ErrorCode_ERROR_CODE_INVALID_ARGUMENT, "sub_account_id must be a non-zero \"acc_\" public ID")
	if len(handler.batches) != 0 {
		t.Fatalf("sent %d batches, want none", len(handler.batches))
	}
	_, err = service.CancelAll(context.Background(), nil, CancelAllTriggersParams{SubAccountID: &zero})
	requireRefusal(t, "cancel all", err, orderv1.ErrorCode_ERROR_CODE_UNSPECIFIED, "sub_account_id must be a non-zero \"acc_\" public ID")
}

func TestCancelAllSymbolScopeAndUnknownSymbolsCarryTheContractCodes(t *testing.T) {
	ids := make([]uint32, 101)
	for i := range ids {
		ids[i] = uint32(i + 1)
	}
	_, err := ResolveCancelAllSymbolIDs(nil, nil, nil, ids, "orders.cancel_all")
	requireRefusal(t, "over 100 symbols", err, orderv1.ErrorCode_ERROR_CODE_CANCEL_SCOPE_TOO_LARGE, "orders.cancel_all accepts at most 100 symbol_ids")

	hydrated := catalogs.NewManager()
	hydrateBTCAndETH(t, hydrated)
	unknown := "DOGE-USDT"
	const unknownMsg = "Unknown symbol 'DOGE-USDT'; leave Config.SkipCatalogHydration unset and call Client.WaitForCatalogs(ctx), or pass a symbol_id where the call takes one"
	_, err = ResolveCancelAllSymbolIDs(hydrated, &unknown, nil, nil, "orders.cancel_all")
	requireRefusal(t, "cancel all unknown symbol", err, orderv1.ErrorCode_ERROR_CODE_UNKNOWN_SYMBOL, unknownMsg)
	_, err = resolveTradedSymbolID(hydrated, &unknown, nil, "orders.create")
	requireRefusal(t, "unknown symbol", err, orderv1.ErrorCode_ERROR_CODE_UNKNOWN_SYMBOL, unknownMsg)
	// Without listed pairs the name may be a real market the SDK has not
	// loaded: the refusal keeps no code.
	_, err = resolveTradedSymbolID(catalogs.NewManager(), &unknown, nil, "orders.create")
	requireRefusal(t, "unhydrated catalogs", err, orderv1.ErrorCode_ERROR_CODE_UNSPECIFIED, unknownMsg)
	// Market data reads keep the uncoded refusal.
	_, err = ResolveSymbolID(hydrated, &unknown, nil, "market_data")
	requireRefusal(t, "market data", err, orderv1.ErrorCode_ERROR_CODE_UNSPECIFIED, unknownMsg)
}
