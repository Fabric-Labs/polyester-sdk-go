package wire

import (
	"errors"
	"testing"

	"connectrpc.com/connect"
	sdkerrors "github.com/Fabric-Labs/polyester-sdk-go/errors"
	aiv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/ai/v1"
	alertsv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/alerts/v1"
	authv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/auth/v1"
	withdrawv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/chain/withdraw/v1"
	claimsv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/claims/v1"
	ledgerrdv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/ledger/read/v1"
	marketoverviewv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/marketoverview/v1"
	notificationsv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/notifications/v1"
	orderv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/orders/v1"
	strategiesv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/strategies/v1"
	quickswapv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/swap/quickswap/v1"
	swapv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/swap/v1"
	transferv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/transfer/v1"
	"google.golang.org/protobuf/proto"
)

// typedOutcome is how a reply carrying a typed code classifies.
type typedOutcome int

const (
	// definite: the server decided; not an unknown outcome, not retried.
	definite typedOutcome = iota
	// definiteRetryLater: the server decided and its contract says to retry
	// later.
	definiteRetryLater
	// outcomeUnknown: a generic code that can still follow a write the
	// service already forwarded.
	outcomeUnknown
)

func (o typedOutcome) String() string {
	return [...]string{"definite", "definite and retryable", "outcome unknown"}[o]
}

func mappedWithDetail(t *testing.T, code connect.Code, detail proto.Message) error {
	t.Helper()
	err := connect.NewError(code, errors.New("refused"))
	encoded, detailErr := connect.NewErrorDetail(detail)
	if detailErr != nil {
		t.Fatal(detailErr)
	}
	err.AddDetail(encoded)
	return MapConnectError(err)
}

// typedCode is the service code an SDK error carries, whatever its type.
func typedCode(err error) string {
	var (
		api        *sdkerrors.APIError
		server     *sdkerrors.ServerError
		rate       *sdkerrors.RateLimitError
		auth       *sdkerrors.AuthError
		validation *sdkerrors.ValidationError
	)
	switch {
	case errors.As(err, &api):
		return api.Code
	case errors.As(err, &server):
		return server.Code
	case errors.As(err, &rate):
		return rate.Code
	case errors.As(err, &auth):
		return auth.Code
	case errors.As(err, &validation):
		return validation.Code
	}
	return ""
}

func assertTypedOutcome(t *testing.T, err error, want typedOutcome, wantCode string) {
	t.Helper()
	got := definite
	switch {
	case sdkerrors.MutationOutcomeUnknown(err) && !sdkerrors.IsRetryable(err):
		got = outcomeUnknown
	case !sdkerrors.MutationOutcomeUnknown(err) && sdkerrors.IsRetryable(err):
		got = definiteRetryLater
	case sdkerrors.MutationOutcomeUnknown(err) || sdkerrors.IsRetryable(err):
		t.Fatalf("%T %v: unknown=%v retryable=%v", err, err, sdkerrors.MutationOutcomeUnknown(err), sdkerrors.IsRetryable(err))
	}
	if got != want {
		t.Fatalf("%T %+v classifies %s, want %s", err, err, got, want)
	}
	if code := typedCode(err); code != wantCode {
		t.Fatalf("%T %+v carries code %q, want %q", err, err, code, wantCode)
	}
}

