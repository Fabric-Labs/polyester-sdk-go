package wire

import (
	"encoding/json"
	"errors"
	"maps"
	"os"
	"testing"

	"connectrpc.com/connect"
	sdkerrors "github.com/Fabric-Labs/polyester-sdk-go/errors"
	aiv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/ai/v1"
	alertsv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/alerts/v1"
	authv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/auth/v1"
	withdrawv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/chain/withdraw/v1"
	claimsv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/claims/v1"
	ledgerrdv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/ledger/read/v1"
	marketdatav1 "github.com/Fabric-Labs/polyester-sdk-go/gen/marketdata/v1"
	"github.com/Fabric-Labs/polyester-sdk-go/gen/marketdata/v1/marketdatav1connect"
	marketoverviewv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/marketoverview/v1"
	notificationsv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/notifications/v1"
	orderv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/orders/v1"
	"github.com/Fabric-Labs/polyester-sdk-go/gen/orders/v1/ordersv1connect"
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

// A ConnectRPC detail answered unavailable: (a) a code whose own contract
// status is unavailable changed nothing and may be retried, with three
// exceptions; (c) the generic codes are unknown outcomes; every other code,
// and every code of a newly decoded service, reads as it did before, with its
// code kept.
func TestTypedUnavailableCodeIsADefiniteDecision(t *testing.T) {
	for _, tc := range []struct {
		name   string
		detail proto.Message
		want   typedOutcome
		code   string
	}{
		// (c) Generic codes with which a service can answer a write it may
		// have applied.
		{"orders/UPSTREAM_ERROR", &orderv1.ErrorDetail{Code: orderv1.ErrorCode_ERROR_CODE_UPSTREAM_ERROR}, outcomeUnknown, "ERROR_CODE_UPSTREAM_ERROR"},
		{"orders/UNAVAILABLE", &orderv1.ErrorDetail{Code: orderv1.ErrorCode_ERROR_CODE_UNAVAILABLE}, outcomeUnknown, "ERROR_CODE_UNAVAILABLE"},
		{"orders/INTERNAL_ERROR", &orderv1.ErrorDetail{Code: orderv1.ErrorCode_ERROR_CODE_INTERNAL_ERROR}, outcomeUnknown, "ERROR_CODE_INTERNAL_ERROR"},
		{"withdraw/SERVICE_UNAVAILABLE", &withdrawv1.ErrorDetail{Code: withdrawv1.ErrorCode_ERROR_CODE_SERVICE_UNAVAILABLE}, outcomeUnknown, "ERROR_CODE_SERVICE_UNAVAILABLE"},
		{"withdraw/INTERNAL_ERROR", &withdrawv1.ErrorDetail{Code: withdrawv1.ErrorCode_ERROR_CODE_INTERNAL_ERROR}, outcomeUnknown, "ERROR_CODE_INTERNAL_ERROR"},
		{"transfer/SERVICE_UNAVAILABLE", &transferv1.ErrorDetail{Code: transferv1.ErrorCode_ERROR_CODE_SERVICE_UNAVAILABLE}, outcomeUnknown, "ERROR_CODE_SERVICE_UNAVAILABLE"},
		{"transfer/INTERNAL_ERROR", &transferv1.ErrorDetail{Code: transferv1.ErrorCode_ERROR_CODE_INTERNAL_ERROR}, outcomeUnknown, "ERROR_CODE_INTERNAL_ERROR"},
		{"claims/INTERNAL_ERROR", &claimsv1.ErrorDetail{Code: claimsv1.ErrorCode_ERROR_CODE_INTERNAL_ERROR}, outcomeUnknown, "ERROR_CODE_INTERNAL_ERROR"},
		{"swap/SERVICE_UNAVAILABLE", &swapv1.ErrorDetail{Code: swapv1.ErrorCode_SERVICE_UNAVAILABLE}, outcomeUnknown, "SERVICE_UNAVAILABLE"},
		{"ai/SERVICE_UNAVAILABLE", &aiv1.ErrorDetail{Code: aiv1.ErrorCode_SERVICE_UNAVAILABLE}, outcomeUnknown, "SERVICE_UNAVAILABLE"},
		{"strategies/SERVICE_UNAVAILABLE", &strategiesv1.ErrorDetail{Code: strategiesv1.ErrorCode_SERVICE_UNAVAILABLE}, outcomeUnknown, "SERVICE_UNAVAILABLE"},
		{"alerts/SERVICE_UNAVAILABLE", &alertsv1.ErrorDetail{Code: alertsv1.ErrorCode_SERVICE_UNAVAILABLE}, outcomeUnknown, "SERVICE_UNAVAILABLE"},

		// (a) The code's own contract status is unavailable.
		{"orders/FEE_SCHEDULE_UNAVAILABLE", &orderv1.ErrorDetail{Code: orderv1.ErrorCode_ERROR_CODE_FEE_SCHEDULE_UNAVAILABLE}, definiteRetryLater, "ERROR_CODE_FEE_SCHEDULE_UNAVAILABLE"},
		{"orders/QUICKSWAP_BROKER_FEE_TERMS_UNAVAILABLE", &orderv1.ErrorDetail{Code: orderv1.ErrorCode_ERROR_CODE_QUICKSWAP_BROKER_FEE_TERMS_UNAVAILABLE}, definiteRetryLater, "ERROR_CODE_QUICKSWAP_BROKER_FEE_TERMS_UNAVAILABLE"},
		{"orders/QUICKSWAP_BROKER_ACCOUNT_UNAVAILABLE", &orderv1.ErrorDetail{Code: orderv1.ErrorCode_ERROR_CODE_QUICKSWAP_BROKER_ACCOUNT_UNAVAILABLE}, definiteRetryLater, "ERROR_CODE_QUICKSWAP_BROKER_ACCOUNT_UNAVAILABLE"},
		{"withdraw/ACCOUNT_SHARD_UNAVAILABLE", &withdrawv1.ErrorDetail{Code: withdrawv1.ErrorCode_ERROR_CODE_ACCOUNT_SHARD_UNAVAILABLE}, definiteRetryLater, "ERROR_CODE_ACCOUNT_SHARD_UNAVAILABLE"},
		{"withdraw/CAPITAL_VIEW_UNAVAILABLE", &withdrawv1.ErrorDetail{Code: withdrawv1.ErrorCode_ERROR_CODE_CAPITAL_VIEW_UNAVAILABLE}, definiteRetryLater, "ERROR_CODE_CAPITAL_VIEW_UNAVAILABLE"},
		{"withdraw/CHAIN_METADATA_UNAVAILABLE", &withdrawv1.ErrorDetail{Code: withdrawv1.ErrorCode_ERROR_CODE_CHAIN_METADATA_UNAVAILABLE}, definiteRetryLater, "ERROR_CODE_CHAIN_METADATA_UNAVAILABLE"},
		{"withdraw/DESTINATION_VALIDATION_UNAVAILABLE", &withdrawv1.ErrorDetail{Code: withdrawv1.ErrorCode_ERROR_CODE_DESTINATION_VALIDATION_UNAVAILABLE}, definiteRetryLater, "ERROR_CODE_DESTINATION_VALIDATION_UNAVAILABLE"},
		{"withdraw/FEE_UNAVAILABLE", &withdrawv1.ErrorDetail{Code: withdrawv1.ErrorCode_ERROR_CODE_FEE_UNAVAILABLE}, definiteRetryLater, "ERROR_CODE_FEE_UNAVAILABLE"},
		{"withdraw/STEP_UP_UNAVAILABLE", &withdrawv1.ErrorDetail{Code: withdrawv1.ErrorCode_ERROR_CODE_STEP_UP_UNAVAILABLE}, definiteRetryLater, "ERROR_CODE_STEP_UP_UNAVAILABLE"},
		{"withdraw/SUPPLY_UNAVAILABLE", &withdrawv1.ErrorDetail{Code: withdrawv1.ErrorCode_ERROR_CODE_SUPPLY_UNAVAILABLE}, definiteRetryLater, "ERROR_CODE_SUPPLY_UNAVAILABLE"},
		{"transfer/ACCOUNT_SHARD_UNAVAILABLE", &transferv1.ErrorDetail{Code: transferv1.ErrorCode_ERROR_CODE_ACCOUNT_SHARD_UNAVAILABLE}, definiteRetryLater, "ERROR_CODE_ACCOUNT_SHARD_UNAVAILABLE"},
		{"transfer/CAPITAL_VIEW_UNAVAILABLE", &transferv1.ErrorDetail{Code: transferv1.ErrorCode_ERROR_CODE_CAPITAL_VIEW_UNAVAILABLE}, definiteRetryLater, "ERROR_CODE_CAPITAL_VIEW_UNAVAILABLE"},
		{"transfer/STEP_UP_UNAVAILABLE", &transferv1.ErrorDetail{Code: transferv1.ErrorCode_ERROR_CODE_STEP_UP_UNAVAILABLE}, definiteRetryLater, "ERROR_CODE_STEP_UP_UNAVAILABLE"},
		{"transfer/BATCH_OUTCOME_UNAVAILABLE", &transferv1.ErrorDetail{Code: transferv1.ErrorCode_ERROR_CODE_BATCH_OUTCOME_UNAVAILABLE}, definiteRetryLater, "ERROR_CODE_BATCH_OUTCOME_UNAVAILABLE"},
		{"ledger/UPSTREAM_ERROR", &ledgerrdv1.ErrorDetail{Code: ledgerrdv1.ErrorCode_ERROR_CODE_UPSTREAM_ERROR}, definiteRetryLater, "ERROR_CODE_UPSTREAM_ERROR"},
		{"ledger/WALLET_RESOLUTION_UNAVAILABLE", &ledgerrdv1.ErrorDetail{Code: ledgerrdv1.ErrorCode_ERROR_CODE_WALLET_RESOLUTION_UNAVAILABLE}, definiteRetryLater, "ERROR_CODE_WALLET_RESOLUTION_UNAVAILABLE"},
		// (d) "Please try again later."
		{"claims/CLAIM_TEMPORARILY_UNAVAILABLE", &claimsv1.ErrorDetail{Code: claimsv1.ErrorCode_ERROR_CODE_CLAIM_TEMPORARILY_UNAVAILABLE}, definiteRetryLater, "ERROR_CODE_CLAIM_TEMPORARILY_UNAVAILABLE"},
		// As before: a refusal answered unavailable that the SDK already
		// read as one.
		{"alerts/PRICE_UNAVAILABLE", &alertsv1.ErrorDetail{Code: alertsv1.ErrorCode_PRICE_UNAVAILABLE}, definiteRetryLater, "PRICE_UNAVAILABLE"},
		{"orders/ACCOUNT_ROUTING_INVALID", &orderv1.ErrorDetail{Code: orderv1.ErrorCode_ERROR_CODE_ACCOUNT_ROUTING_INVALID}, definite, "ERROR_CODE_ACCOUNT_ROUTING_INVALID"},
		{"claims/CLAIM_PAYOUT_UNAVAILABLE", &claimsv1.ErrorDetail{Code: claimsv1.ErrorCode_ERROR_CODE_CLAIM_PAYOUT_UNAVAILABLE}, definite, "ERROR_CODE_CLAIM_PAYOUT_UNAVAILABLE"},

		// As before: a code whose own status is another proves nothing
		// answered unavailable, or is the refusal it was.
		// Claims SERVICE_UNAVAILABLE has no documented status of its own.
		{"claims/SERVICE_UNAVAILABLE", &claimsv1.ErrorDetail{Code: claimsv1.ErrorCode_ERROR_CODE_SERVICE_UNAVAILABLE}, outcomeUnknown, "ERROR_CODE_SERVICE_UNAVAILABLE"},
		{"orders/MIN_QTY", &orderv1.ErrorDetail{Code: orderv1.ErrorCode_ERROR_CODE_MIN_QTY}, outcomeUnknown, "ERROR_CODE_MIN_QTY"},
		{"withdraw/CONFLICT", &withdrawv1.ErrorDetail{Code: withdrawv1.ErrorCode_ERROR_CODE_CONFLICT}, outcomeUnknown, "ERROR_CODE_CONFLICT"},
		{"withdraw/NOT_FOUND", &withdrawv1.ErrorDetail{Code: withdrawv1.ErrorCode_ERROR_CODE_NOT_FOUND}, outcomeUnknown, "ERROR_CODE_NOT_FOUND"},
		{"transfer/NOT_FOUND", &transferv1.ErrorDetail{Code: transferv1.ErrorCode_ERROR_CODE_NOT_FOUND}, outcomeUnknown, "ERROR_CODE_NOT_FOUND"},
		{"alerts/ALERT_NOT_FOUND", &alertsv1.ErrorDetail{Code: alertsv1.ErrorCode_ALERT_NOT_FOUND}, definite, "ALERT_NOT_FOUND"},
		{"orders/ORDER_SEQUENCE_EXHAUSTED", &orderv1.ErrorDetail{Code: orderv1.ErrorCode_ERROR_CODE_ORDER_SEQUENCE_EXHAUSTED}, definite, "ERROR_CODE_ORDER_SEQUENCE_EXHAUSTED"},

		// (e) A newly decoded service's code reads as before, its code kept.
		{"notifications/SERVICE_UNAVAILABLE", &notificationsv1.ErrorDetail{Code: notificationsv1.ErrorCode_SERVICE_UNAVAILABLE}, outcomeUnknown, "SERVICE_UNAVAILABLE"},
		{"swap/QUOTE_UNAVAILABLE", &swapv1.ErrorDetail{Code: swapv1.ErrorCode_QUOTE_UNAVAILABLE}, outcomeUnknown, "QUOTE_UNAVAILABLE"},
		{"quickswap/QUOTE_UNAVAILABLE", &quickswapv1.ErrorDetail{Code: quickswapv1.ErrorCode_QUOTE_UNAVAILABLE}, outcomeUnknown, "QUOTE_UNAVAILABLE"},
		{"quickswap/ADDRESS_UNAVAILABLE", &quickswapv1.ErrorDetail{Code: quickswapv1.ErrorCode_ADDRESS_UNAVAILABLE}, outcomeUnknown, "ADDRESS_UNAVAILABLE"},
		{"marketoverview/UNAVAILABLE", &marketoverviewv1.ErrorDetail{Code: marketoverviewv1.ErrorCode_ERROR_CODE_UNAVAILABLE}, outcomeUnknown, "ERROR_CODE_UNAVAILABLE"},
		{"marketoverview/UPSTREAM_ERROR", &marketoverviewv1.ErrorDetail{Code: marketoverviewv1.ErrorCode_ERROR_CODE_UPSTREAM_ERROR}, outcomeUnknown, "ERROR_CODE_UPSTREAM_ERROR"},

		// A code number this SDK cannot name, answered unavailable: its
		// meaning can't be known, so it stays an unknown outcome, the number
		// kept for diagnosis.
		{"orders/unknown number", &orderv1.ErrorDetail{Code: orderv1.ErrorCode(9999)}, outcomeUnknown, "UNKNOWN_ERROR_CODE(9999)"},
		{"withdraw/unknown number", &withdrawv1.ErrorDetail{Code: withdrawv1.ErrorCode(9999)}, outcomeUnknown, "9999"},
		{"transfer/unknown number", &transferv1.ErrorDetail{Code: transferv1.ErrorCode(9999)}, outcomeUnknown, "9999"},
		{"ledger/unknown number", &ledgerrdv1.ErrorDetail{Code: ledgerrdv1.ErrorCode(9999)}, outcomeUnknown, "9999"},
		{"claims/unknown number", &claimsv1.ErrorDetail{Code: claimsv1.ErrorCode(9999)}, outcomeUnknown, "9999"},
		{"strategies/unknown number", &strategiesv1.ErrorDetail{Code: strategiesv1.ErrorCode(9999)}, outcomeUnknown, "9999"},
		{"ai/unknown number", &aiv1.ErrorDetail{Code: aiv1.ErrorCode(9999)}, outcomeUnknown, "9999"},
		{"alerts/unknown number", &alertsv1.ErrorDetail{Code: alertsv1.ErrorCode(9999)}, outcomeUnknown, "9999"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assertTypedOutcome(t, mappedWithDetail(t, connect.CodeUnavailable, tc.detail), tc.want, tc.code)
		})
	}
}

