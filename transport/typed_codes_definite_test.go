package transport

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"connectrpc.com/connect"
	sdkerrors "github.com/Fabric-Labs/polyester-sdk-go/errors"
	"github.com/Fabric-Labs/polyester-sdk-go/internal/hardening"
	"google.golang.org/protobuf/types/known/emptypb"
)

// callProcedureAgainst calls procedure against a server that answers status
// with body, and returns the mapped error.
func callProcedureAgainst(t *testing.T, procedure string, status int, body string) error {
	t.Helper()
	srv := hardening.NewTestServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/problem+json")
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)
	cfg := DefaultConfig()
	cfg.APIURL = srv.URL
	factory := NewFactory(cfg, nil, nil)
	client := connect.NewClient[emptypb.Empty, emptypb.Empty](factory.HTTP, srv.URL+procedure, factory.ConnectOptions(false)...)
	_, err := client.CallUnary(context.Background(), connect.NewRequest(&emptypb.Empty{}))
	if err == nil {
		t.Fatal("expected an error")
	}
	return MapError(err)
}

func problemAt(t *testing.T, procedure string, status int, code string) error {
	t.Helper()
	return callProcedureAgainst(t, procedure, status, fmt.Sprintf(`{"status":%d,"code":%q,"detail":"refused"}`, status, code))
}

type restOutcome int

const (
	restDefinite restOutcome = iota
	restRetryLater
	restUnknown
)

func (o restOutcome) String() string {
	return [...]string{"definite", "definite and retryable", "outcome unknown"}[o]
}

func classifiedAs(t *testing.T, err error) restOutcome {
	t.Helper()
	unknown, retryable := sdkerrors.MutationOutcomeUnknown(err), sdkerrors.IsRetryable(err)
	switch {
	case unknown && !retryable:
		return restUnknown
	case !unknown && retryable:
		return restRetryLater
	case !unknown && !retryable:
		return restDefinite
	}
	t.Fatalf("%T %+v is both unknown and retryable", err, err)
	return 0
}

const (
	ordersWrite      = "/orders.v1.OrdersService/CreateOrder"
	ordersRead       = "/orders.v1.OrdersReadService/GetOrder"
	triggersWrite    = "/triggers.v1.TriggersService/ModifyTrigger"
	triggersRead     = "/triggers.v1.TriggersService/GetTrigger"
	withdrawWrite    = "/chain.withdraw.v1.WithdrawService/CreateTradingWithdraw"
	withdrawRead     = "/chain.withdraw.v1.WithdrawService/GetWalletBalances"
	transferWrite    = "/transfer.v1.InternalTransferService/CreateInternalTransfer"
	transferRead     = "/transfer.v1.InternalTransferService/GetInternalTransfer"
	swapWrite        = "/swap.v1.SwapService/CancelSwap"
	aiWrite          = "/ai.v1.AssistantService/SendMessage"
	strategiesWrite  = "/strategies.v1.StrategiesService/CreateStrategy"
	alertsWrite      = "/alerts.v1.PriceAlertService/CreateAlert"
	notificationsRPC = "/notifications.v1.NotificationService/MarkNotificationsRead"
	claimsWrite      = "/claims.v1.ClaimsService/ClaimDailyReward"
	ledgerRead       = "/ledger.read.v1.LedgerReadService/GetBalances"
	overviewRead     = "/marketoverview.v1.MarketOverviewService/ListMarketOverview"
	quickSwapWrite   = "/swap.quickswap.v1.QuickSwapService/CreateQuickSwap"
)

