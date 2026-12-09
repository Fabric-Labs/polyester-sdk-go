package codecs

import (
	"testing"

	"github.com/Fabric-Labs/polyester-sdk-go/models"
)

// A to_funding payload with a destination_chain_id is refused, never
// rewritten: the caller signs these bytes, and the withdraw API refuses the
// chain with ERROR_CODE_INVALID_DESTINATION_CHAIN as the first check of the
// payload in its handler, before the amount and the nonce. A mistake that
// can't be put on the wire, or one of the payload's schema, comes first.
func TestToFundingWithADestinationChainIsRefused(t *testing.T) {
	deadline := uint64(4_000_000_000)
	funding := func(action, amount, key, nonce string, chain uint64, deadline *uint64) (bool, error) {
		p, err := TradingWithdrawPayloadToProto(action, 7, models.AssetAmountFromDecimal(amount), key, chain, deadline, nonce, "", 0)
		return p != nil, err
	}
	const (
		invalidRequest = "ERROR_CODE_INVALID_REQUEST"
		chainCode      = "ERROR_CODE_INVALID_DESTINATION_CHAIN"
		chainMsg       = "destination_chain_id must be omitted for trading to funding withdrawals"
		nonceMsg       = "nonce must be a positive integer written in decimal digits only"
	)
	var cases []serviceRefusal
	add := func(name, code, msg, path, rule string, encoded bool, err error) {
		cases = append(cases, serviceRefusal{name: name, encoded: encoded, err: err, code: code, msg: msg, path: path, rule: rule})
	}
	ok, err := funding("to_funding", "1", "k", "42", 5, &deadline)
	add("destination_chain_id set", chainCode, chainMsg, "", "", ok, err)
	ok, err = funding("TO-FUNDING", "1", "k", "42", 1<<64-1, &deadline)
	add("destination_chain_id set, action written TO-FUNDING", chainCode, chainMsg, "", "", ok, err)
	ok, err = funding("to_funding", "0", "k", "42", 5, &deadline)
	add("destination_chain_id set and amount 0", chainCode, chainMsg, "", "", ok, err)
	ok, err = funding("to_funding", "1", "k", "0", 5, &deadline)
	add("destination_chain_id set and nonce 0", chainCode, chainMsg, "", "", ok, err)
	ok, err = funding("to_funding", "1", "", "42", 5, &deadline)
	add("destination_chain_id set and idempotency_key empty", invalidRequest, "idempotency_key is required", "payload.idempotency_key", "string.min_len", ok, err)
	ok, err = funding("to_funding", "1", "k", "42", 5, nil)
	add("destination_chain_id set and deadline_ts_sec 0", invalidRequest, "deadline_ts_sec must be explicitly non-zero when payload_signature is precomputed", "payload.deadline_ts_sec", "uint64.gt", ok, err)
	ok, err = funding("to_funding", "1", "k", "x1", 5, &deadline)
	add("destination_chain_id set and nonce not decimal digits", "", nonceMsg, "", "", ok, err)
	ok, err = funding("to_funding", "abc", "k", "42", 5, &deadline)
	add("destination_chain_id set and amount malformed", "", "amount must be a valid decimal string", "", "", ok, err)
	requireServiceRefusals(t, cases)
}

// A to_funding payload without a destination_chain_id is built as before,
// with no chain.
func TestToFundingWithoutADestinationChainIsBuilt(t *testing.T) {
	deadline := uint64(4_000_000_000)
	payload, err := TradingWithdrawPayloadToProto("to_funding", 7, models.AssetAmountFromDecimal("1"), "k", 0, &deadline, "42", "", 0)
	if err != nil {
		t.Fatal(err)
	}
	if payload.GetDestinationChainId() != 0 || payload.GetAssetId() != 7 || payload.GetNonce().GetLo() != 42 || payload.GetDeadlineTsSec() != deadline {
		t.Fatalf("payload = %v", payload)
	}
}
