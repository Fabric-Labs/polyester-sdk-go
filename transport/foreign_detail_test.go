package transport

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"testing"

	"buf.build/gen/go/bufbuild/protovalidate/protocolbuffers/go/buf/validate"
	"connectrpc.com/connect"
	sdkerrors "github.com/Fabric-Labs/polyester-sdk-go/errors"
	alertsv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/alerts/v1"
	authv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/auth/v1"
	lifecyclev1 "github.com/Fabric-Labs/polyester-sdk-go/gen/chain/lifecycle/v1"
	withdrawv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/chain/withdraw/v1"
	claimsv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/claims/v1"
	integratorsv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/integrators/v1"
	ledgerrdv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/ledger/read/v1"
	lendingv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/lending/v1"
	marketdatav1 "github.com/Fabric-Labs/polyester-sdk-go/gen/marketdata/v1"
	orderbookv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/orderbook/v1"
	orderv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/orders/v1"
	ratelimitv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/polyester/ratelimit/v1"
	swapv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/swap/v1"
	transferv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/transfer/v1"
	"github.com/Fabric-Labs/polyester-sdk-go/internal/ordercode"
	"google.golang.org/protobuf/proto"
)

// A typed detail is its own service's refusal. As the answer to a call of that
// service a retryable code may be retried; as the answer to any other call,
// a write above all, it proves nothing: the outcome is unknown, the error is
// not retryable and keeps the code.
func TestARetryableDetailCountsOnlyFromTheCalledService(t *testing.T) {
	const alertsCreate = "/alerts.v1.PriceAlertService/CreateAlert"
	delay := uint64(1500)
	calls := []string{
		ordersWrite, "/orders.v1.OrdersService/CancelOrder", "/orders.v1.OrdersService/BatchCreateOrders",
		triggersWrite, withdrawWrite, transferWrite, "/transfer.v1.DustConversionService/CreateDustConversion",
		strategiesWrite, claimsWrite, alertsCreate, "/fees.v1.FeeService/GetSpotFeeRates",
	}
	for name, tc := range map[string]struct {
		own     []string // calls of the detail's own service
		connect string
		status  int
		detail  proto.Message
		code    string
	}{
		"ledger UPSTREAM_ERROR":                {[]string{ledgerRead}, "unavailable", 503, &ledgerrdv1.ErrorDetail{Code: ledgerrdv1.ErrorCode_ERROR_CODE_UPSTREAM_ERROR}, "ERROR_CODE_UPSTREAM_ERROR"},
		"orders PAIR_BACKLOGGED":               {[]string{ordersWrite, triggersWrite}, "unavailable", 503, &orderv1.ErrorDetail{Code: orderv1.ErrorCode_ERROR_CODE_PAIR_BACKLOGGED}, "ERROR_CODE_PAIR_BACKLOGGED"},
		"orders ACCOUNT_REPAIRING":             {[]string{ordersWrite, triggersWrite}, "failed_precondition", 400, &orderv1.ErrorDetail{Code: orderv1.ErrorCode_ERROR_CODE_ACCOUNT_REPAIRING}, "ERROR_CODE_ACCOUNT_REPAIRING"},
		"orders PRICE_LEVELS_EXHAUSTED":        {[]string{ordersWrite, triggersWrite}, "resource_exhausted", 429, &orderv1.ErrorDetail{Code: orderv1.ErrorCode_ERROR_CODE_PRICE_LEVELS_EXHAUSTED}, "ERROR_CODE_PRICE_LEVELS_EXHAUSTED"},
		"orders rate-limit hint":               {[]string{ordersWrite, triggersWrite}, "resource_exhausted", 429, &orderv1.ErrorDetail{Code: orderv1.ErrorCode_ERROR_CODE_RATE_LIMIT_EXCEEDED, RateLimit: &ratelimitv1.RateLimitDetail{RetryAfterMs: &delay}}, "ERROR_CODE_RATE_LIMIT_EXCEEDED"},
		"withdraw RATE_LIMIT_EXCEEDED":         {[]string{withdrawWrite}, "resource_exhausted", 429, &withdrawv1.ErrorDetail{Code: withdrawv1.ErrorCode_ERROR_CODE_RATE_LIMIT_EXCEEDED}, "ERROR_CODE_RATE_LIMIT_EXCEEDED"},
		"withdraw REQUEST_DEADLINE_EXCEEDED":   {[]string{withdrawWrite}, "deadline_exceeded", 504, &withdrawv1.ErrorDetail{Code: withdrawv1.ErrorCode_ERROR_CODE_REQUEST_DEADLINE_EXCEEDED}, "ERROR_CODE_REQUEST_DEADLINE_EXCEEDED"},
		"transfer REQUEST_DEADLINE_EXCEEDED":   {[]string{transferWrite}, "deadline_exceeded", 504, &transferv1.ErrorDetail{Code: transferv1.ErrorCode_ERROR_CODE_REQUEST_DEADLINE_EXCEEDED}, "ERROR_CODE_REQUEST_DEADLINE_EXCEEDED"},
		"transfer DUST_BUSY":                   {[]string{transferWrite, "/transfer.v1.DustConversionService/CreateDustConversion"}, "resource_exhausted", 429, &transferv1.ErrorDetail{Code: transferv1.ErrorCode_ERROR_CODE_DUST_BUSY}, "ERROR_CODE_DUST_BUSY"},
		"transfer BATCH_OUTCOME_UNAVAILABLE":   {[]string{transferWrite}, "unavailable", 503, &transferv1.ErrorDetail{Code: transferv1.ErrorCode_ERROR_CODE_BATCH_OUTCOME_UNAVAILABLE}, "ERROR_CODE_BATCH_OUTCOME_UNAVAILABLE"},
		"claims CONFLICT":                      {[]string{claimsWrite}, "aborted", 409, &claimsv1.ErrorDetail{Code: claimsv1.ErrorCode_ERROR_CODE_CONFLICT}, "ERROR_CODE_CONFLICT"},
		"claims CLAIM_TEMPORARILY_UNAVAILABLE": {[]string{claimsWrite}, "unavailable", 503, &claimsv1.ErrorDetail{Code: claimsv1.ErrorCode_ERROR_CODE_CLAIM_TEMPORARILY_UNAVAILABLE}, "ERROR_CODE_CLAIM_TEMPORARILY_UNAVAILABLE"},
		"alerts PRICE_UNAVAILABLE":             {[]string{alertsCreate}, "unavailable", 503, &alertsv1.ErrorDetail{Code: alertsv1.ErrorCode_PRICE_UNAVAILABLE}, "PRICE_UNAVAILABLE"},
		"market data UNAVAILABLE":              {[]string{marketDataRead, heatmapRead}, "unavailable", 503, &marketdatav1.ErrorDetail{Code: marketdatav1.ErrorCode_UNAVAILABLE}, "UNAVAILABLE"},
		"order book UNAVAILABLE":               {[]string{orderBookRead}, "unavailable", 503, &orderbookv1.ErrorDetail{Code: orderbookv1.ErrorCode_UNAVAILABLE}, "UNAVAILABLE"},
	} {
		answer := func(procedure string) error {
			return callProcedureAgainst(t, procedure, tc.status, "application/json", connectBody(t, tc.connect, "refused", tc.detail))
		}
		service := connectService(tc.own[0])
		for _, procedure := range tc.own {
			if err := answer(procedure); classifiedAs(t, err) != restRetryLater {
				t.Errorf("%s answering its own %s: %T %+v reads %v", name, procedure, err, err, classifiedAs(t, err))
			}
		}
		for _, procedure := range calls {
			if connectService(procedure) == service {
				continue
			}
			err := answer(procedure)
			var server *sdkerrors.ServerError
			if classifiedAs(t, err) != restUnknown || !errors.As(err, &server) || server.Code != tc.code || server.Status != tc.status {
				t.Errorf("%s answering %s: %T %+v reads %v, want an unknown outcome that keeps the code", name, procedure, err, err, classifiedAs(t, err))
			}
		}
	}
}

