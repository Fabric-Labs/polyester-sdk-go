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
func callProcedureAgainst(t *testing.T, procedure string, status int, contentType, body string, headers ...map[string]string) error {
	t.Helper()
	srv := hardening.NewTestServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", contentType)
		for _, values := range headers {
			for k, v := range values {
				w.Header().Set(k, v)
			}
		}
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
	return callProcedureAgainst(t, procedure, status, "application/problem+json", fmt.Sprintf(`{"status":%d,"code":%q,"detail":"refused"}`, status, code))
}

// callOrdersAgainst calls Orders.CreateOrder, whose service defines the
// orders codes, against a server that answers status with body.
func callOrdersAgainst(t *testing.T, status int, contentType, body string, headers ...map[string]string) error {
	t.Helper()
	return callProcedureAgainst(t, ordersWrite, status, contentType, body, headers...)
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
	feesRead         = "/fees.v1.FeeService/GetSpotFeeRates"
)

// A REST 503 problem classifies as the ConnectRPC detail of the same service
// does. The service is the one the request path names: a code it does not
// define is unrecognised, never read as another service's code, and at a
// 5xx an unrecognised code is an unknown outcome.
func TestREST503TypedCodeClassifiesAsItsServicesDetail(t *testing.T) {
	for _, tc := range []struct {
		procedure, code string
		want            restOutcome
	}{
		// (c) The generic codes, on any call.
		{ordersWrite, "UNAVAILABLE", restUnknown},
		{ordersRead, "UNAVAILABLE", restUnknown},
		{ordersWrite, "UPSTREAM_ERROR", restUnknown},
		{ordersRead, "UPSTREAM_ERROR", restUnknown},
		{ordersWrite, "INTERNAL_ERROR", restUnknown},
		{triggersWrite, "UNAVAILABLE", restUnknown},
		{triggersRead, "UPSTREAM_ERROR", restUnknown},
		{withdrawWrite, "SERVICE_UNAVAILABLE", restUnknown},
		{withdrawRead, "SERVICE_UNAVAILABLE", restUnknown},
		{withdrawWrite, "INTERNAL_ERROR", restUnknown},
		{transferWrite, "SERVICE_UNAVAILABLE", restUnknown},
		{transferRead, "SERVICE_UNAVAILABLE", restUnknown},
		{transferWrite, "INTERNAL_ERROR", restUnknown},
		{claimsWrite, "INTERNAL_ERROR", restUnknown},
		{swapWrite, "SERVICE_UNAVAILABLE", restUnknown},
		{aiWrite, "SERVICE_UNAVAILABLE", restUnknown},
		{strategiesWrite, "SERVICE_UNAVAILABLE", restUnknown},
		{alertsWrite, "SERVICE_UNAVAILABLE", restUnknown},

		// (a) A code whose own contract status is 503, from a service that
		// defines it: definite and retryable.
		{ordersWrite, "FEE_SCHEDULE_UNAVAILABLE", restRetryLater},
		{triggersWrite, "TRIGGER_CONTROLS_BUSY", restRetryLater},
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
		{ledgerRead, "UPSTREAM_ERROR", restRetryLater},
		{ledgerRead, "WALLET_RESOLUTION_UNAVAILABLE", restRetryLater},
		// (d) "Please try again later."
		{claimsWrite, "CLAIM_TEMPORARILY_UNAVAILABLE", restRetryLater},

		// As before: definite and not retried.
		{claimsWrite, "CLAIM_PAYOUT_UNAVAILABLE", restDefinite},
		{ordersWrite, "ACCOUNT_ROUTING_INVALID", restDefinite},

		// As before: no documented 503 status of their own, or a service
		// whose codes read as before.
		{claimsWrite, "SERVICE_UNAVAILABLE", restUnknown},
		{notificationsRPC, "SERVICE_UNAVAILABLE", restUnknown},
		{overviewRead, "UPSTREAM_ERROR", restUnknown},
		{overviewRead, "UNAVAILABLE", restUnknown},
		{quickSwapWrite, "ADDRESS_UNAVAILABLE", restUnknown},
		{quickSwapWrite, "QUOTE_UNAVAILABLE", restUnknown},

		// A code the called service does not define is unrecognised.
		{ordersWrite, "CONFLICT", restUnknown},
		{triggersWrite, "CONFLICT", restUnknown},
		{ordersWrite, "ACCOUNT_SHARD_UNAVAILABLE", restUnknown},
		{ordersWrite, "SERVICE_UNAVAILABLE", restUnknown},
		{withdrawWrite, "QUOTE_UNAVAILABLE", restUnknown},
		{withdrawWrite, "ADDRESS_UNAVAILABLE", restUnknown},
		{transferWrite, "QUOTE_UNAVAILABLE", restUnknown},
		{transferWrite, "ADDRESS_UNAVAILABLE", restUnknown},
		{transferWrite, "FEE_SCHEDULE_UNAVAILABLE", restUnknown},
		{alertsWrite, "UNAVAILABLE", restUnknown},
		{ledgerRead, "UNAVAILABLE", restUnknown},
		{feesRead, "SERVICE_UNAVAILABLE", restUnknown},
		{feesRead, "FEE_SCHEDULE_UNAVAILABLE", restUnknown},
		// A code no service names: its meaning can't be known.
		{ledgerRead, "A_CODE_NO_SERVICE_DEFINES", restUnknown},
		{withdrawWrite, "A_WITHDRAW_CODE_NOT_DEFINED", restUnknown},
		{transferWrite, "A_TRANSFER_CODE_NOT_DEFINED", restUnknown},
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

// At other server failures, a code the called service does not define,
// or any code of a path naming no service with typed codes, is an unknown
// outcome at a 5xx, and INTERNAL_ERROR is one in every service that defines
// it.
func TestREST5xxUnrecognisedCodeIsUnknown(t *testing.T) {
	for _, tc := range []struct {
		procedure, code string
		status          int
	}{
		{ordersWrite, "CONFLICT", http.StatusInternalServerError},
		{withdrawWrite, "QUOTE_UNAVAILABLE", http.StatusInternalServerError},
		{transferWrite, "ORDER_SEQUENCE_EXHAUSTED", http.StatusInternalServerError},
		{feesRead, "INTERNAL_ERROR", http.StatusInternalServerError},
		{ordersWrite, "INTERNAL_ERROR", http.StatusInternalServerError},
		{withdrawWrite, "INTERNAL_ERROR", http.StatusInternalServerError},
	} {
		if got := classifiedAs(t, problemAt(t, tc.procedure, tc.status, tc.code)); got != restUnknown {
			t.Fatalf("%d %s at %s classifies %s", tc.status, tc.code, tc.procedure, got)
		}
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
		{triggersWrite, "UNDEFINED_EXAMPLE_CODE", http.StatusConflict},
		{strategiesWrite, "UNDEFINED_EXAMPLE_CODE", http.StatusConflict},
		{quickSwapWrite, "ADDRESS_CONFLICT", http.StatusConflict},
		{ordersWrite, "A_REFUSAL_NOT_DEFINED", http.StatusBadRequest},
		{ordersWrite, "A_REFUSAL_NOT_DEFINED", http.StatusUnprocessableEntity},
		{ordersWrite, "A_REFUSAL_NOT_DEFINED", http.StatusPreconditionFailed},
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
	for _, code := range []string{"ACCOUNT_SHARD_UNAVAILABLE", "CLAIM_TEMPORARILY_UNAVAILABLE", "UNDEFINED_EXAMPLE_CODE"} {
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

// A code IsRetryable reads as retryable is retryable only from a service that
// defines it: ACCOUNT_REPAIRING and REQUEST_DEADLINE_EXCEEDED from orders and
// triggers, DUST_BUSY from internal transfers. From any other service it is
// unrecognised: definite and not retryable at a 4xx, unknown at a 5xx.
func TestRESTRetryableCodeOnlyFromItsOwnService(t *testing.T) {
	const dustWrite = "/transfer.v1.DustConversionService/CreateDustConversion"
	for _, tc := range []struct {
		procedure, code string
		status          int
		want            restOutcome
	}{
		{ordersWrite, "ACCOUNT_REPAIRING", http.StatusBadRequest, restRetryLater},
		{triggersWrite, "REQUEST_DEADLINE_EXCEEDED", http.StatusBadRequest, restRetryLater},
		{dustWrite, "DUST_BUSY", http.StatusTooManyRequests, restRetryLater},
		{withdrawWrite, "ACCOUNT_REPAIRING", http.StatusBadRequest, restDefinite},
		{transferWrite, "ACCOUNT_REPAIRING", http.StatusBadRequest, restDefinite},
		{withdrawWrite, "REQUEST_DEADLINE_EXCEEDED", http.StatusBadRequest, restDefinite},
		{ordersWrite, "DUST_BUSY", http.StatusTooManyRequests, restDefinite},
		{withdrawWrite, "ACCOUNT_REPAIRING", http.StatusServiceUnavailable, restUnknown},
	} {
		if got := classifiedAs(t, problemAt(t, tc.procedure, tc.status, tc.code)); got != tc.want {
			t.Fatalf("%d %s at %s classifies %s, want %s", tc.status, tc.code, tc.procedure, got, tc.want)
		}
	}
}

// The price band read's REST route answers PRICE_BAND_STALE and
// PRICE_BAND_UNKNOWN at 503 ("Retry after a second."): through the REST
// transport, as over its ConnectRPC procedure, a refusal that changed
// nothing, to retry.
func TestPriceBandRESTRouteUnavailableIsARefusalToRetry(t *testing.T) {
	for _, code := range []string{"PRICE_BAND_STALE", "PRICE_BAND_UNKNOWN"} {
		srv := hardening.NewTestServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method != http.MethodGet || r.URL.Path != "/v1/spot/markets/BTC-USDT/price-band" {
				t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
			}
			w.Header().Set("Content-Type", "application/problem+json")
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = fmt.Fprintf(w, `{"status":503,"code":%q,"detail":"retry after a second"}`, code)
		}))
		cfg := DefaultConfig()
		cfg.APIURL = srv.URL
		factory := NewFactory(cfg, nil, nil)
		resp, err := factory.HTTP.Get(srv.URL + "/v1/spot/markets/BTC-USDT/price-band")
		if resp != nil {
			_ = resp.Body.Close()
		}
		srv.Close()
		mapped := MapError(err)
		if mapped == nil || !sdkerrors.IsRetryable(mapped) || sdkerrors.MutationOutcomeUnknown(mapped) {
			t.Fatalf("%s: %T %+v", code, mapped, mapped)
		}
	}
}

// The refusals only an order that may borrow meets read over REST as over
// ConnectRPC (TestMarginCodesAreRefusalsThatChangedNothing in wire): nothing
// was placed, and only a lack of borrow capacity may pass later.
func TestBorrowRefusalsOverREST(t *testing.T) {
	for _, tc := range []struct {
		code   string
		status int
		want   restOutcome
	}{
		{"ROLE_MARGIN_TRADE_DENY", http.StatusForbidden, restDefinite},
		{"API_KEY_MARGIN_TRADE_DENY", http.StatusForbidden, restDefinite},
		{"POLICY_MARGIN_TRADE_DENY", http.StatusForbidden, restDefinite},
		{"ASSET_NOT_BORROWABLE", http.StatusBadRequest, restDefinite},
		{"BORROW_CAPACITY_UNAVAILABLE", http.StatusBadRequest, restRetryLater},
		{"ACCOUNT_MARGIN_NOT_ENABLED", http.StatusBadRequest, restDefinite},
		{"ACCOUNT_DEBT_LIMIT_REACHED", http.StatusBadRequest, restDefinite},
		{"CREDIT_ORDER_NOT_MODIFIABLE", http.StatusBadRequest, restDefinite},
	} {
		if got := classifiedAs(t, problemAt(t, ordersWrite, tc.status, tc.code)); got != tc.want {
			t.Errorf("%s at %d classifies %s, want %s", tc.code, tc.status, got, tc.want)
		}
	}
}