// Alerts codes answered unavailable keep their error type: an *APIError,
// except SERVICE_UNAVAILABLE and PRICE_UNAVAILABLE (*ServerError) and
// SUBACCOUNT_KEY_REFUSED (*AuthError).
func TestAlertsCodesAnsweredUnavailableKeepTheirType(t *testing.T) {
	for number, name := range alertsv1.ErrorCode_name {
		if number == 0 {
			continue
		}
		err := mappedWithDetail(t, connect.CodeUnavailable, &alertsv1.ErrorDetail{Code: alertsv1.ErrorCode(number)})
		var (
			api    *sdkerrors.APIError
			server *sdkerrors.ServerError
			auth   *sdkerrors.AuthError
		)
		switch name {
		case "SERVICE_UNAVAILABLE", "PRICE_UNAVAILABLE":
			if !errors.As(err, &server) {
				t.Fatalf("%s: %T", name, err)
			}
		case "SUBACCOUNT_KEY_REFUSED":
			if !errors.As(err, &auth) {
				t.Fatalf("%s: %T", name, err)
			}
		default:
			if !errors.As(err, &api) || sdkerrors.IsRetryable(err) || sdkerrors.MutationOutcomeUnknown(err) {
				t.Fatalf("%s: %T %+v", name, err, err)
			}
		}
	}
}

