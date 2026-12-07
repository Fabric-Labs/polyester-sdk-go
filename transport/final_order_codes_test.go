package transport

import (
	"errors"
	"fmt"
	"testing"

	"connectrpc.com/connect"
	sdkerrors "github.com/Fabric-Labs/polyester-sdk-go/errors"
	orderv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/orders/v1"
	"google.golang.org/protobuf/proto"
)

// finalOrderCodes are the five order codes the contract marks final: each
// has HTTP status 429 and is not retryable.
var finalOrderCodes = []orderv1.ErrorCode{
	orderv1.ErrorCode_ERROR_CODE_ORDER_SEQUENCE_EXHAUSTED,
	orderv1.ErrorCode_ERROR_CODE_TRIGGER_FIRE_LIMIT_REACHED,
	orderv1.ErrorCode_ERROR_CODE_QUICKSWAP_CAPACITY_REACHED,
	orderv1.ErrorCode_ERROR_CODE_ACCOUNT_RESERVATION_LIMIT_REACHED,
	orderv1.ErrorCode_ERROR_CODE_TRIGGER_LIMIT_EXCEEDED,
}

// finalRefusalProblem says how err falls short of the refusal a final order
// code is, or "": an *errors.APIError carrying the code's full name and the
// answer's status, with a known outcome, not retryable.
func finalRefusalProblem(err error, status int, code string) string {
	var api *sdkerrors.APIError
	if !errors.As(err, &api) || api.Code != code || api.Retryable ||
		sdkerrors.MutationOutcomeUnknown(err) || sdkerrors.IsRetryable(err) {
		return fmt.Sprintf("%T code %q unknown=%v retryable=%v, want a definite *errors.APIError carrying %s that is not retryable",
			err, errorCode(err), sdkerrors.MutationOutcomeUnknown(err), sdkerrors.IsRetryable(err), code)
	}
	if sdkerrors.AnswerStatus(err) != status {
		return fmt.Sprintf("status %d, want %d", sdkerrors.AnswerStatus(err), status)
	}
	return ""
}

// The five final order codes are the orders service's refusal, not
// retryable, at every HTTP status, 5xx and 504 included, whenever an orders
// or triggers call answers them: with or without field violations, a
// rateLimit member and rate-limit headers, in either spelling and under
// either JSON content type.
func TestRESTFinalOrderCodeIsARefusalAtEveryStatus(t *testing.T) {
	server := newScriptedServer(t)
	procedures := []string{
		ordersWrite, ordersRead, "/orders.v1.OrdersService/BatchReplaceOrders",
		triggersWrite, triggersRead, "/triggers.v1.TriggersService/CreateTrigger",
	}
	for _, final := range finalOrderCodes {
		name := final.String()[len("ERROR_CODE_"):]
		t.Run(name, func(t *testing.T) {
			cases, failures := 0, 0
			for _, procedure := range procedures {
				for _, status := range classStatuses {
					for _, code := range []string{name, final.String()} {
						for _, contentType := range []string{"application/problem+json", "application/json"} {
							for _, violations := range []bool{false, true} {
								for _, rateLimit := range []bool{false, true} {
									cases++
									answer := scriptedAnswer{status: status, contentType: contentType, body: restProblem(status, code, violations, rateLimit)}
									if rateLimit {
										answer.headers = rateLimitHeaders
									}
									problem := finalRefusalProblem(server.call(t, procedure, answer), status, final.String())
									if problem == "" {
										continue
									}
									failures++
									if failures <= 8 {
										t.Errorf("%s %d %s (%s, violations=%v, rate limit=%v): %s", procedure, status, code, contentType, violations, rateLimit, problem)
									}
								}
							}
						}
					}
				}
			}
			if failures > 0 {
				t.Errorf("%d of %d answers did not read as a refusal that is not retryable", failures, cases)
			}
		})
	}
}