// A REST 503 problem classifies as the ConnectRPC detail of the same service
// does: the service is resolved from the request path, so a name several
// services use (SERVICE_UNAVAILABLE, UPSTREAM_ERROR, UNAVAILABLE) reads as
// the called service's own code.
func TestREST503TypedCodeClassifiesAsItsServicesDetail(t *testing.T) {
	for _, tc := range []struct {
		procedure, code string
		want            restOutcome
	}{
		// The generic codes still unknown on a write, on any call.
		{ordersWrite, "UNAVAILABLE", restUnknown},
		{ordersRead, "UNAVAILABLE", restUnknown},
		{ordersWrite, "UPSTREAM_ERROR", restUnknown},
		{ordersRead, "UPSTREAM_ERROR", restUnknown},
		{triggersWrite, "UNAVAILABLE", restUnknown},
		{triggersRead, "UPSTREAM_ERROR", restUnknown},
		{withdrawWrite, "SERVICE_UNAVAILABLE", restUnknown},
		{withdrawRead, "SERVICE_UNAVAILABLE", restUnknown},
		{transferWrite, "SERVICE_UNAVAILABLE", restUnknown},
		{transferRead, "SERVICE_UNAVAILABLE", restUnknown},
		{swapWrite, "SERVICE_UNAVAILABLE", restUnknown},
		{aiWrite, "SERVICE_UNAVAILABLE", restUnknown},
		{strategiesWrite, "SERVICE_UNAVAILABLE", restUnknown},

		// The same names in other services: definite and retryable.
		{alertsWrite, "SERVICE_UNAVAILABLE", restRetryLater},
		{notificationsRPC, "SERVICE_UNAVAILABLE", restRetryLater},
		{claimsWrite, "SERVICE_UNAVAILABLE", restRetryLater},
		{ledgerRead, "UPSTREAM_ERROR", restRetryLater},
		{overviewRead, "UPSTREAM_ERROR", restRetryLater},
		{overviewRead, "UNAVAILABLE", restRetryLater},

		// A generic status echo on a service with no UNAVAILABLE code of
		// its own names no code: unknown.
		{alertsWrite, "UNAVAILABLE", restUnknown},
		{ledgerRead, "UNAVAILABLE", restUnknown},

		// Any other typed code answered 503: definite and retryable.
		{ordersWrite, "FEE_SCHEDULE_UNAVAILABLE", restRetryLater},
		{ordersWrite, "QUICKSWAP_BROKER_FEE_TERMS_UNAVAILABLE", restRetryLater},
		{ordersWrite, "QUICKSWAP_BROKER_ACCOUNT_UNAVAILABLE", restRetryLater},
		{withdrawWrite, "ACCOUNT_SHARD_UNAVAILABLE", restRetryLater},
		{withdrawWrite, "CAPITAL_VIEW_UNAVAILABLE", restRetryLater},
		{withdrawWrite, "CHAIN_METADATA_UNAVAILABLE", restRetryLater},
		{withdrawWrite, "DESTINATION_VALIDATION_UNAVAILABLE", restRetryLater},
		{withdrawWrite, "FEE_UNAVAILABLE", restRetryLater},
		{withdrawWrite, "STEP_UP_UNAVAILABLE", restRetryLater},
		{withdrawWrite, "SUPPLY_UNAVAILABLE", restRetryLater},
		{transferWrite, "ACCOUNT_SHARD_UNAVAILABLE", restRetryLater},
		{transferWrite, "CAPITAL_VIEW_UNAVAILABLE", restRetryLater},
		{transferWrite, "STEP_UP_UNAVAILABLE", restRetryLater},
		{ledgerRead, "WALLET_RESOLUTION_UNAVAILABLE", restRetryLater},
		{claimsWrite, "CLAIM_TEMPORARILY_UNAVAILABLE", restRetryLater},

		// A code no service names may be a newer outcome-unknown code: at
		// a 5xx its meaning can't be known, so it stays unknown.
		{ledgerRead, "A_CODE_PUBLISHED_LATER", restUnknown},
		{withdrawWrite, "A_WITHDRAW_CODE_PUBLISHED_LATER", restUnknown},
		{transferWrite, "A_TRANSFER_CODE_PUBLISHED_LATER", restUnknown},

		// Definite and not retried: the request was applied, or retrying
		// does not help.
		{quickSwapWrite, "ADDRESS_UNAVAILABLE", restDefinite},
		{claimsWrite, "CLAIM_PAYOUT_UNAVAILABLE", restDefinite},
		{ordersWrite, "ACCOUNT_ROUTING_INVALID", restDefinite},
	} {
		t.Run(tc.procedure+"/"+tc.code, func(t *testing.T) {
			err := problemAt(t, tc.procedure, http.StatusServiceUnavailable, tc.code)
			if got := classifiedAs(t, err); got != tc.want {
				t.Fatalf("%T %+v classifies %s, want %s", err, err, got, tc.want)
			}
			if code := errorCode(err); !strings.HasSuffix(code, tc.code) {
				t.Fatalf("%T %+v carries code %q, want %s", err, err, code, tc.code)
			}
			if sdkerrors.AnswerStatus(err) != http.StatusServiceUnavailable {
				t.Fatalf("status %d", sdkerrors.AnswerStatus(err))
			}
		})
	}
}

