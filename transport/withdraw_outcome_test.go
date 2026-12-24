package transport

import (
	"errors"
	"testing"

	sdkerrors "github.com/Fabric-Labs/polyester-sdk-go/errors"
	withdrawv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/chain/withdraw/v1"
	transferv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/transfer/v1"
)

// withdrawAnswer is one withdraw code as the API answers it: its ConnectRPC
// code, and the HTTP status both transports carry.
type withdrawAnswer struct {
	code    withdrawv1.ErrorCode
	connect string
	status  int
}

// A withdrawal answered with a code whose contract says to send the same
// request again with the same idempotency key may have been accepted by an
// earlier attempt: an unknown outcome over both transports, never a refusal
// and never a plain retry.
func TestWithdrawalThatAnEarlierAttemptMayHaveMadeIsUnknown(t *testing.T) {
	procedures := []string{
		withdrawWrite,
		"/chain.withdraw.v1.WithdrawService/CreateWalletTradingWithdraw",
		"/chain.withdraw.v1.WithdrawService/CreateWalletTradingToFundingBatch",
	}
	for _, tc := range []withdrawAnswer{
		{withdrawv1.ErrorCode_ERROR_CODE_CONFLICT, "aborted", 409},
		{withdrawv1.ErrorCode_ERROR_CODE_FUNDS_LOCK_CONFLICT, "aborted", 409},
		{withdrawv1.ErrorCode_ERROR_CODE_WITHDRAWAL_UNRESOLVED, "failed_precondition", 400},
		{withdrawv1.ErrorCode_ERROR_CODE_ACCOUNT_SHARD_UNAVAILABLE, "unavailable", 503},
		{withdrawv1.ErrorCode_ERROR_CODE_CAPITAL_VIEW_UNAVAILABLE, "unavailable", 503},
		{withdrawv1.ErrorCode_ERROR_CODE_FEE_UNAVAILABLE, "unavailable", 503},
		{withdrawv1.ErrorCode_ERROR_CODE_SUPPLY_UNAVAILABLE, "unavailable", 503},
		{withdrawv1.ErrorCode_ERROR_CODE_STEP_UP_UNAVAILABLE, "unavailable", 503},
		{withdrawv1.ErrorCode_ERROR_CODE_DESTINATION_VALIDATION_UNAVAILABLE, "unavailable", 503},
		{withdrawv1.ErrorCode_ERROR_CODE_SERVICE_UNAVAILABLE, "unavailable", 503},
	} {
		for _, procedure := range procedures {
			for shape, err := range withdrawAnswers(t, procedure, tc) {
				t.Run(tc.code.String()+procedure+"/"+shape, func(t *testing.T) {
					if got := classifiedAs(t, err); got != restUnknown {
						t.Fatalf("%T %+v reads %v", err, err, got)
					}
					var server *sdkerrors.ServerError
					if !errors.As(err, &server) || !server.OutcomeUnknown || server.AdmissionRefused || server.Status != tc.status {
						t.Fatalf("got %T %+v", err, err)
					}
					if name := tc.code.String(); server.Code != name && "ERROR_CODE_"+server.Code != name {
						t.Fatalf("code %q, want %s", server.Code, name)
					}
				})
			}
		}
	}
}

// The codes that settle the withdrawal of an idempotency key stay refusals
// that are not retryable: only a new request, with a new key, can follow.
func TestWithdrawalRefusedForItsKeyIsFinal(t *testing.T) {
	for _, tc := range []withdrawAnswer{
		{withdrawv1.ErrorCode_ERROR_CODE_WITHDRAWAL_NOT_ACCEPTED, "failed_precondition", 400},
		{withdrawv1.ErrorCode_ERROR_CODE_WITHDRAWAL_CAPACITY_EXCEEDED, "failed_precondition", 400},
		{withdrawv1.ErrorCode_ERROR_CODE_IDEMPOTENCY_CONFLICT, "already_exists", 409},
		{withdrawv1.ErrorCode_ERROR_CODE_AMOUNT_EXCEEDS_SUPPLY, "failed_precondition", 400},
	} {
		for shape, err := range withdrawAnswers(t, withdrawWrite, tc) {
			t.Run(tc.code.String()+"/"+shape, func(t *testing.T) {
				if got := classifiedAs(t, err); got != restDefinite {
					t.Fatalf("%T %+v reads %v", err, err, got)
				}
				var api *sdkerrors.APIError
				if !errors.As(err, &api) || api.Code != tc.code.String() {
					t.Fatalf("got %T %+v", err, err)
				}
			})
		}
	}
}

// An internal transfer answered with a code whose contract says to send the
// same request again with the same idempotency key did not go through or has an
// outcome not known yet: an unknown outcome over both transports.
func TestTransferThatAnEarlierAttemptMayHaveMadeIsUnknown(t *testing.T) {
	for _, code := range []transferv1.ErrorCode{
		transferv1.ErrorCode_ERROR_CODE_SERVICE_UNAVAILABLE,
		transferv1.ErrorCode_ERROR_CODE_ACCOUNT_SHARD_UNAVAILABLE,
		transferv1.ErrorCode_ERROR_CODE_CAPITAL_VIEW_UNAVAILABLE,
		transferv1.ErrorCode_ERROR_CODE_STEP_UP_UNAVAILABLE,
	} {
		for shape, err := range transferAnswers(t, 503, "unavailable", code) {
			t.Run(code.String()+"/"+shape, func(t *testing.T) {
				if got := classifiedAs(t, err); got != restUnknown {
					t.Fatalf("%T %+v reads %v", err, err, got)
				}
				var server *sdkerrors.ServerError
				if !errors.As(err, &server) || !server.OutcomeUnknown || server.AdmissionRefused {
					t.Fatalf("got %T %+v", err, err)
				}
			})
		}
	}
}

// A key that can never move funds again is final: the transfer goes out again
// under a new one.
func TestTransferUnderAnAbandonedKeyIsFinal(t *testing.T) {
	for shape, err := range transferAnswers(t, 400, "failed_precondition", transferv1.ErrorCode_ERROR_CODE_IDEMPOTENCY_KEY_ABANDONED) {
		t.Run(shape, func(t *testing.T) {
			if got := classifiedAs(t, err); got != restDefinite || !sdkerrors.IsIdempotencyKeyAbandoned(err) {
				t.Fatalf("%T %+v reads %v", err, err, got)
			}
		})
	}
}

func transferAnswers(t *testing.T, status int, connectCode string, code transferv1.ErrorCode) map[string]error {
	t.Helper()
	return map[string]error{
		"connect": callProcedureAgainst(t, transferWrite, status, "application/json", connectBody(t, connectCode, "refused", &transferv1.ErrorDetail{Code: code})),
		"rest":    problemAt(t, transferWrite, status, code.String()[len("ERROR_CODE_"):]),
	}
}

func withdrawAnswers(t *testing.T, procedure string, answer withdrawAnswer) map[string]error {
	t.Helper()
	return map[string]error{
		"connect": callProcedureAgainst(t, procedure, answer.status, "application/json", connectBody(t, answer.connect, "refused", &withdrawv1.ErrorDetail{Code: answer.code})),
		"rest":    problemAt(t, procedure, answer.status, answer.code.String()[len("ERROR_CODE_"):]),
	}
}