// A refusal that is not retryable proves as little: "nothing happened, use a
// new key" from another service would place a write twice. Whatever a detail of
// another service says, under whatever ConnectRPC code, the outcome is unknown.
func TestARefusalOfAnotherServiceIsNeverFinal(t *testing.T) {
	writes := []string{
		ordersWrite, "/orders.v1.OrdersService/CancelOrder", "/orders.v1.OrdersService/BatchCreateOrders",
		triggersWrite, withdrawWrite, transferWrite, "/transfer.v1.DustConversionService/CreateDustConversion",
		strategiesWrite, claimsWrite, "/fees.v1.FeeService/GetSpotFeeRates",
	}
	for name, tc := range map[string]struct {
		own    string // a call of the detail's own service
		detail proto.Message
		code   string
	}{
		"ledger NOT_FOUND":            {ledgerRead, &ledgerrdv1.ErrorDetail{Code: ledgerrdv1.ErrorCode_ERROR_CODE_NOT_FOUND}, "ERROR_CODE_NOT_FOUND"},
		"orders INSUFFICIENT_FUNDS":   {ordersWrite, &orderv1.ErrorDetail{Code: orderv1.ErrorCode_ERROR_CODE_INSUFFICIENT_FUNDS}, "ERROR_CODE_INSUFFICIENT_FUNDS"},
		"orders final code":           {ordersWrite, &orderv1.ErrorDetail{Code: orderv1.ErrorCode_ERROR_CODE_ORDER_SEQUENCE_EXHAUSTED}, "ERROR_CODE_ORDER_SEQUENCE_EXHAUSTED"},
		"withdraw NOT_ACCEPTED":       {withdrawWrite, &withdrawv1.ErrorDetail{Code: withdrawv1.ErrorCode_ERROR_CODE_WITHDRAWAL_NOT_ACCEPTED}, "ERROR_CODE_WITHDRAWAL_NOT_ACCEPTED"},
		"transfer INSUFFICIENT_FUNDS": {transferWrite, &transferv1.ErrorDetail{Code: transferv1.ErrorCode_ERROR_CODE_INSUFFICIENT_FUNDS}, "ERROR_CODE_INSUFFICIENT_FUNDS"},
		"claims CLAIM_UNAVAILABLE":    {claimsWrite, &claimsv1.ErrorDetail{Code: claimsv1.ErrorCode_ERROR_CODE_CLAIM_UNAVAILABLE}, "ERROR_CODE_CLAIM_UNAVAILABLE"},
		"alerts ALERT_NOT_FOUND":      {"/alerts.v1.PriceAlertService/CreateAlert", &alertsv1.ErrorDetail{Code: alertsv1.ErrorCode_ALERT_NOT_FOUND}, "ALERT_NOT_FOUND"},
		"market data UNKNOWN_SYMBOL":  {marketDataRead, &marketdatav1.ErrorDetail{Code: marketdatav1.ErrorCode_UNKNOWN_SYMBOL}, "UNKNOWN_SYMBOL"},
		"swap INTERNAL_ERROR":         {"/swap.v1.SwapService/CreateSwap", &swapv1.ErrorDetail{Code: swapv1.ErrorCode_INTERNAL_ERROR}, "INTERNAL_ERROR"},
		"profile PROFILE_URL_INVALID": {"/auth.v1.ProfileService/UpdateProfile", &authv1.ProfileErrorDetail{Code: authv1.ProfileErrorCode_PROFILE_URL_INVALID}, "PROFILE_URL_INVALID"},
	} {
		for _, answer := range []struct {
			connect string
			status  int
		}{
			{"not_found", 404}, {"failed_precondition", 400}, {"invalid_argument", 400}, {"aborted", 409}, {"already_exists", 409},
			{"permission_denied", 403}, {"unauthenticated", 401}, {"resource_exhausted", 429}, {"unimplemented", 501}, {"internal", 500},
		} {
			call := func(procedure string) error {
				return callProcedureAgainst(t, procedure, answer.status, "application/json", connectBody(t, answer.connect, "refused", tc.detail))
			}
			if err := call(tc.own); answer.status != 500 && answer.status != 429 && classifiedAs(t, err) != restDefinite {
				t.Errorf("%s answering its own service %s: %T %+v reads %v", name, answer.connect, err, err, classifiedAs(t, err))
			}
			for _, procedure := range writes {
				if connectService(procedure) == connectService(tc.own) {
					continue
				}
				err := call(procedure)
				var server *sdkerrors.ServerError
				if classifiedAs(t, err) != restUnknown || !errors.As(err, &server) || server.Code != tc.code || server.Status != answer.status {
					t.Errorf("%s answering %s %s: %T %+v reads %v, want an unknown outcome that keeps the code", name, procedure, answer.connect, err, err, classifiedAs(t, err))
				}
			}
		}
	}
}

