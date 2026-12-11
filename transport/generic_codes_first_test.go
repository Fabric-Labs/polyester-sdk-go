package transport

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"

	"buf.build/gen/go/bufbuild/protovalidate/protocolbuffers/go/buf/validate"
	"connectrpc.com/connect"
	sdkerrors "github.com/Fabric-Labs/polyester-sdk-go/errors"
	aiv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/ai/v1"
	alertsv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/alerts/v1"
	authv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/auth/v1"
	withdrawv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/chain/withdraw/v1"
	claimsv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/claims/v1"
	marketoverviewv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/marketoverview/v1"
	notificationsv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/notifications/v1"
	orderv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/orders/v1"
	ratelimitv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/polyester/ratelimit/v1"
	strategiesv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/strategies/v1"
	quickswapv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/swap/quickswap/v1"
	swapv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/swap/v1"
	transferv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/transfer/v1"
	_ "github.com/Fabric-Labs/polyester-sdk-go/gen/triggers/v1"
	"github.com/Fabric-Labs/polyester-sdk-go/internal/hardening"
	"github.com/Fabric-Labs/polyester-sdk-go/wire"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/reflect/protoregistry"
	"google.golang.org/protobuf/types/known/emptypb"
)

// scriptedAnswer is the HTTP answer a scriptedServer gives its next call.
type scriptedAnswer struct {
	status      int
	contentType string
	body        string
	headers     map[string]string
}

// scriptedServer answers every call with the answer last set, so one server
// serves a whole table.
type scriptedServer struct {
	url     string
	factory *Factory
	mu      sync.Mutex
	answer  scriptedAnswer
}

func newScriptedServer(t *testing.T) *scriptedServer {
	t.Helper()
	s := &scriptedServer{}
	srv := hardening.NewTestServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		s.mu.Lock()
		answer := s.answer
		s.mu.Unlock()
		w.Header().Set("Content-Type", answer.contentType)
		for name, value := range answer.headers {
			w.Header().Set(name, value)
		}
		w.WriteHeader(answer.status)
		_, _ = w.Write([]byte(answer.body))
	}))
	t.Cleanup(srv.Close)
	cfg := DefaultConfig()
	cfg.APIURL = srv.URL
	s.url, s.factory = srv.URL, NewFactory(cfg, nil, nil)
	return s
}

// call calls procedure, which the server answers with answer, and returns
// the mapped error.
func (s *scriptedServer) call(t *testing.T, procedure string, answer scriptedAnswer) error {
	t.Helper()
	s.mu.Lock()
	s.answer = answer
	s.mu.Unlock()
	client := connect.NewClient[emptypb.Empty, emptypb.Empty](s.factory.HTTP, s.url+procedure, s.factory.ConnectOptions(false)...)
	_, err := client.CallUnary(context.Background(), connect.NewRequest(&emptypb.Empty{}))
	if err == nil {
		t.Fatalf("%s answered %d: expected an error", procedure, answer.status)
	}
	return MapError(err)
}

// classStatuses are the HTTP statuses the generic set is proven under.
var classStatuses = []int{400, 401, 403, 404, 409, 422, 429, 500, 501, 502, 503, 504}

// genericNames are the names a generic code can have; which service reads
// which as generic is the wire package's table, read through ClassifyCode.
var genericNames = []string{"UPSTREAM_ERROR", "UNAVAILABLE", "INTERNAL_ERROR", "SERVICE_UNAVAILABLE"}

// genericCodesOf returns the generic codes of the service procedure names.
func genericCodesOf(procedure string) []string {
	var codes []string
	for _, name := range genericNames {
		if pkg, defined := wire.RESTCodeService(procedure, name); defined &&
			wire.ClassifyCode(pkg, name, connect.CodeFailedPrecondition) == wire.CodeOutcomeUnknown {
			codes = append(codes, name)
		}
	}
	return codes
}

// restProblem is a REST problem body carrying code, with or without field
// violations and a rateLimit member.
func restProblem(status int, code string, violations, rateLimit bool) string {
	problem := map[string]any{"status": status, "code": code, "title": "Refused", "detail": "refused"}
	if violations {
		problem["violations"] = []map[string]string{{"fieldPath": "price", "ruleId": "required", "message": "price is required"}}
	}
	if rateLimit {
		problem["rateLimit"] = map[string]string{"reason": "QUOTA_EXCEEDED", "retryAfterMs": "1500", "scope": "ACCOUNT"}
	}
	body, err := json.Marshal(problem)
	if err != nil {
		panic(err)
	}
	return string(body)
}

