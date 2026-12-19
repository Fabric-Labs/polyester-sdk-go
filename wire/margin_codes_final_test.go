package wire

import (
	"errors"
	"testing"

	"connectrpc.com/connect"
	sdkerrors "github.com/Fabric-Labs/polyester-sdk-go/errors"
	orderv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/orders/v1"
)

// The margin order codes 347 to 350 are final refusals, never retried. Margin
// trading is not available yet: an order that sets allow_borrow is refused
// with ERROR_CODE_ROLE_MARGIN_TRADE_DENY (347),
// ERROR_CODE_API_KEY_MARGIN_TRADE_DENY (348) or
// ERROR_CODE_POLICY_MARGIN_TRADE_DENY (349), answered permission denied, or
// ERROR_CODE_BORROW_NOT_AVAILABLE (350), answered failed precondition. Each
// reads by its name as a refusal that changed nothing: sending the same order
// again fails the same way.
func TestMarginCodesAreFinalRefusals(t *testing.T) {
	for _, tc := range []struct {
		number int32
		name   string
		code   connect.Code
	}{
		{347, "ERROR_CODE_ROLE_MARGIN_TRADE_DENY", connect.CodePermissionDenied},
		{348, "ERROR_CODE_API_KEY_MARGIN_TRADE_DENY", connect.CodePermissionDenied},
		{349, "ERROR_CODE_POLICY_MARGIN_TRADE_DENY", connect.CodePermissionDenied},
		{350, "ERROR_CODE_BORROW_NOT_AVAILABLE", connect.CodeFailedPrecondition},
	} {
		if got := orderv1.ErrorCode(tc.number).String(); got != tc.name {
			t.Fatalf("%d is named %s, want %s", tc.number, got, tc.name)
		}
		err := connect.NewError(tc.code, errors.New("margin trading is not available yet"))
		detail, detailErr := connect.NewErrorDetail(&orderv1.ErrorDetail{Code: orderv1.ErrorCode(tc.number)})
		if detailErr != nil {
			t.Fatal(detailErr)
		}
		err.AddDetail(detail)
		mapped := MapConnectError(err)
		var api *sdkerrors.APIError
		var auth *sdkerrors.AuthError
		var server *sdkerrors.ServerError
		switch {
		case errors.As(mapped, &server):
			t.Fatalf("%s: read as a server error: %+v", tc.name, mapped)
		case errors.As(mapped, &api):
			if api.Code != tc.name {
				t.Fatalf("%s: APIError code %q", tc.name, api.Code)
			}
		case errors.As(mapped, &auth):
			if auth.Code != tc.name {
				t.Fatalf("%s: AuthError code %q", tc.name, auth.Code)
			}
		default:
			t.Fatalf("%s: %T %+v", tc.name, mapped, mapped)
		}
		if sdkerrors.IsRetryable(mapped) || sdkerrors.MutationOutcomeUnknown(mapped) {
			t.Fatalf("%s: retryable=%v unknown=%v, want a final refusal", tc.name, sdkerrors.IsRetryable(mapped), sdkerrors.MutationOutcomeUnknown(mapped))
		}
	}
}