// Beside a detail that speaks for the call, another service's is not passed
// over: in either order the outcome is unknown and the called service's
// refusal, final or retryable, does not stand. The same detail alone reads as
// itself. A detail this SDK does not decode is another service's by its type
// name.
func TestADetailOfAnotherServiceLeavesTheOutcomeUnknownBesideAnyOther(t *testing.T) {
	foreign := &ledgerrdv1.ErrorDetail{Code: ledgerrdv1.ErrorCode_ERROR_CODE_NOT_FOUND}
	delay := uint64(1500)
	for name, tc := range map[string]struct {
		connect connect.Code
		detail  proto.Message
		alone   restOutcome
	}{
		"own refusal":    {connect.CodeFailedPrecondition, &orderv1.ErrorDetail{Code: orderv1.ErrorCode_ERROR_CODE_INSUFFICIENT_FUNDS}, restDefinite},
		"own final code": {connect.CodeResourceExhausted, &orderv1.ErrorDetail{Code: orderv1.ErrorCode_ERROR_CODE_ORDER_SEQUENCE_EXHAUSTED}, restDefinite},
		"own retryable":  {connect.CodeUnavailable, &orderv1.ErrorDetail{Code: orderv1.ErrorCode_ERROR_CODE_PAIR_BACKLOGGED}, restRetryLater},
		"own unknown":    {connect.CodeFailedPrecondition, &orderv1.ErrorDetail{Code: orderv1.ErrorCode_ERROR_CODE_ORDER_CREATE_OUTCOME_UNKNOWN}, restUnknown},
		"authentication": {connect.CodePermissionDenied, &authv1.AuthErrorDetail{Code: authv1.AuthErrorCode_AUTH_API_KEY_NOT_ACCEPTED}, restDefinite},
		"rate limit":     {connect.CodeResourceExhausted, &ratelimitv1.RateLimitDetail{RetryAfterMs: &delay}, restRetryLater},
	} {
		status := 400
		if tc.connect == connect.CodeUnavailable {
			status = 503
		}
		if err := callProcedureAgainst(t, ordersWrite, status, "application/json", connectErrorBody(t, tc.connect, tc.detail)); classifiedAs(t, err) != tc.alone {
			t.Errorf("%s alone: %T %+v reads %v, want %v", name, err, err, classifiedAs(t, err), tc.alone)
		}
		unknownInBothOrders(t, name, ordersWrite, status, tc.connect, "", tc.detail, foreign)
	}
	newer := `{"code":"not_found","message":"no such row","details":[{"type":"newer.v1.ErrorDetail","value":"CAU"}]}`
	for _, status := range []int{404, 504} {
		if err := callProcedureAgainst(t, ordersWrite, status, "application/json", newer); classifiedAs(t, err) != restUnknown {
			t.Errorf("a detail of a service this SDK does not know at %d: %T %+v reads %v", status, err, err, classifiedAs(t, err))
		}
	}
}

// unknownInBothOrders checks that an answer to procedure carrying two details
// has an unknown outcome, never retryable, in both orders, that the two orders
// give the same error, and, unless code is "", that it keeps code. No helper
// that says how to recover reads the details of an unknown outcome.
func unknownInBothOrders(t *testing.T, name, procedure string, status int, connectCode connect.Code, code string, a, b proto.Message) {
	t.Helper()
	first := callProcedureAgainst(t, procedure, status, "application/json", connectErrorBody(t, connectCode, a, b))
	second := callProcedureAgainst(t, procedure, status, "application/json", connectErrorBody(t, connectCode, b, a))
	if first.Error() != second.Error() || detailCode(first) != detailCode(second) || fmt.Sprintf("%T", first) != fmt.Sprintf("%T", second) {
		t.Errorf("%s: the order of the details changes the error: %T %+v, %T %+v", name, first, first, second, second)
	}
	for _, err := range []error{first, second} {
		if got := classifiedAs(t, err); got != restUnknown || (code != "" && detailCode(err) != code) {
			t.Errorf("%s answering %s: %T %+v reads %v, want an unknown outcome with code %q", name, procedure, err, err, got, code)
		}
		if sdkerrors.AnswerStatus(err) != status {
			t.Errorf("%s answering %s: status %d, want %d", name, procedure, sdkerrors.AnswerStatus(err), status)
		}
		if sdkerrors.IsRequestDeadlineExceeded(err) || sdkerrors.IsIdempotencyKeyAbandoned(err) || sdkerrors.IsRequestTimestampAhead(err) {
			t.Errorf("%s answering %s: %T %+v names a recovery", name, procedure, err, err)
		}
	}
}

// detailCode is the code of err, "" for one that carries none.
func detailCode(err error) string {
	var server *sdkerrors.ServerError
	var api *sdkerrors.APIError
	var validation *sdkerrors.ValidationError
	switch {
	case errors.As(err, &server):
		return server.Code
	case errors.As(err, &api):
		return api.Code
	case errors.As(err, &validation):
		return validation.Code
	}
	return ""
}

// orderAndFundWrites are the calls another service's refusal must not end.
var orderAndFundWrites = []string{
	ordersWrite, "/orders.v1.OrdersService/CancelOrder", "/orders.v1.OrdersService/ModifyOrder", "/orders.v1.OrdersService/BatchCreateOrders",
	"/triggers.v1.TriggersService/CreateTrigger", withdrawWrite, transferWrite,
}

// A late withdrawal or transfer is a refusal of that service's own attempt. In
// the answer to an order or trigger write it proves nothing, at 504 above all,
// and a rate limit beside it does not make it retryable.
func TestAnotherServicesLateRefusalIsUnknownAt504(t *testing.T) {
	delay := uint64(1500)
	limit := &ratelimitv1.RateLimitDetail{RetryAfterMs: &delay}
	for name, foreign := range map[string]proto.Message{
		"transfer": &transferv1.ErrorDetail{Code: transferv1.ErrorCode_ERROR_CODE_REQUEST_DEADLINE_EXCEEDED},
		"withdraw": &withdrawv1.ErrorDetail{Code: withdrawv1.ErrorCode_ERROR_CODE_REQUEST_DEADLINE_EXCEEDED},
	} {
		for _, procedure := range orderAndFundWrites[:5] {
			for _, code := range []connect.Code{connect.CodeDeadlineExceeded, connect.CodeUnavailable} {
				unknownInBothOrders(t, name, procedure, 504, code, "ERROR_CODE_REQUEST_DEADLINE_EXCEEDED", limit, foreign)
			}
		}
	}
	// From the called service it is still that attempt's refusal, sent again
	// with the same key, beside a rate limit too.
	late := &withdrawv1.ErrorDetail{Code: withdrawv1.ErrorCode_ERROR_CODE_REQUEST_DEADLINE_EXCEEDED}
	for _, details := range [][]proto.Message{{late}, {late, limit}, {limit, late}} {
		err := callProcedureAgainst(t, withdrawWrite, 504, "application/json", connectErrorBody(t, connect.CodeDeadlineExceeded, details...))
		if classifiedAs(t, err) != restRetryLater || !sdkerrors.IsRequestDeadlineExceeded(err) {
			t.Errorf("a late withdrawal with %d details: %T %+v reads %v", len(details), err, err, classifiedAs(t, err))
		}
	}
	// A limiter that could not decide leaves it unknown again.
	unknownInBothOrders(t, "late withdrawal, limiter undecided", withdrawWrite, 504, connect.CodeDeadlineExceeded, sdkerrors.CodeRateLimitAuthorityUnavailable,
		late, &ratelimitv1.RateLimitDetail{Reason: ratelimitv1.FailureReason_AUTHORITY_UNAVAILABLE})
}

