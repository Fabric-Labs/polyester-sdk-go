package transport

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"testing"

	sdkerrors "github.com/Fabric-Labs/polyester-sdk-go/errors"
	orderv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/orders/v1"
	ratelimitv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/polyester/ratelimit/v1"
	"google.golang.org/protobuf/proto"
)

// connectBody is a ConnectRPC error body with one typed detail.
func connectBody(t *testing.T, code, message string, detail proto.Message) string {
	t.Helper()
	value, err := proto.Marshal(detail)
	if err != nil {
		t.Fatal(err)
	}
	body, err := json.Marshal(map[string]any{
		"code": code, "message": message,
		"details": []map[string]string{{
			"type":  string(detail.ProtoReflect().Descriptor().FullName()),
			"value": base64.StdEncoding.EncodeToString(value),
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	return string(body)
}

// The rate limiter could not decide: the contract says that proves neither
// that the write failed nor that it succeeded, on either transport.
func TestRateLimitAuthorityFailureIsAnUnknownOutcome(t *testing.T) {
	for name, answer := range map[string][2]string{
		"rest": {"application/problem+json", `{"code":"RATE_LIMIT_AUTHORITY_UNAVAILABLE","status":503,"detail":"Rate limit authority unavailable","rateLimit":{"reason":"AUTHORITY_UNAVAILABLE"}}`},
		"connect": {"application/json", connectBody(t, "unavailable", "rate limit authority unavailable", &ratelimitv1.RateLimitDetail{
			Reason: ratelimitv1.FailureReason_AUTHORITY_UNAVAILABLE, OperationId: "orders.create",
		})},
	} {
		t.Run(name, func(t *testing.T) {
			err := callOrdersAgainst(t, 503, answer[0], answer[1], map[string]string{"Retry-After": "5"})
			var server *sdkerrors.ServerError
			if !errors.As(err, &server) {
				t.Fatalf("got %T %+v", err, err)
			}
			if server.Code != "RATE_LIMIT_AUTHORITY_UNAVAILABLE" || server.Status != 503 || server.RetryAfter == nil || *server.RetryAfter != 5 {
				t.Fatalf("got %+v", server)
			}
			if got := classifiedAs(t, err); got != restUnknown {
				t.Fatalf("reads %v", got)
			}
		})
	}
}

// ATTACHED_RISK_NOT_SUPPORTED is the same not-implemented refusal on both
// transports, and keeps its code.
func TestUnsupportedAttachedRiskIsNotImplemented(t *testing.T) {
	for name, answer := range map[string][2]string{
		"rest": {"application/problem+json", `{"code":"ATTACHED_RISK_NOT_SUPPORTED","status":501,"detail":"Nothing changed."}`},
		"connect": {"application/json", connectBody(t, "unimplemented", "Nothing changed.", &orderv1.ErrorDetail{
			Code: orderv1.ErrorCode_ERROR_CODE_ATTACHED_RISK_NOT_SUPPORTED,
		})},
	} {
		t.Run(name, func(t *testing.T) {
			err := callOrdersAgainst(t, 501, answer[0], answer[1])
			var notImplemented *sdkerrors.NotImplementedError
			if !errors.As(err, &notImplemented) {
				t.Fatalf("got %T %+v", err, err)
			}
			if notImplemented.Code != "ERROR_CODE_ATTACHED_RISK_NOT_SUPPORTED" || notImplemented.Msg != "Nothing changed." || notImplemented.Status != 501 {
				t.Fatalf("got %+v", notImplemented)
			}
			if got := classifiedAs(t, err); got != restDefinite {
				t.Fatalf("reads %v", got)
			}
		})
	}
	// A code that says to retry keeps saying so whatever ConnectRPC code
	// carries it.
	err := callOrdersAgainst(t, 501, "application/json", connectBody(t, "unimplemented", "repairing", &orderv1.ErrorDetail{
		Code: orderv1.ErrorCode_ERROR_CODE_ACCOUNT_REPAIRING,
	}))
	if got := classifiedAs(t, err); got != restRetryLater {
		t.Fatalf("%T reads %v", err, got)
	}
}