// INTERNAL_ERROR ("the request failed because of an unexpected server
// error") can't say whether a write was applied: an unknown outcome under
// any status, in every service that defines it.
func TestInternalErrorIsAnUnknownOutcomeUnderAnyStatus(t *testing.T) {
	for _, status := range []connect.Code{connect.CodeInternal, connect.CodeUnavailable, connect.CodeUnknown, connect.CodeFailedPrecondition, connect.CodeAborted} {
		for _, detail := range []proto.Message{
			&orderv1.ErrorDetail{Code: orderv1.ErrorCode_ERROR_CODE_INTERNAL_ERROR},
			&withdrawv1.ErrorDetail{Code: withdrawv1.ErrorCode_ERROR_CODE_INTERNAL_ERROR},
			&transferv1.ErrorDetail{Code: transferv1.ErrorCode_ERROR_CODE_INTERNAL_ERROR},
			&claimsv1.ErrorDetail{Code: claimsv1.ErrorCode_ERROR_CODE_INTERNAL_ERROR},
		} {
			err := mappedWithDetail(t, status, detail)
			if !sdkerrors.MutationOutcomeUnknown(err) || sdkerrors.IsRetryable(err) || typedCode(err) != "ERROR_CODE_INTERNAL_ERROR" {
				t.Fatalf("%s %v: %T %+v", status, detail, err, err)
			}
		}
	}
}