// The called service's own late refusal is that attempt's alone at every
// status, unavailable included: sent again with the same key, and named so by
// IsRequestDeadlineExceeded.
func TestOwnLateRefusalIsRetryableAtEveryStatus(t *testing.T) {
	for procedure, late := range map[string]proto.Message{
		withdrawWrite: &withdrawv1.ErrorDetail{Code: withdrawv1.ErrorCode_ERROR_CODE_REQUEST_DEADLINE_EXCEEDED},
		transferWrite: &transferv1.ErrorDetail{Code: transferv1.ErrorCode_ERROR_CODE_REQUEST_DEADLINE_EXCEEDED},
	} {
		for _, answer := range []struct {
			connect connect.Code
			status  int
		}{
			{connect.CodeUnavailable, 503}, {connect.CodeDeadlineExceeded, 504}, {connect.CodeUnavailable, 504}, {connect.CodeUnavailable, 502},
			{connect.CodeDeadlineExceeded, 503}, {connect.CodeInternal, 500}, {connect.CodeUnknown, 500}, {connect.CodeCanceled, 499},
			{connect.CodeUnknown, 403}, {connect.CodeUnauthenticated, 401}, {connect.CodePermissionDenied, 403}, {connect.CodeAborted, 409},
			{connect.CodeFailedPrecondition, 400}, {connect.CodeResourceExhausted, 429}, {connect.CodeUnimplemented, 501},
		} {
			err := callProcedureAgainst(t, procedure, answer.status, "application/json", connectErrorBody(t, answer.connect, late))
			if classifiedAs(t, err) != restRetryLater || !sdkerrors.IsRequestDeadlineExceeded(err) || sdkerrors.AnswerStatus(err) != answer.status {
				t.Errorf("%s answered %s at %d: %T %+v reads %v", procedure, answer.connect, answer.status, err, err, classifiedAs(t, err))
			}
		}
	}
}

// An exhausted quota beside another service's detail contradicts itself: a
// limiter that refused the call leaves no other service to answer it. The
// outcome is unknown on purpose, the safe reading, never a rate refusal to
// wait out.
func TestAnExhaustedQuotaBesideAnotherServicesDetailIsUnknown(t *testing.T) {
	delay := uint64(1500)
	quota := &ratelimitv1.RateLimitDetail{Reason: ratelimitv1.FailureReason_QUOTA_EXCEEDED, RetryAfterMs: &delay}
	foreign := &ledgerrdv1.ErrorDetail{Code: ledgerrdv1.ErrorCode_ERROR_CODE_NOT_FOUND}
	for _, procedure := range orderAndFundWrites {
		if err := callProcedureAgainst(t, procedure, 429, "application/json", connectErrorBody(t, connect.CodeResourceExhausted, quota)); classifiedAs(t, err) != restRetryLater {
			t.Errorf("the quota alone answering %s: %T %+v reads %v", procedure, err, err, classifiedAs(t, err))
		}
		unknownInBothOrders(t, "quota and ledger", procedure, 429, connect.CodeResourceExhausted, "ERROR_CODE_NOT_FOUND", quota, foreign)
	}
}

// The integrator services alone answer with an IntegratorErrorDetail: an order
// that names an integrator is refused with an orders code. As the answer to a
// write it is another service's detail; to an integrator call, its own.
func TestAnIntegratorDetailIsAnotherServicesOnAWrite(t *testing.T) {
	for name, tc := range map[string]struct {
		connect string
		status  int
		code    integratorsv1.IntegratorErrorCode
	}{
		"not found":      {"not_found", 404, integratorsv1.IntegratorErrorCode_INTEGRATOR_NOT_FOUND},
		"approval limit": {"resource_exhausted", 429, integratorsv1.IntegratorErrorCode_INTEGRATOR_APPROVAL_LIMIT_REACHED},
	} {
		body := connectBody(t, tc.connect, "refused", &integratorsv1.IntegratorErrorDetail{Code: tc.code})
		for _, procedure := range orderAndFundWrites {
			err := callProcedureAgainst(t, procedure, tc.status, "application/json", body)
			if classifiedAs(t, err) != restUnknown || detailCode(err) != tc.code.String() {
				t.Errorf("%s answering %s: %T %+v reads %v, want an unknown outcome that keeps the code", name, procedure, err, err, classifiedAs(t, err))
			}
		}
	}
	own := connectBody(t, "not_found", "refused", &integratorsv1.IntegratorErrorDetail{Code: integratorsv1.IntegratorErrorCode_INTEGRATOR_NOT_FOUND})
	err := callProcedureAgainst(t, "/integrators.v1.IntegratorApprovalService/GetIntegrator", 404, "application/json", own)
	if classifiedAs(t, err) != restDefinite || detailCode(err) != "INTEGRATOR_NOT_FOUND" {
		t.Errorf("an integrator call: %T %+v reads %v", err, err, classifiedAs(t, err))
	}
}

// One detail that leaves the outcome unknown is enough, whatever the others
// say and in whichever order: lending's OUTCOME_UNKNOWN beside an orders code
// that is retryable or final, and two services' refusals.
func TestAnyUnknownDetailDecides(t *testing.T) {
	lending := &lendingv1.ErrorDetail{Code: lendingv1.ErrorCode_OUTCOME_UNKNOWN}
	swap := &swapv1.ErrorDetail{Code: swapv1.ErrorCode_REQUEST_DEADLINE_EXCEEDED}
	for name, tc := range map[string]struct {
		connect connect.Code
		status  int
		own     orderv1.ErrorCode
	}{
		"retryable":       {connect.CodeUnavailable, 503, orderv1.ErrorCode_ERROR_CODE_PAIR_BACKLOGGED},
		"final":           {connect.CodeFailedPrecondition, 400, orderv1.ErrorCode_ERROR_CODE_INSUFFICIENT_FUNDS},
		"final under any": {connect.CodeResourceExhausted, 429, orderv1.ErrorCode_ERROR_CODE_ORDER_SEQUENCE_EXHAUSTED},
		"final at 504":    {connect.CodeDeadlineExceeded, 504, orderv1.ErrorCode_ERROR_CODE_ORDER_SEQUENCE_EXHAUSTED},
	} {
		unknownInBothOrders(t, name, ordersWrite, tc.status, tc.connect, "OUTCOME_UNKNOWN", &orderv1.ErrorDetail{Code: tc.own}, lending)
	}
	// Lending's own, on a call of its service.
	err := callProcedureAgainst(t, "/lending.v1.LendingService/Supply", 400, "application/json", connectErrorBody(t, connect.CodeFailedPrecondition, lending))
	if classifiedAs(t, err) != restUnknown || detailCode(err) != "OUTCOME_UNKNOWN" {
		t.Errorf("a lending call: %T %+v reads %v", err, err, classifiedAs(t, err))
	}
	withdraw := &withdrawv1.ErrorDetail{Code: withdrawv1.ErrorCode_ERROR_CODE_REQUEST_DEADLINE_EXCEEDED}
	transfer := &transferv1.ErrorDetail{Code: transferv1.ErrorCode_ERROR_CODE_REQUEST_DEADLINE_EXCEEDED}
	for _, procedure := range []string{ordersWrite, withdrawWrite, transferWrite, swapWrite} {
		for _, status := range []int{400, 503, 504} {
			unknownInBothOrders(t, "withdraw and swap", procedure, status, connect.CodeDeadlineExceeded, "", withdraw, swap)
			unknownInBothOrders(t, "transfer and swap", procedure, status, connect.CodeDeadlineExceeded, "", transfer, swap)
		}
	}
}