// A reply whose ConnectRPC detail carries a typed code under unavailable is a
// definite server decision. Only the generic codes a service can still answer
// after it forwarded a write are unknown outcomes, and only the codes whose
// contract says to retry later are retryable.
func TestTypedUnavailableCodeIsADefiniteDecision(t *testing.T) {
	for _, tc := range []struct {
		name   string
		detail proto.Message
		want   typedOutcome
		code   string
	}{
		// Generic codes still unknown on a write, until the contract splits them.
		{"orders/UPSTREAM_ERROR", &orderv1.ErrorDetail{Code: orderv1.ErrorCode_ERROR_CODE_UPSTREAM_ERROR}, outcomeUnknown, "ERROR_CODE_UPSTREAM_ERROR"},
		{"orders/UNAVAILABLE", &orderv1.ErrorDetail{Code: orderv1.ErrorCode_ERROR_CODE_UNAVAILABLE}, outcomeUnknown, "ERROR_CODE_UNAVAILABLE"},
		{"withdraw/SERVICE_UNAVAILABLE", &withdrawv1.ErrorDetail{Code: withdrawv1.ErrorCode_ERROR_CODE_SERVICE_UNAVAILABLE}, outcomeUnknown, "ERROR_CODE_SERVICE_UNAVAILABLE"},
		{"transfer/SERVICE_UNAVAILABLE", &transferv1.ErrorDetail{Code: transferv1.ErrorCode_ERROR_CODE_SERVICE_UNAVAILABLE}, outcomeUnknown, "ERROR_CODE_SERVICE_UNAVAILABLE"},
		{"swap/SERVICE_UNAVAILABLE", &swapv1.ErrorDetail{Code: swapv1.ErrorCode_SERVICE_UNAVAILABLE}, outcomeUnknown, "SERVICE_UNAVAILABLE"},
		{"ai/SERVICE_UNAVAILABLE", &aiv1.ErrorDetail{Code: aiv1.ErrorCode_SERVICE_UNAVAILABLE}, outcomeUnknown, "SERVICE_UNAVAILABLE"},
		{"strategies/SERVICE_UNAVAILABLE", &strategiesv1.ErrorDetail{Code: strategiesv1.ErrorCode_SERVICE_UNAVAILABLE}, outcomeUnknown, "SERVICE_UNAVAILABLE"},

		// The contract says to retry later.
		{"orders/FEE_SCHEDULE_UNAVAILABLE", &orderv1.ErrorDetail{Code: orderv1.ErrorCode_ERROR_CODE_FEE_SCHEDULE_UNAVAILABLE}, definiteRetryLater, "ERROR_CODE_FEE_SCHEDULE_UNAVAILABLE"},
		{"orders/QUICKSWAP_BROKER_FEE_TERMS_UNAVAILABLE", &orderv1.ErrorDetail{Code: orderv1.ErrorCode_ERROR_CODE_QUICKSWAP_BROKER_FEE_TERMS_UNAVAILABLE}, definiteRetryLater, "ERROR_CODE_QUICKSWAP_BROKER_FEE_TERMS_UNAVAILABLE"},
		{"orders/QUICKSWAP_BROKER_ACCOUNT_UNAVAILABLE", &orderv1.ErrorDetail{Code: orderv1.ErrorCode_ERROR_CODE_QUICKSWAP_BROKER_ACCOUNT_UNAVAILABLE}, definiteRetryLater, "ERROR_CODE_QUICKSWAP_BROKER_ACCOUNT_UNAVAILABLE"},
		{"withdraw/ACCOUNT_SHARD_UNAVAILABLE", &withdrawv1.ErrorDetail{Code: withdrawv1.ErrorCode_ERROR_CODE_ACCOUNT_SHARD_UNAVAILABLE}, definiteRetryLater, "ERROR_CODE_ACCOUNT_SHARD_UNAVAILABLE"},
		{"withdraw/CAPITAL_VIEW_UNAVAILABLE", &withdrawv1.ErrorDetail{Code: withdrawv1.ErrorCode_ERROR_CODE_CAPITAL_VIEW_UNAVAILABLE}, definiteRetryLater, "ERROR_CODE_CAPITAL_VIEW_UNAVAILABLE"},
		{"withdraw/SUPPLY_UNAVAILABLE", &withdrawv1.ErrorDetail{Code: withdrawv1.ErrorCode_ERROR_CODE_SUPPLY_UNAVAILABLE}, definiteRetryLater, "ERROR_CODE_SUPPLY_UNAVAILABLE"},
		{"transfer/ACCOUNT_SHARD_UNAVAILABLE", &transferv1.ErrorDetail{Code: transferv1.ErrorCode_ERROR_CODE_ACCOUNT_SHARD_UNAVAILABLE}, definiteRetryLater, "ERROR_CODE_ACCOUNT_SHARD_UNAVAILABLE"},
		{"transfer/CAPITAL_VIEW_UNAVAILABLE", &transferv1.ErrorDetail{Code: transferv1.ErrorCode_ERROR_CODE_CAPITAL_VIEW_UNAVAILABLE}, definiteRetryLater, "ERROR_CODE_CAPITAL_VIEW_UNAVAILABLE"},
		{"ledger/UPSTREAM_ERROR", &ledgerrdv1.ErrorDetail{Code: ledgerrdv1.ErrorCode_ERROR_CODE_UPSTREAM_ERROR}, definiteRetryLater, "ERROR_CODE_UPSTREAM_ERROR"},
		{"claims/SERVICE_UNAVAILABLE", &claimsv1.ErrorDetail{Code: claimsv1.ErrorCode_ERROR_CODE_SERVICE_UNAVAILABLE}, definiteRetryLater, "ERROR_CODE_SERVICE_UNAVAILABLE"},
		{"alerts/SERVICE_UNAVAILABLE", &alertsv1.ErrorDetail{Code: alertsv1.ErrorCode_SERVICE_UNAVAILABLE}, definiteRetryLater, "SERVICE_UNAVAILABLE"},
		{"alerts/PRICE_UNAVAILABLE", &alertsv1.ErrorDetail{Code: alertsv1.ErrorCode_PRICE_UNAVAILABLE}, definiteRetryLater, "PRICE_UNAVAILABLE"},
		{"notifications/SERVICE_UNAVAILABLE", &notificationsv1.ErrorDetail{Code: notificationsv1.ErrorCode_SERVICE_UNAVAILABLE}, definiteRetryLater, "SERVICE_UNAVAILABLE"},
		{"swap/QUOTE_UNAVAILABLE", &swapv1.ErrorDetail{Code: swapv1.ErrorCode_QUOTE_UNAVAILABLE}, definiteRetryLater, "QUOTE_UNAVAILABLE"},
		{"quickswap/QUOTE_UNAVAILABLE", &quickswapv1.ErrorDetail{Code: quickswapv1.ErrorCode_QUOTE_UNAVAILABLE}, definiteRetryLater, "QUOTE_UNAVAILABLE"},

		{"claims/CLAIM_TEMPORARILY_UNAVAILABLE", &claimsv1.ErrorDetail{Code: claimsv1.ErrorCode_ERROR_CODE_CLAIM_TEMPORARILY_UNAVAILABLE}, definiteRetryLater, "ERROR_CODE_CLAIM_TEMPORARILY_UNAVAILABLE"},

		// The unavailable status says to try again later, and the typed code
		// that nothing happened: definite and retryable.
		{"withdraw/CHAIN_METADATA_UNAVAILABLE", &withdrawv1.ErrorDetail{Code: withdrawv1.ErrorCode_ERROR_CODE_CHAIN_METADATA_UNAVAILABLE}, definiteRetryLater, "ERROR_CODE_CHAIN_METADATA_UNAVAILABLE"},
		{"withdraw/DESTINATION_VALIDATION_UNAVAILABLE", &withdrawv1.ErrorDetail{Code: withdrawv1.ErrorCode_ERROR_CODE_DESTINATION_VALIDATION_UNAVAILABLE}, definiteRetryLater, "ERROR_CODE_DESTINATION_VALIDATION_UNAVAILABLE"},
		{"withdraw/FEE_UNAVAILABLE", &withdrawv1.ErrorDetail{Code: withdrawv1.ErrorCode_ERROR_CODE_FEE_UNAVAILABLE}, definiteRetryLater, "ERROR_CODE_FEE_UNAVAILABLE"},
		{"withdraw/STEP_UP_UNAVAILABLE", &withdrawv1.ErrorDetail{Code: withdrawv1.ErrorCode_ERROR_CODE_STEP_UP_UNAVAILABLE}, definiteRetryLater, "ERROR_CODE_STEP_UP_UNAVAILABLE"},
		{"transfer/STEP_UP_UNAVAILABLE", &transferv1.ErrorDetail{Code: transferv1.ErrorCode_ERROR_CODE_STEP_UP_UNAVAILABLE}, definiteRetryLater, "ERROR_CODE_STEP_UP_UNAVAILABLE"},
		{"ledger/WALLET_RESOLUTION_UNAVAILABLE", &ledgerrdv1.ErrorDetail{Code: ledgerrdv1.ErrorCode_ERROR_CODE_WALLET_RESOLUTION_UNAVAILABLE}, definiteRetryLater, "ERROR_CODE_WALLET_RESOLUTION_UNAVAILABLE"},
		{"marketoverview/UNAVAILABLE", &marketoverviewv1.ErrorDetail{Code: marketoverviewv1.ErrorCode_ERROR_CODE_UNAVAILABLE}, definiteRetryLater, "ERROR_CODE_UNAVAILABLE"},
		{"marketoverview/UPSTREAM_ERROR", &marketoverviewv1.ErrorDetail{Code: marketoverviewv1.ErrorCode_ERROR_CODE_UPSTREAM_ERROR}, definiteRetryLater, "ERROR_CODE_UPSTREAM_ERROR"},
		// A code number this SDK cannot name, answered unavailable, may be a
		// newer outcome-unknown code: its meaning can't be known, so it stays
		// an unknown outcome, the number kept for diagnosis.
		{"orders/unknown number", &orderv1.ErrorDetail{Code: orderv1.ErrorCode(9999)}, outcomeUnknown, "UNKNOWN_ERROR_CODE(9999)"},
		{"withdraw/unknown number", &withdrawv1.ErrorDetail{Code: withdrawv1.ErrorCode(9999)}, outcomeUnknown, "9999"},
		{"transfer/unknown number", &transferv1.ErrorDetail{Code: transferv1.ErrorCode(9999)}, outcomeUnknown, "9999"},
		{"ledger/unknown number", &ledgerrdv1.ErrorDetail{Code: ledgerrdv1.ErrorCode(9999)}, outcomeUnknown, "9999"},
		{"claims/unknown number", &claimsv1.ErrorDetail{Code: claimsv1.ErrorCode(9999)}, outcomeUnknown, "9999"},
		{"strategies/unknown number", &strategiesv1.ErrorDetail{Code: strategiesv1.ErrorCode(9999)}, outcomeUnknown, "9999"},
		{"ai/unknown number", &aiv1.ErrorDetail{Code: aiv1.ErrorCode(9999)}, outcomeUnknown, "9999"},
		{"alerts/unknown number", &alertsv1.ErrorDetail{Code: alertsv1.ErrorCode(9999)}, outcomeUnknown, "9999"},

		// Definite, not retried: the write was applied, or the contract says
		// retrying does not help.
		{"quickswap/ADDRESS_UNAVAILABLE", &quickswapv1.ErrorDetail{Code: quickswapv1.ErrorCode_ADDRESS_UNAVAILABLE}, definite, "ADDRESS_UNAVAILABLE"},
		{"claims/CLAIM_PAYOUT_UNAVAILABLE", &claimsv1.ErrorDetail{Code: claimsv1.ErrorCode_ERROR_CODE_CLAIM_PAYOUT_UNAVAILABLE}, definite, "ERROR_CODE_CLAIM_PAYOUT_UNAVAILABLE"},
		{"orders/ACCOUNT_ROUTING_INVALID", &orderv1.ErrorDetail{Code: orderv1.ErrorCode_ERROR_CODE_ACCOUNT_ROUTING_INVALID}, definite, "ERROR_CODE_ACCOUNT_ROUTING_INVALID"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assertTypedOutcome(t, mappedWithDetail(t, connect.CodeUnavailable, tc.detail), tc.want, tc.code)
		})
	}
}

