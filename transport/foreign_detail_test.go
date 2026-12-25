package transport

import (
	"errors"
	"testing"

	"connectrpc.com/connect"
	sdkerrors "github.com/Fabric-Labs/polyester-sdk-go/errors"
	alertsv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/alerts/v1"
	authv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/auth/v1"
	withdrawv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/chain/withdraw/v1"
	claimsv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/claims/v1"
	ledgerrdv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/ledger/read/v1"
	marketdatav1 "github.com/Fabric-Labs/polyester-sdk-go/gen/marketdata/v1"
	orderbookv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/orderbook/v1"
	orderv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/orders/v1"
	ratelimitv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/polyester/ratelimit/v1"
	swapv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/swap/v1"
	transferv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/transfer/v1"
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

// Beside a detail that speaks for the call, another service's is passed over,
// in either order: the called service's own refusal, and an authentication or
// rate-limit detail, which every service answers. A detail this SDK does not
// decode is another service's by its type name.
func TestADetailThatSpeaksForTheCallDecides(t *testing.T) {
	foreign := &ledgerrdv1.ErrorDetail{Code: ledgerrdv1.ErrorCode_ERROR_CODE_NOT_FOUND}
	delay := uint64(1500)
	for name, tc := range map[string]struct {
		connect connect.Code
		detail  proto.Message
		want    restOutcome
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
		for _, details := range [][]proto.Message{{tc.detail}, {tc.detail, foreign}, {foreign, tc.detail}} {
			err := callProcedureAgainst(t, ordersWrite, status, "application/json", connectErrorBody(t, tc.connect, details...))
			if got := classifiedAs(t, err); got != tc.want {
				t.Errorf("%s with %d details: %T %+v reads %v, want %v", name, len(details), err, err, got, tc.want)
			}
		}
	}
	newer := `{"code":"not_found","message":"no such row","details":[{"type":"newer.v1.ErrorDetail","value":"CAU"}]}`
	if err := callProcedureAgainst(t, ordersWrite, 404, "application/json", newer); classifiedAs(t, err) != restUnknown {
		t.Errorf("a detail of a service this SDK does not know: %T %+v reads %v", err, err, classifiedAs(t, err))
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