var rateLimitHeaders = map[string]string{"Retry-After": "2", "Retry-After-Ms": "1500", "X-RateLimit-Remaining": "0"}

// genericUnknownProblem says how err falls short of the unknown outcome a
// generic code is, or "": never retryable, and, except at a 504 (which reads
// as every 504 does), an *errors.ServerError that says so and keeps the code
// and the status. decided reports the worse failure: the answer read as a
// refusal or a retry.
func genericUnknownProblem(err error, status int, name string) (problem string, decided bool) {
	if !sdkerrors.MutationOutcomeUnknown(err) || sdkerrors.IsRetryable(err) {
		return fmt.Sprintf("%T code %q unknown=%v retryable=%v, want an unknown outcome that is not retryable",
			err, errorCode(err), sdkerrors.MutationOutcomeUnknown(err), sdkerrors.IsRetryable(err)), true
	}
	if status == http.StatusGatewayTimeout {
		return "", false
	}
	var server *sdkerrors.ServerError
	if !errors.As(err, &server) || !server.OutcomeUnknown || !strings.HasSuffix(server.Code, name) {
		return fmt.Sprintf("%T %+v, want an *errors.ServerError with OutcomeUnknown carrying %s", err, err, name), false
	}
	if sdkerrors.AnswerStatus(err) != status {
		return fmt.Sprintf("status %d, want %d", sdkerrors.AnswerStatus(err), status), false
	}
	return "", false
}

// genericTally counts a table's answers that did not read as the unknown
// outcome a generic code is, and reports the first few.
type genericTally struct{ cases, decided, unflagged int }

func (c *genericTally) check(t *testing.T, err error, status int, name, label string) {
	t.Helper()
	c.cases++
	problem, decided := genericUnknownProblem(err, status, name)
	switch {
	case problem == "":
		return
	case decided:
		c.decided++
		if c.decided <= 6 {
			t.Errorf("%s: %s", label, problem)
		}
	default:
		c.unflagged++
		if c.unflagged <= 2 {
			t.Errorf("%s: %s", label, problem)
		}
	}
}

func (c *genericTally) report(t *testing.T) {
	t.Helper()
	if c.decided+c.unflagged > 0 {
		t.Errorf("of %d answers, %d read as a refusal or a retry, and %d more as an unknown outcome that does not say OutcomeUnknown", c.cases, c.decided, c.unflagged)
	}
}

// The generic set over REST, as a class. A generic code of the service the request path
// names is an unknown outcome and never retryable at every status, with or
// without field violations, a rateLimit member and rate-limit headers, in
// either spelling and under either JSON content type.
func TestRESTGenericCodeIsAnUnknownOutcomeBeforeEveryShortcut(t *testing.T) {
	server := newScriptedServer(t)
	writes := []string{
		ordersWrite,
		"/orders.v1.OrdersService/BatchReplaceOrders",
		triggersWrite,
		"/triggers.v1.TriggersService/CreateTrigger",
		withdrawWrite,
		"/chain.withdraw.v1.AutoWithdrawService/SetAutoWithdrawRule",
		transferWrite,
		"/transfer.v1.InternalTransferService/BatchCreateInternalTransfers",
		"/transfer.v1.DustConversionService/CreateDustConversion",
		claimsWrite,
		swapWrite,
		"/swap.v1.SwapService/CreateSwap",
		aiWrite,
		strategiesWrite,
	}
	pairs := 0
	for _, procedure := range writes {
		for _, name := range genericCodesOf(procedure) {
			pairs++
			t.Run(procedure+"/"+name, func(t *testing.T) {
				var tally genericTally
				for _, status := range classStatuses {
					for _, code := range []string{name, "ERROR_CODE_" + name} {
						for _, contentType := range []string{"application/problem+json", "application/json"} {
							for _, violations := range []bool{false, true} {
								for _, rateLimit := range []bool{false, true} {
									answer := scriptedAnswer{status: status, contentType: contentType, body: restProblem(status, code, violations, rateLimit)}
									if rateLimit {
										answer.headers = rateLimitHeaders
									}
									tally.check(t, server.call(t, procedure, answer), status, name,
										fmt.Sprintf("%d %s (%s, violations=%v, rate limit=%v)", status, code, contentType, violations, rateLimit))
								}
							}
						}
					}
				}
				tally.report(t)
			})
		}
	}
	// orders and triggers 3 each on 2 paths, withdraw 2 on 2, transfer 2 on
	// 3, claims 1, swap 1 on 2, assistant 1, strategies 1.
	if pairs != 27 {
		t.Fatalf("%d path and code pairs, want 27", pairs)
	}
}

