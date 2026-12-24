package transport

import (
	"errors"
	"testing"

	sdkerrors "github.com/Fabric-Labs/polyester-sdk-go/errors"
	withdrawv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/chain/withdraw/v1"
	ratelimitv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/polyester/ratelimit/v1"
	transferv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/transfer/v1"
	"google.golang.org/protobuf/proto"
)

const autoWithdrawWrite = "/chain.withdraw.v1.AutoWithdrawService/SetAutoWithdrawRule"

// A withdrawal or internal transfer whose time limit passed before it was
// committed moved no funds in this attempt: a refusal to send again with the
// same request and idempotency key, the same error over ConnectRPC
// (deadline_exceeded, HTTP 504) and REST (HTTP 503).
func TestLateWithdrawalOrTransferIsRetriedWithTheSameRequest(t *testing.T) {
	const message = "request time limit passed; send the request again"
	for _, tc := range []struct {
		procedure string
		detail    proto.Message
	}{
		{withdrawWrite, &withdrawv1.ErrorDetail{Code: withdrawv1.ErrorCode_ERROR_CODE_REQUEST_DEADLINE_EXCEEDED}},
		{autoWithdrawWrite, &withdrawv1.ErrorDetail{Code: withdrawv1.ErrorCode_ERROR_CODE_REQUEST_DEADLINE_EXCEEDED}},
		{transferWrite, &transferv1.ErrorDetail{Code: transferv1.ErrorCode_ERROR_CODE_REQUEST_DEADLINE_EXCEEDED}},
	} {
		for shape, err := range map[string]error{
			"connect": callProcedureAgainst(t, tc.procedure, 504, "application/json", connectBody(t, "deadline_exceeded", message, tc.detail)),
			"rest":    callProcedureAgainst(t, tc.procedure, 503, "application/problem+json", `{"status":503,"code":"REQUEST_DEADLINE_EXCEEDED","detail":"`+message+`"}`),
		} {
			t.Run(tc.procedure+"/"+shape, func(t *testing.T) {
				var api *sdkerrors.APIError
				if !errors.As(err, &api) || api.Code != sdkerrors.CodeRequestDeadlineExceeded || api.Msg != message {
					t.Fatalf("got %T %+v", err, err)
				}
				if got := classifiedAs(t, err); got != restRetryLater {
					t.Fatalf("reads %v", got)
				}
				if !sdkerrors.IsRequestDeadlineExceeded(err) {
					t.Fatal("IsRequestDeadlineExceeded = false")
				}
			})
		}
	}
}

// Nothing else about a 504 changes: an answer that does not carry the
// answering service's own detail with this code, or that also names an unknown
// outcome, stays an unknown outcome.
func TestOther504AnswersStayUnknown(t *testing.T) {
	late := &withdrawv1.ErrorDetail{Code: withdrawv1.ErrorCode_ERROR_CODE_REQUEST_DEADLINE_EXCEEDED}
	for name, err := range map[string]error{
		"no detail":            callProcedureAgainst(t, withdrawWrite, 504, "application/json", `{"code":"deadline_exceeded","message":"REQUEST_DEADLINE_EXCEEDED"}`),
		"problem":              problemAt(t, withdrawWrite, 504, "REQUEST_DEADLINE_EXCEEDED"),
		"another withdraw":     callProcedureAgainst(t, withdrawWrite, 504, "application/json", connectBody(t, "deadline_exceeded", "late", &withdrawv1.ErrorDetail{Code: withdrawv1.ErrorCode_ERROR_CODE_INSUFFICIENT_FUNDS})),
		"a code not named yet": callProcedureAgainst(t, withdrawWrite, 504, "application/json", connectBody(t, "deadline_exceeded", "late", &withdrawv1.ErrorDetail{Code: 9999})),
		"a rate-limit detail":  callProcedureAgainst(t, withdrawWrite, 504, "application/json", connectBody(t, "deadline_exceeded", "late", &ratelimitv1.RateLimitDetail{OperationId: "x"})),
		"an unknown outcome":   callProcedureAgainst(t, withdrawWrite, 504, "application/json", connectBody(t, "deadline_exceeded", "ORDER_CREATE_OUTCOME_UNKNOWN", late)),
	} {
		if got := classifiedAs(t, err); got != restUnknown {
			t.Errorf("%s: %T %+v reads %v", name, err, err, got)
		}
	}
}