// With no unknown among them, one final detail makes the answer final, and an
// answer is retryable only when every detail says so, in either order.
func TestAnAnswerIsRetryableOnlyWhenEveryDetailIs(t *testing.T) {
	delay := uint64(1500)
	limit := &ratelimitv1.RateLimitDetail{RetryAfterMs: &delay}
	refusal := &orderv1.ErrorDetail{Code: orderv1.ErrorCode_ERROR_CODE_INSUFFICIENT_FUNDS}
	repairing := &orderv1.ErrorDetail{Code: orderv1.ErrorCode_ERROR_CODE_ACCOUNT_REPAIRING}
	violations := &validate.Violations{Violations: []*validate.Violation{{RuleId: proto.String("int64.gt"), Message: proto.String("must be positive")}}}
	for name, tc := range map[string]struct {
		a, b proto.Message
		want restOutcome
		code string
	}{
		"refusal and rate limit":   {refusal, limit, restDefinite, "ERROR_CODE_INSUFFICIENT_FUNDS"},
		"repairing and rate limit": {repairing, limit, restRetryLater, "ERROR_CODE_ACCOUNT_REPAIRING"},
		"repairing and violations": {repairing, violations, restDefinite, "ERROR_CODE_ACCOUNT_REPAIRING"},
	} {
		for _, details := range [][]proto.Message{{tc.a, tc.b}, {tc.b, tc.a}} {
			err := callProcedureAgainst(t, ordersWrite, 400, "application/json", connectErrorBody(t, connect.CodeFailedPrecondition, details...))
			if classifiedAs(t, err) != tc.want || detailCode(err) != tc.code {
				t.Errorf("%s: %T %+v reads %v, want %v with %s", name, err, err, classifiedAs(t, err), tc.want, tc.code)
			}
			if after := sdkerrors.RetryAfter(err); tc.want == restRetryLater && (after == nil || *after != 1.5) {
				t.Errorf("%s: retry after %v, want the rate limit's 1.5", name, after)
			}
		}
	}
}

// A market data code read before the ConnectRPC mapping, at 401 or 403, is no
// refused credential, and another service's code is kept at every status, the
// deadline_exceeded of a 504 included.
func TestAnotherServicesCodeIsKeptAtEveryStatus(t *testing.T) {
	stale := &marketdatav1.ErrorDetail{Code: marketdatav1.ErrorCode_PRICE_BAND_STALE}
	auction := &marketdatav1.ErrorDetail{Code: marketdatav1.ErrorCode_AUCTION_STALE}
	upstream := &ledgerrdv1.ErrorDetail{Code: ledgerrdv1.ErrorCode_ERROR_CODE_UPSTREAM_ERROR}
	for name, tc := range map[string]struct {
		connect string
		status  int
		detail  proto.Message
		code    string
	}{
		"403 unknown, price band stale": {"unknown", 403, stale, "PRICE_BAND_STALE"},
		"401 data_loss, auction stale":  {"data_loss", 401, auction, "AUCTION_STALE"},
		"403 canceled, order book":      {"canceled", 403, &orderbookv1.ErrorDetail{Code: orderbookv1.ErrorCode_UNAVAILABLE}, "UNAVAILABLE"},
		"504, price band stale":         {"deadline_exceeded", 504, stale, "PRICE_BAND_STALE"},
		"504, ledger upstream":          {"deadline_exceeded", 504, upstream, "ERROR_CODE_UPSTREAM_ERROR"},
	} {
		// A content type ConnectRPC's decoder does not take changes nothing.
		for _, contentType := range []string{"application/json", "application/problem+json"} {
			for _, procedure := range orderAndFundWrites {
				err := callProcedureAgainst(t, procedure, tc.status, contentType, connectBody(t, tc.connect, "refused", tc.detail))
				if classifiedAs(t, err) != restUnknown || detailCode(err) != tc.code || sdkerrors.AnswerStatus(err) != tc.status {
					t.Errorf("%s answering %s as %s: %T %+v reads %v, want an unknown outcome with %s", name, procedure, contentType, err, err, classifiedAs(t, err), tc.code)
				}
			}
		}
	}
	// The read that answers the price band codes keeps them too.
	err := callProcedureAgainst(t, "/marketdata.v1.MarketDataService/GetPriceBand", 403, "application/json", connectBody(t, "unknown", "refused", stale))
	if classifiedAs(t, err) != restUnknown || detailCode(err) != "PRICE_BAND_STALE" {
		t.Errorf("the price band read at 403: %T %+v reads %v", err, err, classifiedAs(t, err))
	}
	// So does a lifecycle read its page token refusal.
	token := &lifecyclev1.ErrorDetail{Code: lifecyclev1.ErrorCode_ERROR_CODE_PAGE_TOKEN_INVALID}
	err = callProcedureAgainst(t, "/chain.lifecycle.v1.LifecycleReadService/ListFlows", 400, "application/json", connectBody(t, "invalid_argument", "refused", token))
	if classifiedAs(t, err) != restDefinite || detailCode(err) != "ERROR_CODE_PAGE_TOKEN_INVALID" {
		t.Errorf("a lifecycle read: %T %+v reads %v", err, err, classifiedAs(t, err))
	}
	err = callProcedureAgainst(t, ordersWrite, 400, "application/json", connectBody(t, "invalid_argument", "refused", token))
	if classifiedAs(t, err) != restUnknown || detailCode(err) != "ERROR_CODE_PAGE_TOKEN_INVALID" {
		t.Errorf("an order create answered with a lifecycle code: %T %+v reads %v", err, err, classifiedAs(t, err))
	}
}

// No message and no status reads past a detail of another service, or past one
// that leaves the outcome unknown: a message that is a retryable code, a skew
// or a problem code beside it.
func TestNoMessageOrProblemReadsPastAnUnknownDetail(t *testing.T) {
	foreign := &ledgerrdv1.ErrorDetail{Code: ledgerrdv1.ErrorCode_ERROR_CODE_NOT_FOUND}
	undecided := &ratelimitv1.RateLimitDetail{Reason: ratelimitv1.FailureReason_AUTHORITY_UNAVAILABLE}
	for name, tc := range map[string]struct {
		status        int
		code, message string
	}{
		"skew message":       {401, "unauthenticated", "TIMESTAMP_SKEW"},
		"backlog message":    {503, "unavailable", "ERROR_CODE_PAIR_BACKLOGGED"},
		"rate limit message": {429, "resource_exhausted", "ERROR_CODE_OVERLOADED"},
		"problem code":       {400, "INSUFFICIENT_FUNDS", "refused"},
		"problem retry code": {429, "RATE_LIMIT_EXCEEDED", "refused"},
		"problem at 403":     {403, "PERMISSION_DENIED", "refused"},
	} {
		for want, detail := range map[string]proto.Message{"ERROR_CODE_NOT_FOUND": foreign, sdkerrors.CodeRateLimitAuthorityUnavailable: undecided} {
			err := callProcedureAgainst(t, ordersWrite, tc.status, "application/json", connectBody(t, tc.code, tc.message, detail))
			if classifiedAs(t, err) != restUnknown || detailCode(err) != want {
				t.Errorf("%s: %T %+v reads %v, want an unknown outcome with %s", name, err, err, classifiedAs(t, err), want)
			}
		}
	}
}

