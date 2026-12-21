package services

import (
	"context"
	"encoding/hex"
	"testing"

	"google.golang.org/protobuf/proto"

	"github.com/Fabric-Labs/polyester-sdk-go/codecs"
	withdrawv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/chain/withdraw/v1"
	"github.com/Fabric-Labs/polyester-sdk-go/models"
	"github.com/Fabric-Labs/polyester-sdk-go/publicid"
)

// A wallet withdraw to funding with a destination_chain_id is refused with
// nothing sent, where it was sent with the chain dropped from the payload
// the caller signed. The API decodes the sub-account first, then refuses the
// chain before every other check of the payload in its handler (the amount
// among them); the payload's schema and payload_signature's come before
// both.
func TestWalletToFundingWithAChainIsRefusedAndSendsNothing(t *testing.T) {
	factory, sent := newUnreachableFactory(t)
	withdraws := NewWithdrawService(factory, nil)
	ctx := context.Background()
	deadline := uint64(4_000_000_000)
	amount := models.AssetAmountFromDecimal("1")
	zero := models.AssetAmountFromDecimal("0")
	sig := []byte("signature")
	wallet := func(signature []byte, quantity models.AssetAmountInput, key string, sub *string) func() error {
		return func() error {
			_, err := withdraws.CreateWalletTradingWithdraw(ctx, "to_funding", 7, quantity, key, signature, "0x0000000000000000000000000000000000000001", nil, sub, 5, &deadline, "42", "", 0)
			return err
		}
	}
	str := func(v string) *string { return &v }
	const (
		chainCode = "ERROR_CODE_INVALID_DESTINATION_CHAIN"
		chainMsg  = "destination_chain_id must be omitted for trading to funding withdrawals"
		sigMsg    = "payload_signature is required for trading withdraw"
	)
	requireCodedRefusals(t, sent, []codedRefusal{
		{name: "a chain", call: wallet(sig, amount, "k", nil), code: chainCode, msg: chainMsg},
		{name: "a chain, on a sub-account", call: wallet(sig, amount, "k", str(publicid.Format(publicid.Account, 43))), code: chainCode, msg: chainMsg},
		{name: "a chain and amount 0", call: wallet(sig, zero, "k", nil), code: chainCode, msg: chainMsg},
		{name: "a chain and a malformed sub-account", call: wallet(sig, amount, "k", str("acc_0OIl")), code: badSubaccount, msg: "sub_account_id " + notBase58},
		{name: "a chain and sub-account 0", call: wallet(sig, amount, "k", str(publicid.Format(publicid.Account, 0))), msg: "sub_account_id must be a non-zero \"acc_\" public ID"},
		{name: "a chain and no signature", call: wallet(nil, amount, "k", nil), code: invalidRequest, msg: sigMsg, path: "payload_signature", rule: "bytes.min_len"},
		{name: "a chain and idempotency_key empty", call: wallet(sig, amount, "", nil), code: invalidRequest, msg: "idempotency_key is required", path: "payload.idempotency_key", rule: "string.min_len"},
	})
}