// The generic codes are unknown outcomes whatever the ConnectRPC code they
// arrive with: what they say is in the code, not in the status.
func TestGenericOutcomeUnknownCodesAreUnknownUnderAnyStatus(t *testing.T) {
	for _, status := range []connect.Code{connect.CodeUnavailable, connect.CodeInternal, connect.CodeDeadlineExceeded} {
		for _, detail := range []proto.Message{
			&orderv1.ErrorDetail{Code: orderv1.ErrorCode_ERROR_CODE_UNAVAILABLE},
			&orderv1.ErrorDetail{Code: orderv1.ErrorCode_ERROR_CODE_UPSTREAM_ERROR},
			&withdrawv1.ErrorDetail{Code: withdrawv1.ErrorCode_ERROR_CODE_SERVICE_UNAVAILABLE},
			&transferv1.ErrorDetail{Code: transferv1.ErrorCode_ERROR_CODE_SERVICE_UNAVAILABLE},
		} {
			err := mappedWithDetail(t, status, detail)
			if !sdkerrors.MutationOutcomeUnknown(err) || sdkerrors.IsRetryable(err) {
				t.Fatalf("%s %v: %T %+v unknown=%v retryable=%v", status, detail, err, err, sdkerrors.MutationOutcomeUnknown(err), sdkerrors.IsRetryable(err))
			}
		}
	}
}

