package transport

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"testing"

	"google.golang.org/protobuf/proto"

	sdkerrors "github.com/Fabric-Labs/polyester-sdk-go/errors"
	orderv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/orders/v1"
)

// REQUEST_TIMESTAMP_AHEAD refuses only this attempt: an *errors.APIError,
// retryable, never an unknown outcome, carrying what decided as
// DeadlineHorizon over REST (the problem's deadlineHorizon) and ConnectRPC
// (the orders ErrorDetail's deadline_horizon) alike.
func TestRequestTimestampAheadCarriesItsDeadlineHorizon(t *testing.T) {
	want := sdkerrors.DeadlineHorizon{ServerTimeMs: 1765090000000, DeadlineMs: 1765090061011, MaxDeadlineAheadMs: 61001}
	rest, _ := json.Marshal(map[string]any{
		"code": "REQUEST_TIMESTAMP_AHEAD", "status": 400, "detail": "The request's deadline is more than 61001 ms ahead of the exchange clock.",
		"deadlineHorizon": map[string]any{"serverTimeMs": "1765090000000", "deadlineMs": "1765090061011", "maxDeadlineAheadMs": 61001},
	})
	detail, _ := proto.Marshal(&orderv1.ErrorDetail{
		Code: orderv1.ErrorCode_ERROR_CODE_REQUEST_TIMESTAMP_AHEAD,
		DeadlineHorizon: &orderv1.DeadlineHorizon{
			ServerTimeMs: want.ServerTimeMs, DeadlineMs: want.DeadlineMs, MaxDeadlineAheadMs: want.MaxDeadlineAheadMs,
		},
	})
	connect, _ := json.Marshal(map[string]any{
		"code": "failed_precondition", "message": "deadline too far ahead",
		"details": []map[string]string{{"type": "orders.v1.ErrorDetail", "value": base64.StdEncoding.EncodeToString(detail)}},
	})
	for name, err := range map[string]error{
		"rest":    callOrdersAgainst(t, 400, "application/problem+json", string(rest)),
		"connect": callOrdersAgainst(t, 400, "application/json", string(connect)),
	} {
		var apiErr *sdkerrors.APIError
		if !errors.As(err, &apiErr) || apiErr.Code != sdkerrors.CodeRequestTimestampAhead || !sdkerrors.IsRequestTimestampAhead(err) {
			t.Fatalf("%s: %T %v, want an *errors.APIError %s", name, err, err, sdkerrors.CodeRequestTimestampAhead)
		}
		if !sdkerrors.IsRetryable(err) || sdkerrors.MutationOutcomeUnknown(err) {
			t.Fatalf("%s: retryable=%v unknown=%v, want a retryable definite refusal", name, sdkerrors.IsRetryable(err), sdkerrors.MutationOutcomeUnknown(err))
		}
		if apiErr.DeadlineHorizon == nil || *apiErr.DeadlineHorizon != want {
			t.Fatalf("%s: DeadlineHorizon = %+v, want %+v", name, apiErr.DeadlineHorizon, want)
		}
	}
}