// genericProcedures lists every procedure of every service whose package
// has generic codes, reads included: the code is generic on any call.
func genericProcedures(t *testing.T) []string {
	t.Helper()
	var procedures []string
	for _, pkg := range []string{"orders.v1", "triggers.v1", "chain.withdraw.v1", "transfer.v1", "claims.v1", "swap.v1", "ai.v1", "strategies.v1"} {
		found := 0
		protoregistry.GlobalFiles.RangeFilesByPackage(protoreflect.FullName(pkg), func(file protoreflect.FileDescriptor) bool {
			for i := range file.Services().Len() {
				service := file.Services().Get(i)
				for j := range service.Methods().Len() {
					procedures = append(procedures, fmt.Sprintf("/%s/%s", service.FullName(), service.Methods().Get(j).Name()))
					found++
				}
			}
			return true
		})
		if found == 0 {
			t.Fatalf("no procedure found for %s", pkg)
		}
	}
	return procedures
}

// The same on every procedure of those services, for the answers that read
// otherwise before: with violations, at 401 and 403, at 501, and as a rate
// refusal.
func TestRESTGenericCodeIsAnUnknownOutcomeOnEveryProcedure(t *testing.T) {
	server := newScriptedServer(t)
	calls, failures := 0, 0
	for _, procedure := range genericProcedures(t) {
		codes := genericCodesOf(procedure)
		if len(codes) == 0 {
			t.Fatalf("%s: its service has no generic code", procedure)
		}
		for _, name := range codes {
			for _, tc := range []struct {
				status                int
				violations, rateLimit bool
			}{
				{http.StatusBadRequest, true, false},
				{http.StatusUnauthorized, false, false},
				{http.StatusForbidden, true, false},
				{http.StatusTooManyRequests, false, true},
				{http.StatusInternalServerError, true, false},
				{http.StatusNotImplemented, false, false},
			} {
				calls++
				answer := scriptedAnswer{status: tc.status, contentType: "application/problem+json", body: restProblem(tc.status, name, tc.violations, tc.rateLimit)}
				if tc.rateLimit {
					answer.headers = rateLimitHeaders
				}
				if problem, _ := genericUnknownProblem(server.call(t, procedure, answer), tc.status, name); problem != "" {
					failures++
					if failures <= 12 {
						t.Errorf("%s %d %s (violations=%v, rate limit=%v): %s", procedure, tc.status, name, tc.violations, tc.rateLimit, problem)
					}
				}
			}
		}
	}
	if failures > 0 {
		t.Errorf("%d of %d answers did not read as an unknown outcome", failures, calls)
	}
	if calls < 600 {
		t.Fatalf("only %d calls made", calls)
	}
}

// genericConnectDetails are the typed details that carry a generic code, one
// per service and code.
func genericConnectDetails() map[string]proto.Message {
	return map[string]proto.Message{
		"orders/UPSTREAM_ERROR":          &orderv1.ErrorDetail{Code: orderv1.ErrorCode_ERROR_CODE_UPSTREAM_ERROR},
		"orders/UNAVAILABLE":             &orderv1.ErrorDetail{Code: orderv1.ErrorCode_ERROR_CODE_UNAVAILABLE},
		"orders/INTERNAL_ERROR":          &orderv1.ErrorDetail{Code: orderv1.ErrorCode_ERROR_CODE_INTERNAL_ERROR},
		"withdraw/SERVICE_UNAVAILABLE":   &withdrawv1.ErrorDetail{Code: withdrawv1.ErrorCode_ERROR_CODE_SERVICE_UNAVAILABLE},
		"withdraw/INTERNAL_ERROR":        &withdrawv1.ErrorDetail{Code: withdrawv1.ErrorCode_ERROR_CODE_INTERNAL_ERROR},
		"transfer/SERVICE_UNAVAILABLE":   &transferv1.ErrorDetail{Code: transferv1.ErrorCode_ERROR_CODE_SERVICE_UNAVAILABLE},
		"transfer/INTERNAL_ERROR":        &transferv1.ErrorDetail{Code: transferv1.ErrorCode_ERROR_CODE_INTERNAL_ERROR},
		"claims/INTERNAL_ERROR":          &claimsv1.ErrorDetail{Code: claimsv1.ErrorCode_ERROR_CODE_INTERNAL_ERROR},
		"swap/SERVICE_UNAVAILABLE":       &swapv1.ErrorDetail{Code: swapv1.ErrorCode_SERVICE_UNAVAILABLE},
		"ai/SERVICE_UNAVAILABLE":         &aiv1.ErrorDetail{Code: aiv1.ErrorCode_SERVICE_UNAVAILABLE},
		"strategies/SERVICE_UNAVAILABLE": &strategiesv1.ErrorDetail{Code: strategiesv1.ErrorCode_SERVICE_UNAVAILABLE},
		"alerts/SERVICE_UNAVAILABLE":     &alertsv1.ErrorDetail{Code: alertsv1.ErrorCode_SERVICE_UNAVAILABLE},
	}
}

