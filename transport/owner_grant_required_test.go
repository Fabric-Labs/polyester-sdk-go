package transport

import (
	"errors"
	"testing"

	sdkerrors "github.com/Fabric-Labs/polyester-sdk-go/errors"
	"github.com/Fabric-Labs/polyester-sdk-go/gen/auth/v1/authv1connect"
)

// A REST problem at 403 naming OWNER_GRANT_REQUIRED, in either spelling, is
// a final auth error from the policy and API key services that answer it.
func TestRESTOwnerGrantRequiredIsAFinalAuthError(t *testing.T) {
	for _, procedure := range []string{
		authv1connect.PolicyServiceCreateApiPolicyProcedure,
		authv1connect.PolicyServiceSetSubaccountPolicyProcedure,
		authv1connect.ApiKeyServiceSetAssistantKeysProcedure,
	} {
		for _, code := range []string{"OWNER_GRANT_REQUIRED", "AUTH_OWNER_GRANT_REQUIRED"} {
			err := problemAt(t, procedure, 403, code)
			var auth *sdkerrors.AuthError
			if !errors.As(err, &auth) {
				t.Fatalf("%s %s: %T %v", procedure, code, err, err)
			}
			if got := sdkerrors.AuthErrorCode(err); got != sdkerrors.AuthCodeOwnerGrantRequired {
				t.Fatalf("%s %s: AuthErrorCode=%q", procedure, code, got)
			}
			if sdkerrors.IsRetryable(err) || sdkerrors.MutationOutcomeUnknown(err) {
				t.Fatalf("%s %s: retryable=%v unknown=%v", procedure, code, sdkerrors.IsRetryable(err), sdkerrors.MutationOutcomeUnknown(err))
			}
		}
	}
}