// A REST problem at a 4xx other than 401 and 403 whose code has the
// contract's form is the server's decision, even when this SDK version does
// not know the code yet: an *errors.APIError carrying the code as sent.
func TestREST4xxUnrecognisedContractCodeIsADefiniteRefusal(t *testing.T) {
	for _, tc := range []struct {
		procedure, code string
		status          int
	}{
		{triggersWrite, "TRIGGER_WRITE_VERSION_MISMATCH", http.StatusConflict},
		{strategiesWrite, "BOT_PAUSE_ID_MISMATCH", http.StatusConflict},
		{quickSwapWrite, "ADDRESS_CONFLICT", http.StatusConflict},
		{ordersWrite, "A_REFUSAL_PUBLISHED_LATER", http.StatusBadRequest},
		{ordersWrite, "A_REFUSAL_PUBLISHED_LATER", http.StatusUnprocessableEntity},
		{ordersWrite, "A_REFUSAL_PUBLISHED_LATER", http.StatusPreconditionFailed},
	} {
		t.Run(fmt.Sprintf("%d/%s", tc.status, tc.code), func(t *testing.T) {
			err := problemAt(t, tc.procedure, tc.status, tc.code)
			var api *sdkerrors.APIError
			if !errors.As(err, &api) || api.Code != tc.code || api.Status != tc.status {
				t.Fatalf("%T %+v", err, err)
			}
			if got := classifiedAs(t, err); got != restDefinite {
				t.Fatalf("%T %+v classifies %s", err, err, got)
			}
		})
	}
}

// A body whose code is not in the contract's form names no code: a gateway's
// problem, still unknown.
func TestREST4xxWithoutAContractCodeStaysUnknown(t *testing.T) {
	for _, code := range []string{"Conflict", "upstream-conflict", ""} {
		err := problemAt(t, ordersWrite, http.StatusConflict, code)
		if got := classifiedAs(t, err); got != restUnknown {
			t.Fatalf("%q: %T %+v classifies %s", code, err, err, got)
		}
	}
}

// Claims CONFLICT ("Retry the request.") is a decision to retry; the same
// name from internal transfers is not.
func TestRESTClaimsConflictIsRetryable(t *testing.T) {
	if got := classifiedAs(t, problemAt(t, claimsWrite, http.StatusConflict, "CONFLICT")); got != restRetryLater {
		t.Fatalf("claims CONFLICT classifies %s", got)
	}
	if got := classifiedAs(t, problemAt(t, transferWrite, http.StatusConflict, "CONFLICT")); got != restDefinite {
		t.Fatalf("transfer CONFLICT classifies %s", got)
	}
}

// A 504 is an unknown outcome whatever code it carries.
func TestREST504TypedCodeStaysUnknown(t *testing.T) {
	for _, code := range []string{"ACCOUNT_SHARD_UNAVAILABLE", "CLAIM_TEMPORARILY_UNAVAILABLE", "TRIGGER_WRITE_VERSION_MISMATCH"} {
		if got := classifiedAs(t, problemAt(t, withdrawWrite, http.StatusGatewayTimeout, code)); got != restUnknown {
			t.Fatalf("504 %s classifies %s", code, got)
		}
	}
}

// A problem code that only echoes a transient status, from a service with no
// such code of its own, names no code: an unknown outcome.
func TestRESTStatusEchoCodeStaysUnknown(t *testing.T) {
	for _, tc := range []struct {
		procedure, code string
		status          int
	}{
		{ledgerRead, "DEADLINE_EXCEEDED", http.StatusServiceUnavailable},
		{claimsWrite, "UNAVAILABLE", http.StatusServiceUnavailable},
		{transferWrite, "ABORTED", http.StatusConflict},
		{strategiesWrite, "ABORTED", http.StatusConflict},
	} {
		if got := classifiedAs(t, problemAt(t, tc.procedure, tc.status, tc.code)); got != restUnknown {
			t.Fatalf("%d %s at %s classifies %s", tc.status, tc.code, tc.procedure, got)
		}
	}
}

// Auth codes answered unavailable keep their reading: only
// AUTH_TEMPORARILY_UNAVAILABLE is a retryable refusal, and a REST 503 naming
// any other proves no refusal.
func TestAuthCodeAnswered503KeepsItsReading(t *testing.T) {
	const me = "/auth.v1.AuthService/Me"
	if got := classifiedAs(t, problemAt(t, me, http.StatusServiceUnavailable, "AUTH_TEMPORARILY_UNAVAILABLE")); got != restRetryLater {
		t.Fatalf("AUTH_TEMPORARILY_UNAVAILABLE classifies %s", got)
	}
	for _, code := range []string{"STEP_UP_PROOF_UNAVAILABLE", "SIGNATURE_INVALID"} {
		if got := classifiedAs(t, problemAt(t, me, http.StatusServiceUnavailable, code)); got != restUnknown {
			t.Fatalf("%s classifies %s", code, got)
		}
	}
}