// rawBody is an error body with code whose details are details, in order.
func rawBody(t *testing.T, code string, details ...answerDetail) string {
	t.Helper()
	body, err := json.Marshal(map[string]any{"code": code, "message": "refused", "details": details})
	if err != nil {
		t.Fatal(err)
	}
	return string(body)
}

// encoded is detail as an error body carries it.
func encoded(t *testing.T, detail proto.Message) answerDetail {
	t.Helper()
	value, err := proto.Marshal(detail)
	if err != nil {
		t.Fatal(err)
	}
	return answerDetail{Type: string(detail.ProtoReflect().Descriptor().FullName()), Value: base64.RawStdEncoding.EncodeToString(value)}
}

// A detail of a type this SDK reads whose bytes do not decode could have said
// anything: beside a refusal to retry or a final one, in either order, the
// outcome is unknown. A type it does not know that is no ErrorDetail still
// says nothing.
func TestAKnownDetailThatDoesNotDecodeIsUnknown(t *testing.T) {
	for _, tc := range []struct {
		procedure string
		code      string
		status    int
		own       proto.Message
		alone     restOutcome
	}{
		{ordersWrite, "failed_precondition", 400, &orderv1.ErrorDetail{Code: orderv1.ErrorCode_ERROR_CODE_ACCOUNT_REPAIRING}, restRetryLater},
		{ordersWrite, "unavailable", 503, &orderv1.ErrorDetail{Code: orderv1.ErrorCode_ERROR_CODE_PAIR_BACKLOGGED}, restRetryLater},
		{ordersWrite, "resource_exhausted", 429, &orderv1.ErrorDetail{Code: orderv1.ErrorCode_ERROR_CODE_ORDER_SEQUENCE_EXHAUSTED}, restDefinite},
		{ordersWrite, "deadline_exceeded", 504, &orderv1.ErrorDetail{Code: orderv1.ErrorCode_ERROR_CODE_ORDER_SEQUENCE_EXHAUSTED}, restDefinite},
		{withdrawWrite, "failed_precondition", 400, &withdrawv1.ErrorDetail{Code: withdrawv1.ErrorCode_ERROR_CODE_REQUEST_DEADLINE_EXCEEDED}, restRetryLater},
		{withdrawWrite, "deadline_exceeded", 504, &withdrawv1.ErrorDetail{Code: withdrawv1.ErrorCode_ERROR_CODE_REQUEST_DEADLINE_EXCEEDED}, restRetryLater},
		{transferWrite, "failed_precondition", 400, &transferv1.ErrorDetail{Code: transferv1.ErrorCode_ERROR_CODE_REQUEST_DEADLINE_EXCEEDED}, restRetryLater},
	} {
		own := encoded(t, tc.own)
		read := func(details ...answerDetail) error {
			return callProcedureAgainst(t, tc.procedure, tc.status, "application/json", rawBody(t, tc.code, details...))
		}
		other := answerDetail{Type: "newer.v1.Hint", Value: "CA"}
		for _, details := range [][]answerDetail{{own}, {own, other}, {other, own}} {
			if err := read(details...); classifiedAs(t, err) != tc.alone {
				t.Errorf("%s at %d with %v: %T %+v reads %v, want %v", tc.procedure, tc.status, details, err, err, classifiedAs(t, err), tc.alone)
			}
		}
		for _, name := range []string{
			"ledger.read.v1.ErrorDetail", "marketdata.v1.ErrorDetail", "orderbook.v1.ErrorDetail", "lending.v1.ErrorDetail",
			"integrators.v1.IntegratorErrorDetail", "chain.lifecycle.v1.ErrorDetail", "transfer.v1.ErrorDetail", "chain.withdraw.v1.ErrorDetail",
			"swap.v1.ErrorDetail", "orders.v1.ErrorDetail", "claims.v1.ErrorDetail", "polyester.ratelimit.v1.RateLimitDetail",
		} {
			// 0x08 is a field with no value; the other is no base64.
			for _, value := range []string{"CA", "!"} {
				broken := answerDetail{Type: name, Value: value}
				for _, details := range [][]answerDetail{{own, broken}, {broken, own}, {broken}} {
					if err := read(details...); classifiedAs(t, err) != restUnknown || sdkerrors.IsRequestDeadlineExceeded(err) {
						t.Errorf("%s at %d with %v: %T %+v reads %v, want an unknown outcome", tc.procedure, tc.status, details, err, err, classifiedAs(t, err))
					}
				}
			}
		}
	}
}

// Another service's detail with no code is another service's still: alone or
// beside the called service's retryable code, the outcome of a write is
// unknown, and the error has no code. The called service's own blank detail
// says nothing, as before, and its rate limit is read without a code.
func TestAnotherServicesBlankDetailIsUnknown(t *testing.T) {
	late := func(procedure string) proto.Message {
		switch procedure {
		case withdrawWrite:
			return &withdrawv1.ErrorDetail{Code: withdrawv1.ErrorCode_ERROR_CODE_REQUEST_DEADLINE_EXCEEDED}
		case transferWrite:
			return &transferv1.ErrorDetail{Code: transferv1.ErrorCode_ERROR_CODE_REQUEST_DEADLINE_EXCEEDED}
		}
		return &orderv1.ErrorDetail{Code: orderv1.ErrorCode_ERROR_CODE_ACCOUNT_REPAIRING}
	}
	backlogged := &orderv1.ErrorDetail{Code: orderv1.ErrorCode_ERROR_CODE_PAIR_BACKLOGGED}
	answers := []struct {
		connect connect.Code
		status  int
	}{{connect.CodeFailedPrecondition, 400}, {connect.CodeUnavailable, 503}, {connect.CodeDeadlineExceeded, 504}}
	for name, blank := range map[string]proto.Message{
		"ledger": &ledgerrdv1.ErrorDetail{}, "lending": &lendingv1.ErrorDetail{}, "integrators": &integratorsv1.IntegratorErrorDetail{},
	} {
		for _, procedure := range orderAndFundWrites {
			for _, answer := range answers {
				err := callProcedureAgainst(t, procedure, answer.status, "application/json", connectErrorBody(t, answer.connect, blank))
				if classifiedAs(t, err) != restUnknown || detailCode(err) != "" {
					t.Errorf("a blank %s detail answering %s at %d: %T %+v reads %v with %q", name, procedure, answer.status, err, err, classifiedAs(t, err), detailCode(err))
				}
				own := late(procedure)
				if _, order := own.(*orderv1.ErrorDetail); order && answer.status == 503 {
					own = backlogged
				}
				unknownInBothOrders(t, "own retryable and a blank "+name, procedure, answer.status, answer.connect, "", own, blank)
			}
		}
	}
	delay := uint64(1500)
	limit := &ratelimitv1.RateLimitDetail{RetryAfterMs: &delay}
	for name, tc := range map[string]struct {
		connect connect.Code
		status  int
		details []proto.Message
		want    restOutcome
	}{
		"own blank alone":             {connect.CodeFailedPrecondition, 400, []proto.Message{&orderv1.ErrorDetail{}}, restDefinite},
		"own blank and own retryable": {connect.CodeUnavailable, 503, []proto.Message{&orderv1.ErrorDetail{}, backlogged}, restRetryLater},
		"own rate limit without code": {connect.CodeResourceExhausted, 429, []proto.Message{&orderv1.ErrorDetail{RateLimit: limit}}, restRetryLater},
	} {
		if err := callProcedureAgainst(t, ordersWrite, tc.status, "application/json", connectErrorBody(t, tc.connect, tc.details...)); classifiedAs(t, err) != tc.want {
			t.Errorf("%s: %T %+v reads %v, want %v", name, err, err, classifiedAs(t, err), tc.want)
		}
	}
}