// connectErrorBody is a ConnectRPC error body: its code, a message and the
// typed details, in order.
func connectErrorBody(t *testing.T, code connect.Code, details ...proto.Message) string {
	t.Helper()
	type wireDetail struct {
		Type  string `json:"type"`
		Value string `json:"value"`
	}
	body := struct {
		Code    string       `json:"code"`
		Message string       `json:"message"`
		Details []wireDetail `json:"details"`
	}{Code: code.String(), Message: "refused"}
	for _, detail := range details {
		encoded, err := proto.Marshal(detail)
		if err != nil {
			t.Fatal(err)
		}
		body.Details = append(body.Details, wireDetail{
			Type:  string(detail.ProtoReflect().Descriptor().FullName()),
			Value: base64.RawStdEncoding.EncodeToString(encoded),
		})
	}
	raw, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func rateLimitHintDetail(retryAfterMs uint64) *ratelimitv1.RateLimitDetail {
	return &ratelimitv1.RateLimitDetail{Reason: ratelimitv1.FailureReason(1), RetryAfterMs: &retryAfterMs}
}

// The generic set over ConnectRPC, end to end. A ConnectRPC error whose typed detail
// carries a generic code is an unknown outcome and never retryable under
// every ConnectRPC code and at every HTTP status the answer can have, with
// or without a rate_limit detail, request violations and rate-limit headers,
// before or after it. Both transports read it the same.
func TestConnectGenericCodeIsAnUnknownOutcomeAtEveryStatus(t *testing.T) {
	server := newScriptedServer(t)
	hint := rateLimitHintDetail(1500)
	rule, message := "required", "price is required"
	violations := &validate.Violations{Violations: []*validate.Violation{{RuleId: &rule, Message: &message}}}
	for name, generic := range genericConnectDetails() {
		t.Run(name, func(t *testing.T) {
			wantCode := name[strings.IndexByte(name, '/')+1:]
			arrangements := []struct {
				name    string
				details []proto.Message
				headers map[string]string
			}{
				{"alone", []proto.Message{generic}, nil},
				{"a rate_limit detail and violations first", []proto.Message{hint, violations, generic}, rateLimitHeaders},
				{"a rate_limit detail and violations after", []proto.Message{generic, violations, hint}, rateLimitHeaders},
			}
			if order, ok := generic.(*orderv1.ErrorDetail); ok {
				hinted := proto.Clone(order).(*orderv1.ErrorDetail)
				hinted.RateLimit = hint
				hinted.Violations = []*orderv1.FieldViolation{{FieldPath: "price", RuleId: "required", Message: "price is required"}}
				arrangements = append(arrangements, struct {
					name    string
					details []proto.Message
					headers map[string]string
				}{"its own rate_limit and violations", []proto.Message{hinted}, nil})
			}
			var tally genericTally
			for _, status := range classStatuses {
				for code := connect.CodeCanceled; code <= connect.CodeUnauthenticated; code++ {
					for _, arrangement := range arrangements {
						err := server.call(t, ordersWrite, scriptedAnswer{
							status: status, contentType: "application/json",
							body: connectErrorBody(t, code, arrangement.details...), headers: arrangement.headers,
						})
						tally.check(t, err, status, wantCode, fmt.Sprintf("%d %s, %s", status, code, arrangement.name))
					}
				}
			}
			tally.report(t)
		})
	}
}

// Claims CONFLICT over REST: it ("Retry the request.") is retryable only at
// 409, its own status, in either spelling. The same name from internal
// transfers or withdraw is never retryable, and from a service that does not
// define it it is unrecognised.
func TestRESTClaimsConflictIsRetryableOnlyAt409(t *testing.T) {
	server := newScriptedServer(t)
	for _, status := range classStatuses {
		for _, code := range []string{"CONFLICT", "ERROR_CODE_CONFLICT"} {
			answer := scriptedAnswer{status: status, contentType: "application/problem+json", body: restProblem(status, code, false, false)}
			err := server.call(t, claimsWrite, answer)
			if got, want := sdkerrors.IsRetryable(err), status == http.StatusConflict; got != want {
				t.Errorf("claims %d %s: %T %+v retryable=%v, want %v", status, code, err, err, got, want)
			}
			if status == http.StatusConflict {
				var api *sdkerrors.APIError
				if !errors.As(err, &api) || !api.Retryable || api.Code != "ERROR_CODE_CONFLICT" || sdkerrors.MutationOutcomeUnknown(err) {
					t.Errorf("claims 409 %s: %T %+v", code, err, err)
				}
			}
			for _, other := range []string{transferWrite, withdrawWrite, ordersWrite, swapWrite} {
				if err := server.call(t, other, answer); sdkerrors.IsRetryable(err) {
					t.Errorf("%s %d %s: %T %+v is retryable", other, status, code, err, err)
				}
			}
		}
	}
}

// A recognised code answered 409, as a version or ID mismatch is, is the
// server's refusal and not retryable on a call of the service that defines
// it, for the services whose codes only a typed detail named before: the
// assistant, swap, QuickSwap, strategies, notifications, market overview and
// profile services. The generic set is read before it.
func TestRESTRecognisedCodeAnswered409IsADefiniteRefusal(t *testing.T) {
	server := newScriptedServer(t)
	checked := 0
	for _, service := range []struct {
		procedure string
		codes     map[int32]string
	}{
		{aiWrite, aiv1.ErrorCode_name},
		{swapWrite, swapv1.ErrorCode_name},
		{quickSwapWrite, quickswapv1.ErrorCode_name},
		{strategiesWrite, strategiesv1.ErrorCode_name},
		{"/strategies.v1.StrategiesService/ResumeBot", strategiesv1.ErrorCode_name},
		{notificationsRPC, notificationsv1.ErrorCode_name},
		{overviewRead, marketoverviewv1.ErrorCode_name},
		{"/auth.v1.AuthService/Me", authv1.ProfileErrorCode_name},
	} {
		for number, full := range service.codes {
			if number == 0 {
				continue
			}
			name := strings.TrimPrefix(full, "ERROR_CODE_")
			pkg, defined := wire.RESTCodeService(service.procedure, name)
			if !defined {
				t.Fatalf("%s does not define %s", service.procedure, name)
			}
			err := server.call(t, service.procedure, scriptedAnswer{
				status: http.StatusConflict, contentType: "application/problem+json", body: restProblem(http.StatusConflict, name, false, false),
			})
			checked++
			if wire.IsGenericOutcomeUnknownCode(pkg, name) {
				if problem, _ := genericUnknownProblem(err, http.StatusConflict, name); problem != "" {
					t.Errorf("%s 409 %s: %s", service.procedure, name, problem)
				}
				continue
			}
			var api *sdkerrors.APIError
			if !errors.As(err, &api) || !strings.HasSuffix(api.Code, name) || api.Retryable ||
				sdkerrors.MutationOutcomeUnknown(err) || sdkerrors.IsRetryable(err) {
				t.Errorf("%s 409 %s: %T %+v unknown=%v retryable=%v, want a definite *errors.APIError that is not retryable",
					service.procedure, name, err, err, sdkerrors.MutationOutcomeUnknown(err), sdkerrors.IsRetryable(err))
			}
		}
	}
	if checked < 150 {
		t.Fatalf("only %d codes checked", checked)
	}
}

// A price alert's SERVICE_UNAVAILABLE in a REST problem is an unknown
// outcome at every status, and keeps the alerts.v1 name it has, so
// errors.AlertErrorCode still reads it.
func TestRESTAlertsServiceUnavailableKeepsItsAlertCode(t *testing.T) {
	server := newScriptedServer(t)
	for _, status := range classStatuses {
		if status == http.StatusGatewayTimeout {
			continue
		}
		answer := scriptedAnswer{status: status, contentType: "application/problem+json", body: restProblem(status, "SERVICE_UNAVAILABLE", false, false)}
		err := server.call(t, "/alerts.v1.PriceAlertService/CreateAlert", answer)
		if !sdkerrors.MutationOutcomeUnknown(err) || sdkerrors.IsRetryable(err) {
			t.Errorf("%d: %T %+v, want an unknown outcome that is not retryable", status, err, err)
		}
		if got := sdkerrors.AlertErrorCode(err); got != sdkerrors.AlertCodeServiceUnavailable {
			t.Errorf("%d: AlertErrorCode = %q, want %q (%T %+v)", status, got, sdkerrors.AlertCodeServiceUnavailable, err, err)
		}
	}
}
