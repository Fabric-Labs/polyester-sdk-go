package codecs

import (
	"errors"
	"reflect"
	"testing"

	sdkerrors "github.com/Fabric-Labs/polyester-sdk-go/errors"
	"github.com/Fabric-Labs/polyester-sdk-go/models"
)

// serviceRefusal is one request the SDK refuses before sending, with the
// code it carries (a withdraw or internal transfer ErrorCode name, "" for
// none), its message and its field violation (rule "" for none).
type serviceRefusal struct {
	name       string
	encoded    bool
	err        error
	code       string
	msg        string
	path, rule string
}

func requireServiceRefusals(t *testing.T, cases []serviceRefusal) {
	t.Helper()
	for _, tc := range cases {
		if tc.encoded {
			t.Errorf("%s: a request was encoded, want none", tc.name)
		}
		var validation *sdkerrors.ValidationError
		if !errors.As(tc.err, &validation) {
			t.Errorf("%s: err = %T %v, want a *ValidationError", tc.name, tc.err, tc.err)
			continue
		}
		if validation.Code != tc.code || validation.Msg != tc.msg {
			t.Errorf("%s: (Code, Msg) = (%q, %q), want (%q, %q)", tc.name, validation.Code, validation.Msg, tc.code, tc.msg)
		}
		var want []sdkerrors.FieldViolation
		if tc.rule != "" {
			want = []sdkerrors.FieldViolation{{FieldPath: tc.path, RuleID: tc.rule, Message: apiViolationText(t, "", tc.path, tc.rule, tc.msg)}}
		}
		if !reflect.DeepEqual(validation.Violations, want) {
			t.Errorf("%s: Violations = %+v, want %+v", tc.name, validation.Violations, want)
		}
		if want != nil && !reflect.DeepEqual(validation.Metadata, sdkerrors.ViolationMetadata(want)) {
			t.Errorf("%s: Metadata = %v, want the violation's", tc.name, validation.Metadata)
		}
	}
}