// A 504 reads its details as every other status does: the final code of a
// problem, or a typed one, does not stand beside a detail that leaves the
// outcome unknown, and that detail's code is kept.
func TestA504ReadsItsDetailsTogether(t *testing.T) {
	undecided := &ratelimitv1.RateLimitDetail{Reason: ratelimitv1.FailureReason_AUTHORITY_UNAVAILABLE}
	upstream := &orderv1.ErrorDetail{Code: orderv1.ErrorCode_ERROR_CODE_UPSTREAM_ERROR}
	final := &orderv1.ErrorDetail{Code: orderv1.ErrorCode_ERROR_CODE_ORDER_SEQUENCE_EXHAUSTED}
	delay := uint64(1500)
	quota := &ratelimitv1.RateLimitDetail{Reason: ratelimitv1.FailureReason_QUOTA_EXCEEDED, RetryAfterMs: &delay}
	unnamed := &orderv1.ErrorDetail{Code: 9999}
	for name, tc := range map[string]struct {
		procedure, code string
		details         []proto.Message
		want            restOutcome
		wantCode        string
	}{
		"final problem alone":                  {ordersWrite, "ORDER_SEQUENCE_EXHAUSTED", nil, restDefinite, "ERROR_CODE_ORDER_SEQUENCE_EXHAUSTED"},
		"final problem, quota":                 {ordersWrite, "ORDER_SEQUENCE_EXHAUSTED", []proto.Message{quota}, restDefinite, "ERROR_CODE_ORDER_SEQUENCE_EXHAUSTED"},
		"final problem, typed final and quota": {ordersWrite, "ORDER_SEQUENCE_EXHAUSTED", []proto.Message{final, quota}, restDefinite, "ERROR_CODE_ORDER_SEQUENCE_EXHAUSTED"},
		"final problem, limiter undecided":     {ordersWrite, "ORDER_SEQUENCE_EXHAUSTED", []proto.Message{undecided}, restUnknown, sdkerrors.CodeRateLimitAuthorityUnavailable},
		"final problem, upstream error":        {ordersWrite, "ORDER_SEQUENCE_EXHAUSTED", []proto.Message{upstream}, restUnknown, "ERROR_CODE_UPSTREAM_ERROR"},
		"final problem, upstream error, quota": {ordersWrite, "ORDER_SEQUENCE_EXHAUSTED", []proto.Message{upstream, quota}, restUnknown, "ERROR_CODE_UPSTREAM_ERROR"},
		"final problem, a code not named yet":  {ordersWrite, "ORDER_SEQUENCE_EXHAUSTED", []proto.Message{unnamed}, restUnknown, ordercode.Name(9999)},
		"typed final, upstream error":          {ordersWrite, "deadline_exceeded", []proto.Message{final, upstream}, restUnknown, "ERROR_CODE_UPSTREAM_ERROR"},
		"another problem code, typed final":    {ordersWrite, "UPSTREAM_ERROR", []proto.Message{final}, restUnknown, "UPSTREAM_ERROR"},
		"limiter undecided":                    {ordersWrite, "deadline_exceeded", []proto.Message{undecided}, restUnknown, sdkerrors.CodeRateLimitAuthorityUnavailable},
		"own withdraw 92":                      {withdrawWrite, "deadline_exceeded", []proto.Message{&withdrawv1.ErrorDetail{Code: 92}}, restUnknown, withdrawv1.ErrorCode(92).String()},
		"own transfer 21":                      {transferWrite, "deadline_exceeded", []proto.Message{&transferv1.ErrorDetail{Code: 21}}, restUnknown, transferv1.ErrorCode(21).String()},
	} {
		forward, backward := make([]answerDetail, 0, len(tc.details)), make([]answerDetail, 0, len(tc.details))
		for _, detail := range tc.details {
			forward = append(forward, encoded(t, detail))
			backward = append([]answerDetail{encoded(t, detail)}, backward...)
		}
		for _, details := range [][]answerDetail{forward, backward} {
			err := callProcedureAgainst(t, tc.procedure, 504, "application/json", rawBody(t, tc.code, details...))
			if classifiedAs(t, err) != tc.want || detailCode(err) != tc.wantCode || sdkerrors.AnswerStatus(err) != 504 {
				t.Errorf("%s: %T %+v reads %v, want %v with %s", name, err, err, classifiedAs(t, err), tc.want, tc.wantCode)
			}
		}
	}
}

// A REST problem reads its typed details as a ConnectRPC error does, whatever
// its content type.
func TestAProblemReadsItsDetailsTogether(t *testing.T) {
	undecided := encoded(t, &ratelimitv1.RateLimitDetail{Reason: ratelimitv1.FailureReason_AUTHORITY_UNAVAILABLE})
	foreign := encoded(t, &ledgerrdv1.ErrorDetail{Code: ledgerrdv1.ErrorCode_ERROR_CODE_NOT_FOUND})
	for name, tc := range map[string]struct {
		status int
		code   string
		detail answerDetail
		want   string
	}{
		"504 final, limiter undecided":  {504, "ORDER_SEQUENCE_EXHAUSTED", undecided, sdkerrors.CodeRateLimitAuthorityUnavailable},
		"504 other, limiter undecided":  {504, "PAIR_BACKLOGGED", undecided, sdkerrors.CodeRateLimitAuthorityUnavailable},
		"429 rate refusal, foreign":     {429, "RATE_LIMIT_EXCEEDED", foreign, "ERROR_CODE_NOT_FOUND"},
		"429 final, foreign":            {429, "ORDER_SEQUENCE_EXHAUSTED", foreign, "ERROR_CODE_NOT_FOUND"},
		"503 backlogged, foreign":       {503, "PAIR_BACKLOGGED", foreign, "ERROR_CODE_NOT_FOUND"},
		"400 refusal, foreign":          {400, "INSUFFICIENT_FUNDS", foreign, "ERROR_CODE_NOT_FOUND"},
		"501 unsupported, undecided":    {501, "ATTACHED_RISK_NOT_SUPPORTED", undecided, sdkerrors.CodeRateLimitAuthorityUnavailable},
		"401 refused key and undecided": {401, "SIGNATURE_INVALID", undecided, sdkerrors.CodeRateLimitAuthorityUnavailable},
	} {
		err := callProcedureAgainst(t, ordersWrite, tc.status, "application/problem+json", rawBody(t, tc.code, tc.detail))
		if classifiedAs(t, err) != restUnknown || detailCode(err) != tc.want || sdkerrors.AnswerStatus(err) != tc.status {
			t.Errorf("%s: %T %+v reads %v, want an unknown outcome with %s", name, err, err, classifiedAs(t, err), tc.want)
		}
	}
}