// From a service that does not define them the same names are unrecognised:
// an unknown outcome at every 5xx, and at a 4xx a refusal that is not
// retryable. They are never retryable.
func TestRESTFinalOrderCodeFromAnotherServiceIsUnrecognised(t *testing.T) {
	server := newScriptedServer(t)
	for _, final := range finalOrderCodes {
		name := final.String()[len("ERROR_CODE_"):]
		for _, procedure := range []string{withdrawWrite, transferWrite, claimsWrite, swapWrite, aiWrite, strategiesWrite, alertsWrite, ledgerRead, feesRead} {
			for _, status := range classStatuses {
				for _, violations := range []bool{false, true} {
					err := server.call(t, procedure, scriptedAnswer{status: status, contentType: "application/problem+json", body: restProblem(status, name, violations, false)})
					unknown, retryable := sdkerrors.MutationOutcomeUnknown(err), sdkerrors.IsRetryable(err)
					if want := status >= 500; unknown != want || retryable {
						t.Errorf("%s %d %s (violations=%v): %T %+v unknown=%v retryable=%v, want unknown=%v and not retryable",
							procedure, status, name, violations, err, err, unknown, retryable, want)
					}
				}
			}
		}
	}
}

// Over ConnectRPC, end to end: a typed orders detail carrying a final order
// code is the same refusal under every ConnectRPC code and at every HTTP
// status the answer can have, 504 included, with or without its own
// rate_limit hint and violations. Both transports read it the same.
func TestConnectFinalOrderCodeIsARefusalAtEveryStatus(t *testing.T) {
	server := newScriptedServer(t)
	for _, final := range finalOrderCodes {
		t.Run(final.String(), func(t *testing.T) {
			plain := &orderv1.ErrorDetail{Code: final}
			hinted := proto.Clone(plain).(*orderv1.ErrorDetail)
			hinted.RateLimit = rateLimitHintDetail(1500)
			hinted.Violations = []*orderv1.FieldViolation{{FieldPath: "price", RuleId: "required", Message: "price is required"}}
			cases, failures := 0, 0
			for _, status := range classStatuses {
				for code := connect.CodeCanceled; code <= connect.CodeUnauthenticated; code++ {
					for _, detail := range []*orderv1.ErrorDetail{plain, hinted} {
						cases++
						err := server.call(t, ordersWrite, scriptedAnswer{
							status: status, contentType: "application/json", body: connectErrorBody(t, code, detail), headers: rateLimitHeaders,
						})
						problem := finalRefusalProblem(err, status, final.String())
						if problem == "" {
							continue
						}
						failures++
						if failures <= 8 {
							t.Errorf("%d %s: %s", status, code, problem)
						}
					}
				}
			}
			if failures > 0 {
				t.Errorf("%d of %d answers did not read as a refusal that is not retryable", failures, cases)
			}
		})
	}
}

// The generic set still comes first: a ConnectRPC error body that carries a
// generic code beside a final order code is an unknown outcome at every
// HTTP status, whichever detail is first.
func TestGenericCodeIsReadBeforeAFinalOrderCode(t *testing.T) {
	server := newScriptedServer(t)
	generic := &orderv1.ErrorDetail{Code: orderv1.ErrorCode_ERROR_CODE_UPSTREAM_ERROR}
	for _, final := range finalOrderCodes {
		for _, status := range classStatuses {
			for _, details := range [][]proto.Message{{generic, &orderv1.ErrorDetail{Code: final}}, {&orderv1.ErrorDetail{Code: final}, generic}} {
				err := server.call(t, ordersWrite, scriptedAnswer{
					status: status, contentType: "application/json", body: connectErrorBody(t, connect.CodeResourceExhausted, details...),
				})
				if problem, _ := genericUnknownProblem(err, status, "UPSTREAM_ERROR"); problem != "" {
					t.Errorf("%d %s beside the generic code: %s", status, final, problem)
				}
			}
		}
	}
}