// The five order codes read as final keep that reading, under any status:
// the contract marks each not retryable.
func TestFinalOrderCodesStayFinal(t *testing.T) {
	for _, code := range []orderv1.ErrorCode{
		orderv1.ErrorCode_ERROR_CODE_ORDER_SEQUENCE_EXHAUSTED, orderv1.ErrorCode_ERROR_CODE_TRIGGER_FIRE_LIMIT_REACHED,
		orderv1.ErrorCode_ERROR_CODE_QUICKSWAP_CAPACITY_REACHED, orderv1.ErrorCode_ERROR_CODE_ACCOUNT_RESERVATION_LIMIT_REACHED,
		orderv1.ErrorCode_ERROR_CODE_TRIGGER_LIMIT_EXCEEDED,
	} {
		for _, status := range []connect.Code{connect.CodeResourceExhausted, connect.CodeUnavailable, connect.CodeInternal} {
			assertTypedOutcome(t, mappedWithDetail(t, status, &orderv1.ErrorDetail{Code: code}), definite, code.String())
		}
	}
}

// The codes read as answered with their own unavailable status are the
// contract's: every code its table gives HTTP 503 and ConnectRPC
// unavailable.
func TestUnavailableStatusCodesAreTheContracts(t *testing.T) {
	raw, err := os.ReadFile("../transport/testdata/rest_error_codes.json")
	if err != nil {
		t.Fatal(err)
	}
	var table struct {
		Codes []struct {
			Code    string `json:"code"`
			Status  int    `json:"status"`
			Connect string `json:"connect"`
		} `json:"codes"`
	}
	if err := json.Unmarshal(raw, &table); err != nil {
		t.Fatal(err)
	}
	want := map[string]bool{}
	for _, entry := range table.Codes {
		if entry.Connect == "unavailable" {
			if entry.Status != 503 {
				t.Fatalf("%s: unavailable at HTTP %d", entry.Code, entry.Status)
			}
			want[entry.Code] = true
		}
	}
	// CELL_BOOK_FULL, CELL_BACKLOGGED, SHARD_BACKLOGGED, INDEX_PRICE_STALE
	// and LENDING_POOL_UNAVAILABLE are newer than the table. The last two
	// are answered unavailable and, as their contract says "Retry shortly"
	// under no particular status, are also retryable refusals under any
	// other status (retryableRefusalCodes).
	want["CELL_BOOK_FULL"] = true
	want["CELL_BACKLOGGED"] = true
	want["SHARD_BACKLOGGED"] = true
	want["INDEX_PRICE_STALE"] = true
	want["LENDING_POOL_UNAVAILABLE"] = true
	if !maps.Equal(want, unavailableStatusCodes) {
		t.Fatalf("unavailableStatusCodes = %v, want %v", unavailableStatusCodes, want)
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

// The price alert service can answer SERVICE_UNAVAILABLE after its write
// committed, so it is an unknown outcome under every status, its own
// unavailable included. PRICE_UNAVAILABLE, decided before any write, stays a
// refusal to retry.
func TestAlertsServiceUnavailableIsAnUnknownOutcomeUnderEveryStatus(t *testing.T) {
	detail := &alertsv1.ErrorDetail{Code: alertsv1.ErrorCode_SERVICE_UNAVAILABLE}
	for _, status := range everyConnectCode() {
		assertTypedOutcome(t, mappedWithDetail(t, status, detail), outcomeUnknown, "SERVICE_UNAVAILABLE")
	}
	price := &alertsv1.ErrorDetail{Code: alertsv1.ErrorCode_PRICE_UNAVAILABLE}
	assertTypedOutcome(t, mappedWithDetail(t, connect.CodeUnavailable, price), definiteRetryLater, "PRICE_UNAVAILABLE")
}

// Over ConnectRPC the price band read names its code in the message, and the
// newer servers in a detail field this SDK does not decode too: the same
// refusal to retry as over REST, with its code. Another message, the same name
// under another ConnectRPC code, and the same answer to any other call, or to
// one not known, are unknown outcomes.
func TestPriceBandConnectUnavailableIsARefusalToRetry(t *testing.T) {
	answerTo := func(procedure string, err error) error {
		return MapConnectError(&AnswerError{Err: err, Status: 503, Procedure: procedure})
	}
	const priceBand = marketdatav1connect.MarketDataServiceGetPriceBandProcedure
	for code, number := range map[string]byte{"PRICE_BAND_STALE": 6, "PRICE_BAND_UNKNOWN": 7} {
		plain := connect.NewError(connect.CodeUnavailable, errors.New(code))
		coded := connect.NewError(connect.CodeUnavailable, errors.New(code))
		detail := &marketdatav1.ErrorDetail{}
		if err := proto.Unmarshal([]byte{2 << 3, number}, detail); err != nil {
			t.Fatal(err)
		}
		encoded, err := connect.NewErrorDetail(detail)
		if err != nil {
			t.Fatal(err)
		}
		coded.AddDetail(encoded)
		for _, answer := range []error{plain, coded} {
			mapped := answerTo(priceBand, answer)
			assertTypedOutcome(t, mapped, definiteRetryLater, code)
			var server *sdkerrors.ServerError
			if !errors.As(mapped, &server) || server.Error() != code {
				t.Fatalf("%s: %T %+v, want a *errors.ServerError with it as the message", code, mapped, mapped)
			}
		}
		for _, procedure := range []string{
			"", marketdatav1connect.MarketDataServiceGetTradesProcedure, ordersv1connect.OrdersServiceCreateOrderProcedure,
		} {
			assertTypedOutcome(t, answerTo(procedure, plain), outcomeUnknown, "")
		}
		assertTypedOutcome(t, MapConnectError(plain), outcomeUnknown, "")
		assertTypedOutcome(t, answerTo(priceBand, connect.NewError(connect.CodeInternal, errors.New(code))), outcomeUnknown, "")
	}
	assertTypedOutcome(t, answerTo(priceBand, connect.NewError(connect.CodeUnavailable, errors.New("UNAVAILABLE"))), outcomeUnknown, "")
}

// The price band read's codes in a REST problem, whose contract status is 503
// ("Retry after a second."), are a refusal that changed nothing, to retry.
func TestPriceBandRESTUnavailableIsARefusalToRetry(t *testing.T) {
	for _, code := range []string{"PRICE_BAND_STALE", "PRICE_BAND_UNKNOWN"} {
		for _, path := range []string{
			"/marketdata.v1.MarketDataService/GetTrades", "/v1/spot/markets/BTC-USDT/trades",
			"/orders.v1.OrdersService/CreateOrder", "",
		} {
			if _, recognised := RESTCodeService(path, code); recognised {
				t.Errorf("%s is recognised from %q, want only from the price band read", code, path)
			}
		}
		pkg, recognised := RESTCodeService("/marketdata.v1.MarketDataService/GetPriceBand", code)
		if !recognised || ClassifyCode(pkg, code, connect.CodeUnavailable) != CodeRetryLater {
			t.Fatalf("%s: pkg %q recognised %v", code, pkg, recognised)
		}
	}
}