// A version or ID mismatch is answered aborted: re-read, then decide. A code
// this SDK version can't name yet, such as a mismatch code published after
// it, is the server's decision all the same.
func TestUnknownCodeNumberUnderAbortedIsDefinite(t *testing.T) {
	for _, detail := range []proto.Message{
		&orderv1.ErrorDetail{Code: orderv1.ErrorCode(9999)},
		&strategiesv1.ErrorDetail{Code: strategiesv1.ErrorCode(9999)},
	} {
		err := mappedWithDetail(t, connect.CodeAborted, detail)
		var api *sdkerrors.APIError
		if !errors.As(err, &api) || api.Code == "" || api.Code == "aborted" {
			t.Fatalf("%T %+v", err, err)
		}
		assertTypedOutcome(t, err, definite, api.Code)
	}
}

// Every published service's ErrorDetail is decoded, so its code surfaces.
func TestEveryServiceErrorDetailSurfacesItsCode(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status connect.Code
		detail proto.Message
		code   string
	}{
		{"ai", connect.CodeFailedPrecondition, &aiv1.ErrorDetail{Code: aiv1.ErrorCode_RUN_ACTIVE}, "RUN_ACTIVE"},
		{"alerts", connect.CodeFailedPrecondition, &alertsv1.ErrorDetail{Code: alertsv1.ErrorCode_ALERT_TRIGGERED}, "ALERT_TRIGGERED"},
		{"swap", connect.CodeAlreadyExists, &swapv1.ErrorDetail{Code: swapv1.ErrorCode_IDEMPOTENCY_CONFLICT}, "IDEMPOTENCY_CONFLICT"},
		{"quickswap", connect.CodeFailedPrecondition, &quickswapv1.ErrorDetail{Code: quickswapv1.ErrorCode_ADDRESS_CONFLICT}, "ADDRESS_CONFLICT"},
		{"strategies", connect.CodeFailedPrecondition, &strategiesv1.ErrorDetail{Code: strategiesv1.ErrorCode_BOT_NOT_STOPPED}, "BOT_NOT_STOPPED"},
		{"notifications", connect.CodeInvalidArgument, &notificationsv1.ErrorDetail{Code: notificationsv1.ErrorCode(1)}, notificationsv1.ErrorCode(1).String()},
		{"marketoverview", connect.CodeInvalidArgument, &marketoverviewv1.ErrorDetail{Code: marketoverviewv1.ErrorCode(1)}, marketoverviewv1.ErrorCode(1).String()},
		{"profile", connect.CodeInvalidArgument, &authv1.ProfileErrorDetail{Code: authv1.ProfileErrorCode(1)}, authv1.ProfileErrorCode(1).String()},
		{"claims", connect.CodeFailedPrecondition, &claimsv1.ErrorDetail{Code: claimsv1.ErrorCode_ERROR_CODE_CLAIM_UNAVAILABLE}, "ERROR_CODE_CLAIM_UNAVAILABLE"},
		{"ledger", connect.CodeInvalidArgument, &ledgerrdv1.ErrorDetail{Code: ledgerrdv1.ErrorCode(1)}, ledgerrdv1.ErrorCode(1).String()},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assertTypedOutcome(t, mappedWithDetail(t, tc.status, tc.detail), definite, tc.code)
		})
	}
}

