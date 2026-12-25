package wire

import (
	"errors"
	"testing"

	"connectrpc.com/connect"
	sdkerrors "github.com/Fabric-Labs/polyester-sdk-go/errors"
	orderv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/orders/v1"
)

// The margin and borrow order codes refuse an order that changed nothing.
// Each reads by its name, under the ConnectRPC code it is answered with:
//   - final, never retried, as sending the same order again fails the same
//     way: ERROR_CODE_ROLE_MARGIN_TRADE_DENY (347),
//     ERROR_CODE_API_KEY_MARGIN_TRADE_DENY (348) and
//     ERROR_CODE_POLICY_MARGIN_TRADE_DENY (349), answered permission denied;
//     ERROR_CODE_ASSET_NOT_BORROWABLE (350),
//     ERROR_CODE_ACCOUNT_MARGIN_NOT_ENABLED (352),
//     ERROR_CODE_ACCOUNT_DEBT_LIMIT_REACHED (353),
//     ERROR_CODE_INSUFFICIENT_MARGIN (355),
//     ERROR_CODE_CREDIT_ORDER_NOT_MODIFIABLE (358) and
//     ERROR_CODE_ACCOUNT_LIQUIDATING (359), answered failed precondition;
//   - retryable with backoff: ERROR_CODE_BORROW_CAPACITY_UNAVAILABLE (351),
//     answered failed precondition, and ERROR_CODE_INDEX_PRICE_STALE (356),
//     ERROR_CODE_LENDING_POOL_UNAVAILABLE (357) and
//     ERROR_CODE_CAPITAL_VIEW_UNAVAILABLE (360), answered unavailable.
func TestMarginCodesAreRefusalsThatChangedNothing(t *testing.T) {
	for _, tc := range []struct {
		number    int32
		name      string
		code      connect.Code
		retryable bool
	}{
		{347, "ERROR_CODE_ROLE_MARGIN_TRADE_DENY", connect.CodePermissionDenied, false},
		{348, "ERROR_CODE_API_KEY_MARGIN_TRADE_DENY", connect.CodePermissionDenied, false},
		{349, "ERROR_CODE_POLICY_MARGIN_TRADE_DENY", connect.CodePermissionDenied, false},
		{350, "ERROR_CODE_ASSET_NOT_BORROWABLE", connect.CodeFailedPrecondition, false},
		{351, "ERROR_CODE_BORROW_CAPACITY_UNAVAILABLE", connect.CodeFailedPrecondition, true},
		{352, "ERROR_CODE_ACCOUNT_MARGIN_NOT_ENABLED", connect.CodeFailedPrecondition, false},
		{353, "ERROR_CODE_ACCOUNT_DEBT_LIMIT_REACHED", connect.CodeFailedPrecondition, false},
		{355, "ERROR_CODE_INSUFFICIENT_MARGIN", connect.CodeFailedPrecondition, false},
		{356, "ERROR_CODE_INDEX_PRICE_STALE", connect.CodeUnavailable, true},
		{357, "ERROR_CODE_LENDING_POOL_UNAVAILABLE", connect.CodeUnavailable, true},
		{358, "ERROR_CODE_CREDIT_ORDER_NOT_MODIFIABLE", connect.CodeFailedPrecondition, false},
		{359, "ERROR_CODE_ACCOUNT_LIQUIDATING", connect.CodeFailedPrecondition, false},
		{360, "ERROR_CODE_CAPITAL_VIEW_UNAVAILABLE", connect.CodeUnavailable, true},
	} {
		if got := orderv1.ErrorCode(tc.number).String(); got != tc.name {
			t.Fatalf("%d is named %s, want %s", tc.number, got, tc.name)
		}
		err := connect.NewError(tc.code, errors.New("refused"))
		detail, detailErr := connect.NewErrorDetail(&orderv1.ErrorDetail{Code: orderv1.ErrorCode(tc.number)})
		if detailErr != nil {
			t.Fatal(detailErr)
		}
		err.AddDetail(detail)
		mapped := MapConnectError(err)
		if got := mappedCode(mapped); got != tc.name {
			t.Fatalf("%s: %T %+v carries code %q", tc.name, mapped, mapped, got)
		}
		if sdkerrors.IsRetryable(mapped) != tc.retryable || sdkerrors.MutationOutcomeUnknown(mapped) {
			t.Fatalf("%s: retryable=%v unknown=%v, want retryable=%v and nothing done", tc.name, sdkerrors.IsRetryable(mapped), sdkerrors.MutationOutcomeUnknown(mapped), tc.retryable)
		}
	}
}

// A cancel-all-after arm refused because eight other keys hold timers is
// answered 429 (resource exhausted), but waiting does not make room: only
// another key's disarm or fire does. It is not retryable by backoff.
func TestCancelAllAfterKeyLimitIsNotRetryable(t *testing.T) {
	err := connect.NewError(connect.CodeResourceExhausted, errors.New("refused"))
	detail, detailErr := connect.NewErrorDetail(&orderv1.ErrorDetail{Code: orderv1.ErrorCode_ERROR_CODE_CANCEL_ALL_AFTER_KEY_LIMIT_REACHED})
	if detailErr != nil {
		t.Fatal(detailErr)
	}
	err.AddDetail(detail)
	mapped := MapConnectError(err)
	if sdkerrors.IsRetryable(mapped) || sdkerrors.MutationOutcomeUnknown(mapped) {
		t.Fatalf("%T %+v: retryable=%v unknown=%v", mapped, mapped, sdkerrors.IsRetryable(mapped), sdkerrors.MutationOutcomeUnknown(mapped))
	}
}

// mappedCode is the code an SDK error carries, whatever its type.
func mappedCode(err error) string {
	var api *sdkerrors.APIError
	var auth *sdkerrors.AuthError
	var server *sdkerrors.ServerError
	var rate *sdkerrors.RateLimitError
	switch {
	case errors.As(err, &api):
		return api.Code
	case errors.As(err, &auth):
		return auth.Code
	case errors.As(err, &server):
		return server.Code
	case errors.As(err, &rate):
		return rate.Code
	}
	return ""
}

// ERROR_CODE_INDEX_PRICE_STALE (356), ERROR_CODE_LENDING_POOL_UNAVAILABLE
// (357) and ERROR_CODE_CAPITAL_VIEW_UNAVAILABLE (360) changed nothing and say
// "Retry shortly" whatever the status they are answered with: retryable
// answered failed precondition, as answered unavailable.
func TestRetryShortlyMarginCodesAreRetryableUnderAnyStatus(t *testing.T) {
	for _, number := range []int32{356, 357, 360} {
		for _, code := range []connect.Code{connect.CodeFailedPrecondition, connect.CodeUnavailable} {
			err := connect.NewError(code, errors.New("retry shortly"))
			detail, detailErr := connect.NewErrorDetail(&orderv1.ErrorDetail{Code: orderv1.ErrorCode(number)})
			if detailErr != nil {
				t.Fatal(detailErr)
			}
			err.AddDetail(detail)
			mapped := MapConnectError(err)
			if !sdkerrors.IsRetryable(mapped) || sdkerrors.MutationOutcomeUnknown(mapped) {
				t.Fatalf("%s answered %s: %T retryable=%v unknown=%v", orderv1.ErrorCode(number), code, mapped, sdkerrors.IsRetryable(mapped), sdkerrors.MutationOutcomeUnknown(mapped))
			}
		}
	}
}