// Swap's late refusal and lending's OUTCOME_UNKNOWN leave the outcome of a call
// of their own service unknown at every status, and their code is kept.
func TestAnOwnUnknownCodeIsUnknownAtEveryStatus(t *testing.T) {
	const swapCreate, lendingWrite = "/swap.v1.SwapService/CreateSwap", "/lending.v1.LendingService/Supply"
	for _, tc := range []struct {
		procedure string
		detail    proto.Message
		code      string
	}{
		{swapWrite, &swapv1.ErrorDetail{Code: swapv1.ErrorCode_REQUEST_DEADLINE_EXCEEDED}, "REQUEST_DEADLINE_EXCEEDED"},
		{swapCreate, &swapv1.ErrorDetail{Code: swapv1.ErrorCode_REQUEST_DEADLINE_EXCEEDED}, "REQUEST_DEADLINE_EXCEEDED"},
		{lendingWrite, &lendingv1.ErrorDetail{Code: lendingv1.ErrorCode_OUTCOME_UNKNOWN}, "OUTCOME_UNKNOWN"},
	} {
		for status, connectCode := range map[int]connect.Code{
			400: connect.CodeFailedPrecondition, 401: connect.CodeUnauthenticated, 403: connect.CodePermissionDenied, 404: connect.CodeNotFound,
			409: connect.CodeAborted, 429: connect.CodeResourceExhausted, 500: connect.CodeInternal, 501: connect.CodeUnimplemented,
			503: connect.CodeUnavailable, 504: connect.CodeDeadlineExceeded,
		} {
			answers := map[string]error{"typed": callProcedureAgainst(t, tc.procedure, status, "application/json", connectErrorBody(t, connectCode, tc.detail))}
			if tc.procedure != lendingWrite {
				answers["problem"] = problemAt(t, tc.procedure, status, tc.code)
			}
			for form, err := range answers {
				if classifiedAs(t, err) != restUnknown || detailCode(err) != tc.code || sdkerrors.AnswerStatus(err) != status || sdkerrors.IsRequestDeadlineExceeded(err) {
					t.Errorf("%s answering %s at %d: %T %+v reads %v, want an unknown outcome with %s", form, tc.procedure, status, err, err, classifiedAs(t, err), tc.code)
				}
			}
		}
	}
	// A refusal keeps its code at 501 too.
	refusal := connectErrorBody(t, connect.CodeUnimplemented, &integratorsv1.IntegratorErrorDetail{Code: integratorsv1.IntegratorErrorCode_INTEGRATOR_NOT_FOUND})
	err := callProcedureAgainst(t, "/integrators.v1.IntegratorApprovalService/GetIntegrator", 501, "application/json", refusal)
	var unsupported *sdkerrors.NotImplementedError
	if !errors.As(err, &unsupported) || unsupported.Code != "INTEGRATOR_NOT_FOUND" {
		t.Errorf("an integrator refusal at 501: %T %+v", err, err)
	}
}

// Of several unknown outcome codes, in whichever order, the error names the
// called procedure's own, and the lowest when none is.
func TestSeveralUnknownCodesNameTheCalledProcedures(t *testing.T) {
	order := func(code orderv1.ErrorCode) proto.Message { return &orderv1.ErrorDetail{Code: code} }
	create, cancel := order(orderv1.ErrorCode_ERROR_CODE_ORDER_CREATE_OUTCOME_UNKNOWN), order(orderv1.ErrorCode_ERROR_CODE_ORDER_CANCEL_OUTCOME_UNKNOWN)
	modify := order(orderv1.ErrorCode_ERROR_CODE_ORDER_MODIFY_OUTCOME_UNKNOWN)
	triggerCreate, control := order(orderv1.ErrorCode_ERROR_CODE_TRIGGER_CREATE_OUTCOME_UNKNOWN), order(orderv1.ErrorCode_ERROR_CODE_TRIGGER_CONTROL_OUTCOME_UNKNOWN)
	for _, status := range []int{400, 503, 504} {
		for _, tc := range []struct {
			procedure string
			a, b      proto.Message
			code      string
		}{
			{ordersWrite, create, cancel, "ERROR_CODE_ORDER_CREATE_OUTCOME_UNKNOWN"},
			{"/orders.v1.OrdersService/BatchCreateOrders", create, cancel, "ERROR_CODE_ORDER_CREATE_OUTCOME_UNKNOWN"},
			{"/orders.v1.OrdersService/CancelOrder", create, cancel, "ERROR_CODE_ORDER_CANCEL_OUTCOME_UNKNOWN"},
			{"/orders.v1.OrdersService/ModifyOrder", create, modify, "ERROR_CODE_ORDER_MODIFY_OUTCOME_UNKNOWN"},
			{"/orders.v1.OrdersService/BatchReplaceOrders", cancel, modify, "ERROR_CODE_ORDER_MODIFY_OUTCOME_UNKNOWN"},
			{"/triggers.v1.TriggersService/CreateTrigger", triggerCreate, control, "ERROR_CODE_TRIGGER_CREATE_OUTCOME_UNKNOWN"},
			{triggersWrite, triggerCreate, control, "ERROR_CODE_TRIGGER_CONTROL_OUTCOME_UNKNOWN"},
			// Neither is the modify's own: 297 before 303.
			{"/orders.v1.OrdersService/ModifyOrder", create, cancel, "ERROR_CODE_ORDER_CANCEL_OUTCOME_UNKNOWN"},
			// Two other services': 43 before 90.
			{ordersWrite, &withdrawv1.ErrorDetail{Code: 90}, &transferv1.ErrorDetail{Code: 43}, transferv1.ErrorCode(43).String()},
			{ordersWrite, &withdrawv1.ErrorDetail{Code: 91}, &transferv1.ErrorDetail{Code: 43}, transferv1.ErrorCode(43).String()},
		} {
			unknownInBothOrders(t, tc.code, tc.procedure, status, connect.CodeUnavailable, tc.code, tc.a, tc.b)
		}
	}
}

// connectService is the service whose codes a call answers with: its proto
// package, and the orders one for the triggers service.
func connectService(procedure string) string {
	pkg := procedure[1:]
	for i := len(pkg) - 1; i >= 0; i-- {
		if pkg[i] == '/' {
			pkg = pkg[:i]
			break
		}
	}
	for i := len(pkg) - 1; i >= 0; i-- {
		if pkg[i] == '.' {
			pkg = pkg[:i]
			break
		}
	}
	if pkg == "triggers.v1" {
		return "orders.v1"
	}
	return pkg
}