// Claims ERROR_CODE_CONFLICT: "The request encountered concurrent claim
// activity. Retry the request." A decision, and one to retry. The same name
// from withdraw or internal transfers is not retryable.
func TestClaimsConflictIsDefiniteAndRetryable(t *testing.T) {
	assertTypedOutcome(t, mappedWithDetail(t, connect.CodeAborted, &claimsv1.ErrorDetail{Code: claimsv1.ErrorCode_ERROR_CODE_CONFLICT}), definiteRetryLater, "ERROR_CODE_CONFLICT")
	assertTypedOutcome(t, mappedWithDetail(t, connect.CodeAborted, &transferv1.ErrorDetail{Code: transferv1.ErrorCode_ERROR_CODE_CONFLICT}), definite, "ERROR_CODE_CONFLICT")
	assertTypedOutcome(t, mappedWithDetail(t, connect.CodeAborted, &withdrawv1.ErrorDetail{Code: withdrawv1.ErrorCode_ERROR_CODE_CONFLICT}), definite, "ERROR_CODE_CONFLICT")
}

// Without a typed code, unavailable stays what it was: an unknown outcome. So
// does a code number this SDK cannot name under internal, a server failure.
func TestServerFailureWithoutANameableCodeStaysUnknown(t *testing.T) {
	for _, err := range []error{
		MapConnectError(connect.NewError(connect.CodeUnavailable, errors.New("upstream connect error"))),
		mappedWithDetail(t, connect.CodeInternal, &orderv1.ErrorDetail{Code: orderv1.ErrorCode(9999)}),
		mappedWithDetail(t, connect.CodeInternal, &withdrawv1.ErrorDetail{Code: withdrawv1.ErrorCode(9999)}),
	} {
		if !sdkerrors.MutationOutcomeUnknown(err) || sdkerrors.IsRetryable(err) {
			t.Fatalf("%T %+v", err, err)
		}
	}
}

