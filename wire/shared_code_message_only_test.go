package wire

import (
	"errors"
	"testing"

	"connectrpc.com/connect"
	sdkerrors "github.com/Fabric-Labs/polyester-sdk-go/errors"
	withdrawv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/chain/withdraw/v1"
	orderv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/orders/v1"
	transferv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/transfer/v1"
	"google.golang.org/protobuf/proto"
)

// The withdraw and internal transfer services define their own
// ERROR_CODE_CAPITAL_VIEW_UNAVAILABLE. Only the orders one is retryable under
// any status: answered by withdraw or transfer, by their typed detail or by
// the code alone in the message, which names no service, it is not retried
// under aborted, failed precondition or resource exhausted.
func TestASharedCodeOfAnotherServiceIsNotRetriedAsTheOrdersOne(t *testing.T) {
	for _, code := range []connect.Code{connect.CodeAborted, connect.CodeFailedPrecondition, connect.CodeResourceExhausted} {
		for name, detail := range map[string]proto.Message{
			"withdraw detail": &withdrawv1.ErrorDetail{Code: withdrawv1.ErrorCode_ERROR_CODE_CAPITAL_VIEW_UNAVAILABLE},
			"transfer detail": &transferv1.ErrorDetail{Code: transferv1.ErrorCode_ERROR_CODE_CAPITAL_VIEW_UNAVAILABLE},
			"message only":    nil,
		} {
			msg := "refused"
			if detail == nil {
				msg = "ERROR_CODE_CAPITAL_VIEW_UNAVAILABLE"
			}
			err := connect.NewError(code, errors.New(msg))
			if detail != nil {
				d, detailErr := connect.NewErrorDetail(detail)
				if detailErr != nil {
					t.Fatal(detailErr)
				}
				err.AddDetail(d)
			}
			if mapped := MapConnectError(err); sdkerrors.IsRetryable(mapped) {
				t.Fatalf("%s answered %s: %T %+v is retryable", name, code, mapped, mapped)
			}
		}
	}
}

// The orders CAPITAL_VIEW_UNAVAILABLE stays retryable from its own typed
// detail, and an orders code no other service defines stays retryable when
// a message names it alone.
func TestTheOrdersRetryableCodesStayRetryable(t *testing.T) {
	typed := connect.NewError(connect.CodeAborted, errors.New("refused"))
	d, err := connect.NewErrorDetail(&orderv1.ErrorDetail{Code: orderv1.ErrorCode_ERROR_CODE_CAPITAL_VIEW_UNAVAILABLE})
	if err != nil {
		t.Fatal(err)
	}
	typed.AddDetail(d)
	if mapped := MapConnectError(typed); !sdkerrors.IsRetryable(mapped) {
		t.Fatalf("orders detail: %T %+v is not retryable", mapped, mapped)
	}
	message := connect.NewError(connect.CodeResourceExhausted, errors.New("ERROR_CODE_BORROW_CAPACITY_UNAVAILABLE"))
	if mapped := MapConnectError(message); !sdkerrors.IsRetryable(mapped) {
		t.Fatalf("message only: %T %+v is not retryable", mapped, mapped)
	}
}

// A shared code that is no orders any-status refusal keeps its reading when
// a message names it alone: ERROR_CODE_RATE_LIMIT_EXCEEDED, which the
// withdraw and internal transfer services define too, stays a retryable rate
// limit under resource exhausted.
func TestASharedRateLimitCodeInAMessageStaysRetryable(t *testing.T) {
	mapped := MapConnectError(connect.NewError(connect.CodeResourceExhausted, errors.New("ERROR_CODE_RATE_LIMIT_EXCEEDED")))
	var rate *sdkerrors.RateLimitError
	if !errors.As(mapped, &rate) || !sdkerrors.IsRetryable(mapped) {
		t.Fatalf("%T %+v: retryable=%v, want a retryable rate limit", mapped, mapped, sdkerrors.IsRetryable(mapped))
	}
}
