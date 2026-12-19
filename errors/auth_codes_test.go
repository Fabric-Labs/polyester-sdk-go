package errors_test

import (
	"errors"
	"testing"

	sdkerrors "github.com/Fabric-Labs/polyester-sdk-go/errors"
)

func TestAuthErrorCodeReadsEveryTransport(t *testing.T) {
	for _, tc := range []struct {
		err  error
		want string
	}{
		{&sdkerrors.APIError{Code: "AUTH_REVISION_CONFLICT"}, "AUTH_REVISION_CONFLICT"},
		{&sdkerrors.AuthError{Code: "AUTH_KEY_EXPIRED"}, sdkerrors.AuthCodeKeyExpired},
		{&sdkerrors.AuthError{Code: "KEY_DISABLED"}, sdkerrors.AuthCodeKeyDisabled},
		{&sdkerrors.AuthError{Code: "MISSING_HEADERS"}, sdkerrors.AuthCodeMissingHeaders},
		{&sdkerrors.AuthError{Code: "API_KEY_NOT_ACCEPTED"}, sdkerrors.AuthCodeAPIKeyNotAccepted},
		{&sdkerrors.AuthError{Code: "REPLAY_DETECTED"}, sdkerrors.AuthCodeReplayDetected},
		{&sdkerrors.AuthError{Code: "UNAUTHENTICATED"}, sdkerrors.AuthCodeAuthenticationRequired},
		{&sdkerrors.TimestampSkewError{Msg: "skew", Status: 401}, sdkerrors.AuthCodeTimestampSkew},
		{&sdkerrors.SessionRequiredError{}, sdkerrors.AuthCodeSessionKindNotAllowed},
		// Not auth reasons: Connect codes, order codes, unknown REST codes.
		{&sdkerrors.AuthError{Code: "unauthenticated"}, ""},
		{&sdkerrors.AuthError{Code: "ERROR_CODE_UNAUTHENTICATED"}, ""},
		{&sdkerrors.APIError{Code: "ERROR_CODE_ORDER_UNKNOWN"}, ""},
		{&sdkerrors.AuthError{Code: "INVALID_SIGNATURE"}, ""},
		{errors.New("AUTH_KEY_EXPIRED"), ""},
	} {
		if got := sdkerrors.AuthErrorCode(tc.err); got != tc.want {
			t.Errorf("AuthErrorCode(%#v)=%q, want %q", tc.err, got, tc.want)
		}
	}
}

func TestSessionRequiredIsFinal(t *testing.T) {
	err := &sdkerrors.SessionRequiredError{Msg: "interactive session required", Status: 403}
	if sdkerrors.IsRetryable(err) || !sdkerrors.IsSessionRequired(err) || err.Error() != "interactive session required" {
		t.Fatalf("err=%v", err)
	}
	if (&sdkerrors.SessionRequiredError{}).Error() == "" {
		t.Fatal("empty message")
	}
}

func TestIsOrderAlreadyTerminal(t *testing.T) {
	if !sdkerrors.IsOrderAlreadyTerminal(&sdkerrors.APIError{Code: "ERROR_CODE_ORDER_ALREADY_TERMINAL"}) {
		t.Fatal("ORDER_ALREADY_TERMINAL is already ended")
	}
	if !sdkerrors.IsOrderAlreadyTerminal(&sdkerrors.ValidationError{Code: "ERROR_CODE_ORDER_ALREADY_TERMINAL"}) {
		t.Fatal("ORDER_ALREADY_TERMINAL with violations is already ended")
	}
	if sdkerrors.IsOrderAlreadyTerminal(&sdkerrors.APIError{Code: "ERROR_CODE_ORDER_UNKNOWN"}) || sdkerrors.IsOrderAlreadyTerminal(nil) {
		t.Fatal("other codes are not already ended")
	}
	if sdkerrors.IsRetryable(&sdkerrors.APIError{Code: "ERROR_CODE_ORDER_ALREADY_TERMINAL"}) {
		t.Fatal("already ended is not retryable")
	}
}

// IsOrderUnknown matches ERROR_CODE_ORDER_UNKNOWN only, which an ended order
// can answer too; neither helper reads the other's code, and neither is
// retryable.
func TestIsOrderUnknown(t *testing.T) {
	unknown := &sdkerrors.APIError{Code: "ERROR_CODE_ORDER_UNKNOWN"}
	if !sdkerrors.IsOrderUnknown(unknown) || sdkerrors.IsOrderAlreadyTerminal(unknown) || sdkerrors.IsRetryable(unknown) {
		t.Fatal("ORDER_UNKNOWN is its own, non-retryable refusal")
	}
	if sdkerrors.IsOrderUnknown(&sdkerrors.APIError{Code: "ERROR_CODE_ORDER_ALREADY_TERMINAL"}) || sdkerrors.IsOrderUnknown(nil) {
		t.Fatal("other codes are not unknown")
	}
}

// The Telegram alert refusals read as alert codes, and neither is
// retryable.
func TestTelegramAlertRefusals(t *testing.T) {
	for _, code := range []string{sdkerrors.AlertCodeTelegramNotLinked, sdkerrors.AlertCodeTelegramUnavailable} {
		err := &sdkerrors.APIError{Code: code}
		if sdkerrors.AlertErrorCode(err) != code || sdkerrors.IsRetryable(err) {
			t.Fatalf("%s: code=%q retryable=%v", code, sdkerrors.AlertErrorCode(err), sdkerrors.IsRetryable(err))
		}
	}
}

// A key scoped to a former trading bot's sub-account is refused for good:
// the code reads back from every transport and is not retryable.
func TestStrategyBotSubaccountKeyRefusedIsFinal(t *testing.T) {
	for _, err := range []error{
		&sdkerrors.APIError{Code: "AUTH_STRATEGY_BOT_SUBACCOUNT_KEY_REFUSED", Status: 412},
		&sdkerrors.AuthError{Code: "STRATEGY_BOT_SUBACCOUNT_KEY_REFUSED", Status: 412},
	} {
		if got := sdkerrors.AuthErrorCode(err); got != sdkerrors.AuthCodeStrategyBotSubaccountKeyRefused {
			t.Fatalf("AuthErrorCode(%#v) = %q", err, got)
		}
		if sdkerrors.IsRetryable(err) {
			t.Fatalf("%#v is retryable", err)
		}
	}
}

// A TRADE_MARGIN grant only the owner may make is refused for good: the code
// reads back from both spellings and is not retryable.
func TestOwnerGrantRequiredIsFinal(t *testing.T) {
	for _, err := range []error{
		&sdkerrors.APIError{Code: "AUTH_OWNER_GRANT_REQUIRED", Status: 403},
		&sdkerrors.AuthError{Code: "OWNER_GRANT_REQUIRED", Status: 403},
		&sdkerrors.AuthError{Code: "AUTH_OWNER_GRANT_REQUIRED", Status: 403},
	} {
		if got := sdkerrors.AuthErrorCode(err); got != sdkerrors.AuthCodeOwnerGrantRequired {
			t.Fatalf("AuthErrorCode(%#v) = %q", err, got)
		}
		if sdkerrors.IsRetryable(err) || sdkerrors.MutationOutcomeUnknown(err) {
			t.Fatalf("%#v: retryable=%v unknown=%v", err, sdkerrors.IsRetryable(err), sdkerrors.MutationOutcomeUnknown(err))
		}
	}
}
