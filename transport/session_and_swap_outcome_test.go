package transport

import (
	"errors"
	"fmt"
	"testing"

	"connectrpc.com/connect"
	"google.golang.org/protobuf/proto"

	sdkerrors "github.com/Fabric-Labs/polyester-sdk-go/errors"
	authv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/auth/v1"
	swapv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/swap/v1"
)

func connectErrorWith(code connect.Code, detail proto.Message) error {
	err := connect.NewError(code, errors.New("refused"))
	d, detailErr := connect.NewErrorDetail(detail)
	if detailErr != nil {
		panic(detailErr)
	}
	err.AddDetail(d)
	return MapError(err)
}

// A refused session reads the same over REST and ConnectRPC: an
// *errors.AuthError with the same auth code, not retryable, nothing done.
func TestARefusedSessionIsAnAuthErrorOverBothTransports(t *testing.T) {
	for _, tc := range []struct {
		rest string
		code authv1.AuthErrorCode
	}{
		{"AUTH_SESSION_ENDED", authv1.AuthErrorCode_AUTH_SESSION_ENDED},
		{"UNAUTHENTICATED", authv1.AuthErrorCode_AUTH_AUTHENTICATION_REQUIRED},
	} {
		overREST := callOrdersAgainst(t, 401, "application/problem+json", fmt.Sprintf(`{"code":%q,"status":401,"detail":"ended"}`, tc.rest))
		overConnect := connectErrorWith(connect.CodeUnauthenticated, &authv1.AuthErrorDetail{Code: tc.code, Message: "ended"})
		for transport, err := range map[string]error{"REST": overREST, "ConnectRPC": overConnect} {
			var authErr *sdkerrors.AuthError
			if !errors.As(err, &authErr) {
				t.Fatalf("%s %s: %T %v, want *errors.AuthError", tc.rest, transport, err, err)
			}
			if got := sdkerrors.AuthErrorCode(err); got != tc.code.String() {
				t.Fatalf("%s %s: AuthErrorCode = %q, want %q", tc.rest, transport, got, tc.code.String())
			}
			if sdkerrors.IsRetryable(err) || sdkerrors.MutationOutcomeUnknown(err) {
				t.Fatalf("%s %s: retryable=%v unknown=%v", tc.rest, transport, sdkerrors.IsRetryable(err), sdkerrors.MutationOutcomeUnknown(err))
			}
		}
	}
}

// Swap INTERNAL_ERROR (20, ConnectRPC internal) changed nothing, as its
// contract says: no Swap was created, reserved or canceled. A definite
// failure, not retryable.
func TestSwapInternalErrorIsADefiniteFailure(t *testing.T) {
	err := connectErrorWith(connect.CodeInternal, &swapv1.ErrorDetail{Code: swapv1.ErrorCode_INTERNAL_ERROR})
	if sdkerrors.MutationOutcomeUnknown(err) || sdkerrors.IsRetryable(err) {
		t.Fatalf("%T %v: unknown=%v retryable=%v", err, err, sdkerrors.MutationOutcomeUnknown(err), sdkerrors.IsRetryable(err))
	}
	var apiErr *sdkerrors.APIError
	if !errors.As(err, &apiErr) || apiErr.Code != "INTERNAL_ERROR" {
		t.Fatalf("%T %+v, want *errors.APIError with code INTERNAL_ERROR", err, err)
	}
}
