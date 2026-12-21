package services

import (
	"context"
	"strings"
	"testing"

	withdrawv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/chain/withdraw/v1"
	"github.com/Fabric-Labs/polyester-sdk-go/models"
	"github.com/Fabric-Labs/polyester-sdk-go/publicid"
)

// A wallet withdraw's signer_wallet must be a 0x-prefixed 20-byte hex address,
// as the contract's pattern on it states. The API's request schema refuses
// any other with ERROR_CODE_INVALID_REQUEST, naming signer_wallet and
// string.pattern, before its handler runs: so a bad signer_wallet outranks
// every handler refusal (a malformed or zero sub-account, the destination
// chain's, an amount or a nonce of 0). In the schema it comes after the payload's own
// fields and before payload_signature, as the request declares them. A
// mistake that can't be put on the wire comes first of all.
func TestWalletSignerWalletIsCheckedAtSchemaRank(t *testing.T) {
	factory, sent := newUnreachableFactory(t)
	withdraws := NewWithdrawService(factory, nil)
	ctx := context.Background()
	deadline := uint64(4_000_000_000)
	type call struct {
		action, wallet, key, nonce, address string
		amount                              string
		signature                           []byte
		sub                                 *string
		chain                               uint64
	}
	base := call{action: "to_funding", key: "k", nonce: "42", amount: "1", signature: []byte("signature")}
	with := func(edit func(*call)) func() error {
		c := base
		edit(&c)
		return func() error {
			_, err := withdraws.CreateWalletTradingWithdraw(ctx, c.action, 7, models.AssetAmountFromDecimal(c.amount), c.key, c.signature, c.wallet, nil, c.sub, c.chain, &deadline, c.nonce, c.address, 0)
			return err
		}
	}
	str := func(v string) *string { return &v }
	const (
		walletMsg  = "signer_wallet must match ^0x[0-9a-fA-F]{40}$"
		walletPath = "signer_wallet"
		walletRule = "string.pattern"
	)
	bad := func(name, wallet string) codedRefusal {
		return codedRefusal{name: name, call: with(func(c *call) { c.wallet = wallet }), code: invalidRequest, msg: walletMsg, path: walletPath, rule: walletRule}
	}
	requireCodedRefusals(t, sent, []codedRefusal{
		bad("empty", ""),
		bad("not hex", "0xlocal"),
		bad("39 hex digits", "0x"+strings.Repeat("a", 39)),
		bad("41 hex digits", "0x"+strings.Repeat("a", 41)),
		bad("0X prefix", "0X"+strings.Repeat("a", 40)),
		bad("no prefix", strings.Repeat("a", 40)),
		bad("surrounding space", " 0x"+strings.Repeat("a", 40)),
		{name: "bad wallet and a to_funding chain", call: with(func(c *call) { c.wallet, c.chain = "0xlocal", 5 }),
			code: invalidRequest, msg: walletMsg, path: walletPath, rule: walletRule},
		{name: "bad wallet and an external chain of 0", call: with(func(c *call) { c.wallet, c.action, c.address = "0xlocal", "to_external_chain", "0xabc" }),
			code: invalidRequest, msg: walletMsg, path: walletPath, rule: walletRule},
		{name: "bad wallet and amount 0", call: with(func(c *call) { c.wallet, c.amount = "0xlocal", "0" }),
			code: invalidRequest, msg: walletMsg, path: walletPath, rule: walletRule},
		{name: "bad wallet and nonce 0", call: with(func(c *call) { c.wallet, c.nonce = "0xlocal", "0" }),
			code: invalidRequest, msg: walletMsg, path: walletPath, rule: walletRule},
		{name: "bad wallet and no signature", call: with(func(c *call) { c.wallet, c.signature = "0xlocal", nil }),
			code: invalidRequest, msg: walletMsg, path: walletPath, rule: walletRule},
		{name: "bad wallet and idempotency_key empty", call: with(func(c *call) { c.wallet, c.key = "0xlocal", "" }),
			code: invalidRequest, msg: "idempotency_key is required", path: "payload.idempotency_key", rule: "string.min_len"},
		// The API decodes the sub-account in its handler.
		{name: "bad wallet and a malformed sub-account", call: with(func(c *call) { c.wallet, c.sub = "0xlocal", str("0OIl") }),
			code: invalidRequest, msg: walletMsg, path: walletPath, rule: walletRule},
		{name: "bad wallet and sub-account 0", call: with(func(c *call) { c.wallet, c.sub = "0xlocal", str(publicid.Format(publicid.Account, 0)) }),
			code: invalidRequest, msg: walletMsg, path: walletPath, rule: walletRule},
		{name: "bad wallet and a nonce that is not decimal digits", call: with(func(c *call) { c.wallet, c.nonce = "0xlocal", "x1" }),
			msg: "nonce must be a positive integer written in decimal digits only"},
	})
}

// A signer_wallet that matches the pattern, in either case of hex digit, is
// sent as given.
func TestWalletSignerWalletMatchingThePatternIsSentAsGiven(t *testing.T) {
	deadline := uint64(4_000_000_000)
	for _, wallet := range []string{
		"0x" + strings.Repeat("0", 39) + "1",
		"0xAbCdEf0123456789aBcDeF0123456789AbCdEf01",
	} {
		factory, requests := requestCaptureFactory(t)
		sub := publicid.Format(publicid.Account, 43)
		// Session-only: its request is captured without API-key signing.
		if _, err := NewWithdrawService(unsignedFactory(factory), nil).CreateWalletTradingWithdraw(context.Background(), "to_funding", 7, requestBuilderAmount(), "local", []byte("local"), wallet, nil, &sub, 0, &deadline, "42", "", 0); err != nil {
			t.Fatalf("%s: %v", wallet, err)
		}
		req := capturedRequest(t, requests).(*withdrawv1.CreateWalletTradingWithdrawRequest)
		if req.GetSignerWallet() != wallet {
			t.Fatalf("signer_wallet = %q, want %q", req.GetSignerWallet(), wallet)
		}
	}
}