// Auth codes answered unavailable keep their type and reading: a refused API
// key is an *errors.AuthError, any other code an *errors.APIError, and only
// AUTH_TEMPORARILY_UNAVAILABLE is retryable.
func TestAuthCodeAnsweredUnavailableKeepsItsReading(t *testing.T) {
	err := mappedWithDetail(t, connect.CodeUnavailable, &authv1.AuthErrorDetail{Code: authv1.AuthErrorCode_AUTH_SIGNATURE_INVALID})
	var auth *sdkerrors.AuthError
	if !errors.As(err, &auth) {
		t.Fatalf("%T %+v", err, err)
	}
	assertTypedOutcome(t, err, definite, "AUTH_SIGNATURE_INVALID")
	err = mappedWithDetail(t, connect.CodeUnavailable, &authv1.AuthErrorDetail{Code: authv1.AuthErrorCode_AUTH_STEP_UP_PROOF_UNAVAILABLE})
	var api *sdkerrors.APIError
	if !errors.As(err, &api) {
		t.Fatalf("%T %+v", err, err)
	}
	assertTypedOutcome(t, err, definite, "AUTH_STEP_UP_PROOF_UNAVAILABLE")
	assertTypedOutcome(t, mappedWithDetail(t, connect.CodeUnavailable, &authv1.AuthErrorDetail{Code: authv1.AuthErrorCode_AUTH_TEMPORARILY_UNAVAILABLE}), definiteRetryLater, "AUTH_TEMPORARILY_UNAVAILABLE")
}