// A withdraw to funding without a destination_chain_id is sent as before:
// the payload's deterministic bytes, which the signature covers, are pinned
// here, through the wallet call and the API-key call alike.
func TestToFundingWithoutAChainIsSentByteForByte(t *testing.T) {
	deadline := uint64(4_000_000_000)
	const wallet = "0x0000000000000000000000000000000000000001"
	for _, tc := range []struct {
		name, action, amount, key, nonce, address string
		amountScale                               int
		golden                                    string
	}{
		{"plain", "to_funding", "1", "k", "42", "", 0,
			"08011007220911000064a7b3b6e00d2880d0acf30e3209112a0000000000000042016b"},
		{"action written TO-FUNDING, uint128 nonce, an address", "TO-FUNDING", "123.456", "idem-key-1", "340282366920938463463374607431768211455", "0xabc", 0,
			"080110072212090600000000000000110000a0eee6d14bb12880d0acf30e321209ffffffffffffffff11ffffffffffffffff3a053078616263420a6964656d2d6b65792d31"},
		{"an amount scale with a decimal amount", "to_funding", "5", "key", "7", "", 6,
			"080110072209110000f444829163452880d0acf30e320911070000000000000042036b6579"},
	} {
		for _, path := range []string{"wallet", "api key"} {
			factory, requests := requestCaptureFactory(t)
			withdraws := NewWithdrawService(factory, nil)
			amount := models.AssetAmountFromDecimal(tc.amount)
			var err error
			if path == "wallet" {
				// Session-only: its request is captured without API-key signing.
				_, err = NewWithdrawService(unsignedFactory(factory), nil).CreateWalletTradingWithdraw(context.Background(), tc.action, 7, amount, tc.key, []byte("signature"), wallet, nil, nil, 0, &deadline, tc.nonce, tc.address, tc.amountScale)
			} else if tc.action == "to_funding" {
				_, err = withdraws.CreateToFunding(context.Background(), 7, amount, []byte("signature"), tc.key, tc.nonce, &deadline, nil, nil, tc.address, tc.amountScale)
			} else {
				continue
			}
			if err != nil {
				t.Fatalf("%s, %s: %v", tc.name, path, err)
			}
			var payload *withdrawv1.TradingWithdrawIntentPayload
			switch req := capturedRequest(t, requests).(type) {
			case *withdrawv1.CreateWalletTradingWithdrawRequest:
				payload = req.GetPayload()
			case *withdrawv1.CreateTradingWithdrawRequest:
				payload = req.GetPayload()
			}
			got, err := (proto.MarshalOptions{Deterministic: true}).Marshal(payload)
			if err != nil {
				t.Fatal(err)
			}
			if hex.EncodeToString(got) != tc.golden {
				t.Fatalf("%s, %s: payload bytes %x, want %s", tc.name, path, got, tc.golden)
			}
		}
	}
}

// A restored prepared to_funding request with a destination_chain_id is
// refused where the API refuses it: after the request's schema, before an
// amount of 0 and a nonce of 0.
func TestRestoredToFundingWithAChainIsRefusedInTheAPIsOrder(t *testing.T) {
	deadline := uint64(4_000_000_000)
	restored := func(edit func(*withdrawv1.TradingWithdrawIntentPayload, *withdrawv1.CreateTradingWithdrawRequest)) func() error {
		return func() error {
			payload, err := codecs.TradingWithdrawPayloadToProto("to_funding", 7, models.AssetAmountFromDecimal("1"), "k", 0, &deadline, "42", "", 0)
			if err != nil {
				return err
			}
			req := &withdrawv1.CreateTradingWithdrawRequest{Payload: payload, PayloadSignature: make([]byte, 64)}
			payload.DestinationChainId = 5
			edit(payload, req)
			data, err := proto.Marshal(req)
			if err != nil {
				return err
			}
			_, err = PreparedTradingWithdrawFromBytes(data)
			return err
		}
	}
	const (
		chainCode = "ERROR_CODE_INVALID_DESTINATION_CHAIN"
		chainMsg  = "destination_chain_id must be omitted for trading to funding withdrawals"
	)
	_, sent := newUnreachableFactory(t)
	requireCodedRefusals(t, sent, []codedRefusal{
		{name: "a chain", call: restored(func(*withdrawv1.TradingWithdrawIntentPayload, *withdrawv1.CreateTradingWithdrawRequest) {}), code: chainCode, msg: chainMsg},
		{name: "a chain and amount 0", call: restored(func(p *withdrawv1.TradingWithdrawIntentPayload, _ *withdrawv1.CreateTradingWithdrawRequest) {
			p.AmountE18.Hi, p.AmountE18.Lo = 0, 0
		}), code: chainCode, msg: chainMsg},
		{name: "a chain and nonce 0", call: restored(func(p *withdrawv1.TradingWithdrawIntentPayload, _ *withdrawv1.CreateTradingWithdrawRequest) {
			p.Nonce.Hi, p.Nonce.Lo = 0, 0
		}), code: chainCode, msg: chainMsg},
		{name: "a chain and no signature", call: restored(func(_ *withdrawv1.TradingWithdrawIntentPayload, r *withdrawv1.CreateTradingWithdrawRequest) {
			r.PayloadSignature = nil
		}), code: invalidRequest, msg: "prepared withdraw request has invalid payload_signature length", path: "payload_signature", rule: "bytes.min_len"},
	})
}