// A withdraw payload's refusals carry the code the withdraw API answers,
// and a request with several mistakes is refused for the first it meets: one
// that can't be put on the wire at once, then the payload's schema
// (asset_id, field 2, then deadline_ts_sec, field 5, then idempotency_key,
// field 8), then the handler (an external chain of 0, the amount, then the
// nonce). An unknown action label carries no code: the API's schema refuses
// any action outside the enum before its handler could answer
// ERROR_CODE_INVALID_ACTION.
func TestTradingWithdrawPayloadRefusalsCarryTheAPIsCode(t *testing.T) {
	deadline := uint64(4_000_000_000)
	payload := func(action, amount, key, nonce string, deadline *uint64) (bool, error) {
		p, err := TradingWithdrawPayloadToProto(action, 7, models.AssetAmountFromDecimal(amount), key, 0, deadline, nonce, "", 0)
		return p != nil, err
	}
	external := func(assetID uint32, amount string, chain uint64, deadline *uint64) (bool, error) {
		p, err := TradingWithdrawPayloadToProto("to_external_chain", assetID, models.AssetAmountFromDecimal(amount), "k", chain, deadline, "42", "0xabc", 0)
		return p != nil, err
	}
	refused := func(name string, encoded bool, err error, code, msg, path, rule string) serviceRefusal {
		return serviceRefusal{name: name, encoded: encoded, err: err, code: code, msg: msg, path: path, rule: rule}
	}
	const (
		invalidRequest = "ERROR_CODE_INVALID_REQUEST"
		keyMsg         = "idempotency_key is required"
		deadlineMsg    = "deadline_ts_sec must be explicitly non-zero when payload_signature is precomputed"
		nonceMsg       = "nonce must be a positive integer written in decimal digits only"
		amountMsg      = "amount must be positive"
		chainMsg       = "destination_chain_id is required for external-chain withdraw"
	)
	var cases []serviceRefusal
	add := func(name string, code, msg, path, rule string, encoded bool, err error) {
		cases = append(cases, refused(name, encoded, err, code, msg, path, rule))
	}
	ok, err := payload("to_funding", "1", "", "42", &deadline)
	add("idempotency_key empty", invalidRequest, keyMsg, "payload.idempotency_key", "string.min_len", ok, err)
	ok, err = payload("to_funding", "1", "k", "42", nil)
	add("deadline_ts_sec 0", invalidRequest, deadlineMsg, "payload.deadline_ts_sec", "uint64.gt", ok, err)
	ok, err = payload("to_funding", "1", "k", "0", &deadline)
	add("nonce 0", invalidRequest, nonceMsg, "", "", ok, err)
	ok, err = payload("to_funding", "1", "k", "x1", &deadline)
	add("nonce not decimal digits", "", nonceMsg, "", "", ok, err)
	ok, err = payload("to_funding", "1", "k", "340282366920938463463374607431768211456", &deadline)
	add("nonce above uint128", "", "nonce exceeds uint128 range", "", "", ok, err)
	ok, err = payload("to_funding", "0", "k", "42", &deadline)
	add("amount 0", "ERROR_CODE_INVALID_AMOUNT", amountMsg, "", "", ok, err)
	ok, err = payload("to_funding", "abc", "k", "42", &deadline)
	add("amount malformed", "", "amount must be a valid decimal string", "", "", ok, err)
	ok, err = payload("sideways", "1", "k", "42", &deadline)
	add("action label", "", "unknown trading withdraw action: sideways", "", "", ok, err)
	ok, err = external(0, "1", 3, &deadline)
	add("asset_id 0", invalidRequest, "asset_id is required", "payload.asset_id", "uint32.gt", ok, err)
	ok, err = external(7, "1", 0, &deadline)
	add("external destination_chain_id 0", "ERROR_CODE_INVALID_DESTINATION_CHAIN", chainMsg, "", "", ok, err)
	// Two mistakes.
	ok, err = payload("to_funding", "1", "", "42", nil)
	add("idempotency_key empty and deadline_ts_sec 0", invalidRequest, deadlineMsg, "payload.deadline_ts_sec", "uint64.gt", ok, err)
	ok, err = payload("to_funding", "1", "k", "0", nil)
	add("nonce 0 and deadline_ts_sec 0", invalidRequest, deadlineMsg, "payload.deadline_ts_sec", "uint64.gt", ok, err)
	ok, err = payload("to_funding", "0", "k", "42", nil)
	add("amount 0 and deadline_ts_sec 0", invalidRequest, deadlineMsg, "payload.deadline_ts_sec", "uint64.gt", ok, err)
	ok, err = payload("to_funding", "0", "k", "0", &deadline)
	add("amount 0 and nonce 0", "ERROR_CODE_INVALID_AMOUNT", amountMsg, "", "", ok, err)
	ok, err = payload("to_funding", "0", "", "42", &deadline)
	add("amount 0 and idempotency_key empty", invalidRequest, keyMsg, "payload.idempotency_key", "string.min_len", ok, err)
	ok, err = external(0, "1", 3, nil)
	add("asset_id 0 and deadline_ts_sec 0", invalidRequest, "asset_id is required", "payload.asset_id", "uint32.gt", ok, err)
	ok, err = external(7, "0", 0, &deadline)
	add("external destination_chain_id 0 and amount 0", "ERROR_CODE_INVALID_DESTINATION_CHAIN", chainMsg, "", "", ok, err)
	ok, err = external(0, "1", 0, &deadline)
	add("external destination_chain_id 0 and asset_id 0", invalidRequest, "asset_id is required", "payload.asset_id", "uint32.gt", ok, err)
	ok, err = payload("to_funding", "1", "", "x1", &deadline)
	add("nonce not decimal digits and idempotency_key empty", "", nonceMsg, "", "", ok, err)
	ok, err = payload("sideways", "0", "", "42", nil)
	add("action label, amount 0, idempotency_key empty and deadline_ts_sec 0", "", "unknown trading withdraw action: sideways", "", "", ok, err)
	requireServiceRefusals(t, cases)
}
