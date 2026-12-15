package services

import (
	"context"
	"errors"
	"net/http"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"

	"google.golang.org/protobuf/proto"

	"github.com/Fabric-Labs/polyester-sdk-go/auth"
	"github.com/Fabric-Labs/polyester-sdk-go/codecs"
	sdkerrors "github.com/Fabric-Labs/polyester-sdk-go/errors"
	chainwithdrawv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/chain/withdraw/v1"
	"github.com/Fabric-Labs/polyester-sdk-go/internal/hardening"
	"github.com/Fabric-Labs/polyester-sdk-go/models"
	"github.com/Fabric-Labs/polyester-sdk-go/publicid"
	"github.com/Fabric-Labs/polyester-sdk-go/transport"
)

// codedRefusal is one call the SDK refuses before sending, with the code it
// carries (a withdraw or internal transfer ErrorCode name, "" for none), its
// message and its field violation (rule "" for none).
type codedRefusal struct {
	name       string
	call       func() error
	code       string
	msg        string
	path, rule string
}

// newUnreachableFactory is a client factory with API-key credentials whose
// API counts every request it receives in sent and answers none.
func newUnreachableFactory(t *testing.T) (*transport.Factory, *atomic.Int64) {
	t.Helper()
	sent := &atomic.Int64{}
	srv := hardening.NewTestServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		sent.Add(1)
		w.WriteHeader(http.StatusInternalServerError)
	}))
	t.Cleanup(srv.Close)
	creds, err := auth.LoadCredentials("ak_test", auth.GenerateEd25519Keypair().SecretKeyHex.Reveal(), false)
	if err != nil {
		t.Fatal(err)
	}
	cfg := transport.DefaultConfig()
	cfg.APIURL = srv.URL
	return transport.NewFactory(cfg, creds, nil), sent
}

func requireCodedRefusals(t *testing.T, sent *atomic.Int64, cases []codedRefusal) {
	t.Helper()
	for _, tc := range cases {
		before := sent.Load()
		err := tc.call()
		if n := sent.Load() - before; n != 0 {
			t.Errorf("%s: sent %d requests, want none", tc.name, n)
		}
		var validation *sdkerrors.ValidationError
		if !errors.As(err, &validation) {
			t.Errorf("%s: err = %T %v, want a *ValidationError", tc.name, err, err)
			continue
		}
		if validation.Code != tc.code || validation.Msg != tc.msg {
			t.Errorf("%s: (Code, Msg) = (%q, %q), want (%q, %q)", tc.name, validation.Code, validation.Msg, tc.code, tc.msg)
		}
		var want []sdkerrors.FieldViolation
		if tc.rule != "" {
			want = []sdkerrors.FieldViolation{{FieldPath: tc.path, RuleID: tc.rule, Message: apiViolationText(t, "transfer", tc.path, tc.rule, tc.msg)}}
		}
		if !reflect.DeepEqual(validation.Violations, want) {
			t.Errorf("%s: Violations = %+v, want %+v", tc.name, validation.Violations, want)
		}
		if want != nil && !reflect.DeepEqual(validation.Metadata, sdkerrors.ViolationMetadata(want)) {
			t.Errorf("%s: Metadata = %v, want the violation's", tc.name, validation.Metadata)
		}
	}
}

const (
	invalidRequest = "ERROR_CODE_INVALID_REQUEST"
	invalidAmount  = "ERROR_CODE_INVALID_AMOUNT"
	badSubaccount  = "ERROR_CODE_INVALID_SUBACCOUNT_ID"
	notBase58      = "must be a \"acc_\" public ID in canonical base58, as the API writes it (no spaces, no leading 1)"
)

// A withdraw refused before sending carries the code the withdraw API
// answers, and one with several mistakes is refused for the first the API
// meets: the payload's schema, then payload_signature's, then the handler's
// checks (the sub-account, the amount, the destination address).
func TestWithdrawRefusalsCarryTheAPIsCodeAndSendNothing(t *testing.T) {
	factory, sent := newUnreachableFactory(t)
	withdraws := NewWithdrawService(factory, nil)
	ctx := context.Background()
	deadline := uint64(4_000_000_000)
	amount := models.AssetAmountFromDecimal("1")
	zero := models.AssetAmountFromDecimal("0")
	sig := []byte("signature")
	funding := func(signature []byte, quantity models.AssetAmountInput, key string) func() error {
		return func() error {
			_, err := withdraws.CreateToFunding(ctx, 7, quantity, signature, key, "42", &deadline, nil, nil, "", 0)
			return err
		}
	}
	external := func(signature []byte, quantity models.AssetAmountInput, address string) func() error {
		return func() error {
			_, err := withdraws.CreateToExternalChain(ctx, 7, quantity, signature, 3, address, "k", "42", &deadline, nil, nil, 0)
			return err
		}
	}
	wallet := func(signature []byte, quantity models.AssetAmountInput, sub string) func() error {
		return func() error {
			_, err := withdraws.CreateWalletTradingWithdraw(ctx, "to_funding", 7, quantity, "k", signature, "0x0000000000000000000000000000000000000001", nil, &sub, 0, &deadline, "42", "", 0)
			return err
		}
	}
	prepared := func(edit func(*chainwithdrawv1.CreateTradingWithdrawRequest)) func() error {
		return func() error {
			payload, err := codecs.TradingWithdrawPayloadToProto("to_funding", 7, amount, "k", 0, &deadline, "42", "", 0)
			if err != nil {
				return err
			}
			req := &chainwithdrawv1.CreateTradingWithdrawRequest{Payload: payload, PayloadSignature: make([]byte, 64)}
			edit(req)
			data, err := proto.Marshal(req)
			if err != nil {
				return err
			}
			_, err = PreparedTradingWithdrawFromBytes(data)
			return err
		}
	}
	const (
		sigMsg        = "payload_signature is required for trading withdraw"
		keyMsg        = "idempotency_key is required"
		addressMsg    = "destination_address is required for external-chain withdraw"
		assetGroup    = "prepared withdraw request has invalid asset_id or amount_e18"
		sealGroup     = "prepared withdraw request is missing deadline, nonce, or idempotency_key"
		sigLengthMsg  = "prepared withdraw request has invalid payload_signature length"
		externalGroup = "prepared external withdraw is missing destination chain or address"
	)
	requireCodedRefusals(t, sent, []codedRefusal{
		{name: "funding without a signature", call: funding(nil, amount, "k"), code: invalidRequest, msg: sigMsg, path: "payload_signature", rule: "bytes.min_len"},
		{name: "funding without a signature, idempotency_key empty", call: funding(nil, amount, ""), code: invalidRequest, msg: keyMsg, path: "payload.idempotency_key", rule: "string.min_len"},
		{name: "funding without a signature, amount 0", call: funding(nil, zero, "k"), code: invalidRequest, msg: sigMsg, path: "payload_signature", rule: "bytes.min_len"},
		{name: "funding amount 0", call: funding(sig, zero, "k"), code: invalidAmount, msg: "amount must be positive"},
		{name: "external without an address", call: external(sig, amount, ""), code: "ERROR_CODE_INVALID_DESTINATION_ADDRESS", msg: addressMsg},
		{name: "external without an address, amount 0", call: external(sig, zero, ""), code: invalidAmount, msg: "amount must be positive"},
		{name: "external without an address or a signature", call: external(nil, amount, ""), code: invalidRequest, msg: sigMsg, path: "payload_signature", rule: "bytes.min_len"},
		{name: "wallet sub-account malformed", call: wallet(sig, amount, "acc_0OIl"), code: badSubaccount, msg: "sub_account_id " + notBase58},
		{name: "wallet sub-account 0", call: wallet(sig, amount, publicid.Format(publicid.Account, 0)), msg: "sub_account_id must be a non-zero \"acc_\" public ID"},
		{name: "wallet sub-account malformed, no signature", call: wallet(nil, amount, "0OIl"), code: invalidRequest, msg: sigMsg, path: "payload_signature", rule: "bytes.min_len"},
		{name: "wallet sub-account malformed, amount 0", call: wallet(sig, zero, "acc_0OIl"), code: badSubaccount, msg: "sub_account_id " + notBase58},
		{name: "wallet sub-account 0, idempotency_key empty", call: func() error {
			sub := publicid.Format(publicid.Account, 0)
			_, err := withdraws.CreateWalletTradingWithdraw(ctx, "to_funding", 7, amount, "", sig, "0x0000000000000000000000000000000000000001", nil, &sub, 0, &deadline, "42", "", 0)
			return err
		}, code: invalidRequest, msg: "idempotency_key is required", path: "payload.idempotency_key", rule: "string.min_len"},
		{name: "wallet external chain 0", call: func() error {
			_, err := withdraws.CreateWalletTradingWithdraw(ctx, "to_external_chain", 7, amount, "k", sig, "0x0000000000000000000000000000000000000001", nil, nil, 0, &deadline, "42", "0xabc", 0)
			return err
		}, code: "ERROR_CODE_INVALID_DESTINATION_CHAIN", msg: "destination_chain_id is required for external-chain withdraw"},
		{name: "external chain 0 without an address", call: func() error {
			_, err := withdraws.CreateToExternalChain(ctx, 7, amount, sig, 0, "", "k", "42", &deadline, nil, nil, 0)
			return err
		}, code: "ERROR_CODE_INVALID_DESTINATION_CHAIN", msg: "destination_chain_id is required for external-chain withdraw"},
		{name: "destination check chain 0", call: func() error {
			_, err := withdraws.ValidateDestination(ctx, 0, "0xabc")
			return err
		}, code: invalidRequest, msg: "destination_chain_id must be non-zero", path: "destination_chain_id", rule: "uint64.gt"},
		{name: "destination check address empty", call: func() error {
			_, err := withdraws.ValidateDestination(ctx, 3, "")
			return err
		}, code: invalidRequest, msg: "destination_address is required", path: "destination_address", rule: "string.min_len"},
		{name: "prepare asset 0", call: func() error {
			_, err := withdraws.PrepareAPIKeyToFunding(PrepareAPIKeyWithdrawParams{AssetID: 0, Amount: amount, IdempotencyKey: "k", DeadlineTsSec: &deadline, Nonce: "42"})
			return err
		}, code: invalidRequest, msg: "asset_id is required", path: "payload.asset_id", rule: "uint32.gt"},
		{name: "prepare external chain 0", call: func() error {
			_, err := withdraws.PrepareAPIKeyToExternalChain(0, PrepareAPIKeyWithdrawParams{AssetID: 7, Amount: amount, IdempotencyKey: "k", DestinationAddress: "0xabc", DeadlineTsSec: &deadline, Nonce: "42"})
			return err
		}, code: "ERROR_CODE_INVALID_DESTINATION_CHAIN", msg: "destination_chain_id is required for external-chain withdraw"},
		{name: "prepare external address empty", call: func() error {
			_, err := withdraws.PrepareAPIKeyToExternalChain(3, PrepareAPIKeyWithdrawParams{AssetID: 7, Amount: amount, IdempotencyKey: "k", DeadlineTsSec: &deadline, Nonce: "42"})
			return err
		}, code: "ERROR_CODE_INVALID_DESTINATION_ADDRESS", msg: externalGroup},
		{name: "restored without a payload", call: prepared(func(r *chainwithdrawv1.CreateTradingWithdrawRequest) { r.Payload = nil }),
			code: invalidRequest, msg: "prepared withdraw request is missing payload", path: "payload", rule: "required"},
		{name: "restored without a signature", call: prepared(func(r *chainwithdrawv1.CreateTradingWithdrawRequest) { r.PayloadSignature = nil }),
			code: invalidRequest, msg: sigLengthMsg, path: "payload_signature", rule: "bytes.min_len"},
		{name: "restored with a short signature", call: prepared(func(r *chainwithdrawv1.CreateTradingWithdrawRequest) { r.PayloadSignature = make([]byte, 10) }),
			msg: sigLengthMsg},
		{name: "restored action unspecified", call: prepared(func(r *chainwithdrawv1.CreateTradingWithdrawRequest) { r.Payload.Action = 0 }),
			code: invalidRequest, msg: "prepared withdraw request has unknown action", path: "payload.action", rule: "required"},
		{name: "restored action undefined", call: prepared(func(r *chainwithdrawv1.CreateTradingWithdrawRequest) { r.Payload.Action = 9 }),
			code: invalidRequest, msg: "prepared withdraw request has unknown action", path: "payload.action", rule: "enum.defined_only"},
		{name: "restored amount 0", call: prepared(func(r *chainwithdrawv1.CreateTradingWithdrawRequest) {
			r.Payload.AmountE18.Hi, r.Payload.AmountE18.Lo = 0, 0
		}),
			code: invalidAmount, msg: assetGroup},
		{name: "restored external without an address, amount 0", call: prepared(func(r *chainwithdrawv1.CreateTradingWithdrawRequest) {
			r.Payload.Action, r.Payload.DestinationChainId = chainwithdrawv1.TradingWithdrawAction_TO_EXTERNAL_CHAIN, 3
			r.Payload.AmountE18.Hi, r.Payload.AmountE18.Lo = 0, 0
		}), code: invalidAmount, msg: assetGroup},
		{name: "restored external without an address", call: prepared(func(r *chainwithdrawv1.CreateTradingWithdrawRequest) {
			r.Payload.Action, r.Payload.DestinationChainId = chainwithdrawv1.TradingWithdrawAction_TO_EXTERNAL_CHAIN, 3
		}), code: "ERROR_CODE_INVALID_DESTINATION_ADDRESS", msg: externalGroup},
		{name: "restored short signature, nonce 0", call: prepared(func(r *chainwithdrawv1.CreateTradingWithdrawRequest) {
			r.PayloadSignature, r.Payload.Nonce.Hi, r.Payload.Nonce.Lo = make([]byte, 10), 0, 0
		}), code: invalidRequest, msg: sealGroup},
		{name: "restored nonce 0", call: prepared(func(r *chainwithdrawv1.CreateTradingWithdrawRequest) { r.Payload.Nonce.Hi, r.Payload.Nonce.Lo = 0, 0 }),
			code: invalidRequest, msg: sealGroup},
		{name: "restored nonce missing", call: prepared(func(r *chainwithdrawv1.CreateTradingWithdrawRequest) { r.Payload.Nonce = nil }),
			code: invalidRequest, msg: sealGroup, path: "payload.nonce", rule: "required"},
		{name: "restored funding with a chain", call: prepared(func(r *chainwithdrawv1.CreateTradingWithdrawRequest) { r.Payload.DestinationChainId = 5 }),
			code: "ERROR_CODE_INVALID_DESTINATION_CHAIN", msg: "destination_chain_id must be omitted for trading to funding withdrawals"},
		{name: "restored without a signature, asset 0", call: prepared(func(r *chainwithdrawv1.CreateTradingWithdrawRequest) { r.PayloadSignature, r.Payload.AssetId = nil, 0 }),
			code: invalidRequest, msg: assetGroup, path: "payload.asset_id", rule: "uint32.gt"},
		{name: "restored nonce 0, deadline_ts_sec 0", call: prepared(func(r *chainwithdrawv1.CreateTradingWithdrawRequest) {
			r.Payload.Nonce.Hi, r.Payload.Nonce.Lo, r.Payload.DeadlineTsSec = 0, 0, 0
		}), code: invalidRequest, msg: sealGroup, path: "payload.deadline_ts_sec", rule: "uint64.gt"},
		{name: "restored amount 0, idempotency_key empty", call: prepared(func(r *chainwithdrawv1.CreateTradingWithdrawRequest) {
			r.Payload.AmountE18.Hi, r.Payload.AmountE18.Lo, r.Payload.IdempotencyKey = 0, 0, ""
		}), code: invalidRequest, msg: sealGroup, path: "payload.idempotency_key", rule: "string.min_len"},
	})
}

// An internal transfer refused before sending carries the code the internal
// transfer API answers, and one with several mistakes is refused for the
// first the API meets: the request's schema (a batch's legs before its
// idempotency_key, a leg's destination before its asset), then the
// handler's checks (an amount of 0).
func TestInternalTransferRefusalsCarryTheAPIsCodeAndSendNothing(t *testing.T) {
	factory, sent := newUnreachableFactory(t)
	transfers := NewInternalTransfersService(factory, nil, nil)
	ctx := context.Background()
	amount := models.AssetAmountFromDecimal("1")
	zero := models.AssetAmountFromDecimal("0")
	str := func(v string) *string { return &v }
	account := publicid.Format(publicid.Account, 8)
	create := func(quantity models.AssetAmountInput, key string, sub, toAccount, toSubaccount *string) func() error {
		return func() error {
			_, err := transfers.Create(ctx, 7, quantity, key, nil, sub, toAccount, toSubaccount, nil, nil)
			return err
		}
	}
	leg := func(edit func(*models.InternalTransferBatchLeg)) models.InternalTransferBatchLeg {
		l := models.InternalTransferBatchLeg{AssetID: 7, Quantity: amount, DestinationAccountID: &account}
		edit(&l)
		return l
	}
	batch := func(key string, legs ...models.InternalTransferBatchLeg) func() error {
		return func() error {
			_, err := transfers.CreateBatch(ctx, legs, key)
			return err
		}
	}
	keep := func(*models.InternalTransferBatchLeg) {}
	long := strings.Repeat("k", 129)
	const (
		oneDestination = "create requires exactly one destination"
		keyMsg         = "idempotency_key is required"
	)
	requireCodedRefusals(t, sent, []codedRefusal{
		{name: "create without a destination", call: create(amount, "k", nil, nil, nil), code: invalidRequest, msg: oneDestination, path: "destination", rule: "required"},
		{name: "create with two destinations", call: create(amount, "k", nil, &account, &account), msg: oneDestination},
		{name: "create destination account 0", call: create(amount, "k", nil, str(publicid.Format(publicid.Account, 0)), nil),
			code: invalidRequest, msg: "destination_account_id must be a non-zero \"acc_\" public ID", path: "destination_account_id", rule: "fixed64.gt"},
		{name: "create destination sub-account 0", call: create(amount, "k", nil, nil, str(publicid.Format(publicid.Account, 0))),
			code: invalidRequest, msg: "destination_subaccount_id must be a non-zero \"acc_\" public ID", path: "destination_subaccount_id", rule: "fixed64.gt"},
		{name: "create destination account malformed", call: create(amount, "k", nil, str("acc_0OIl"), nil),
			code: "ERROR_CODE_INVALID_DESTINATION", msg: "destination_account_id " + notBase58},
		{name: "create idempotency_key empty", call: create(amount, "", nil, &account, nil), code: invalidRequest, msg: keyMsg, path: "idempotency_key", rule: "string.min_len"},
		{name: "create idempotency_key blank", call: create(amount, "  ", nil, &account, nil), code: invalidRequest, msg: keyMsg},
		{name: "create amount 0", call: create(zero, "k", nil, &account, nil), code: invalidAmount, msg: "quantity must be positive"},
		{name: "create sub-account malformed", call: create(amount, "k", str("acc_0OIl"), &account, nil), code: badSubaccount, msg: "sub_account_id " + notBase58},
		{name: "create sub-account 0", call: create(amount, "k", str(publicid.Format(publicid.Account, 0)), &account, nil), msg: "sub_account_id must be a non-zero \"acc_\" public ID"},
		{name: "create idempotency_key empty, amount 0", call: create(zero, "", nil, &account, nil), code: invalidRequest, msg: keyMsg, path: "idempotency_key", rule: "string.min_len"},
		{name: "create destination account 0, idempotency_key blank", call: create(amount, "  ", nil, str(publicid.Format(publicid.Account, 0)), nil),
			code: invalidRequest, msg: "destination_account_id must be a non-zero \"acc_\" public ID", path: "destination_account_id", rule: "fixed64.gt"},

		{name: "create asset 0", call: func() error {
			_, err := transfers.Create(ctx, 0, amount, "k", nil, nil, &account, nil, nil, nil)
			return err
		}, code: invalidRequest, msg: "asset_id is required", path: "asset_id", rule: "uint32.gt"},
		{name: "create asset 0, idempotency_key empty", call: func() error {
			_, err := transfers.Create(ctx, 0, amount, "", nil, nil, &account, nil, nil, nil)
			return err
		}, code: invalidRequest, msg: "asset_id is required", path: "asset_id", rule: "uint32.gt"},
		{name: "create idempotency_key too long", call: create(amount, long, nil, &account, nil),
			code: invalidRequest, msg: "idempotency_key must be at most 128 characters", path: "idempotency_key", rule: "string.max_len"},
		{name: "create with two destinations, idempotency_key empty", call: create(amount, "", nil, &account, &account), msg: oneDestination},
		{name: "create sub-account malformed, idempotency_key blank", call: create(amount, "  ", str("acc_0OIl"), &account, nil), code: badSubaccount, msg: "sub_account_id " + notBase58},
		{name: "create sub-account 0, idempotency_key empty", call: create(amount, "", str(publicid.Format(publicid.Account, 0)), &account, nil),
			code: invalidRequest, msg: keyMsg, path: "idempotency_key", rule: "string.min_len"},
		{name: "create idempotency_key blank, amount 0", call: create(zero, "  ", nil, &account, nil), code: invalidRequest, msg: keyMsg},
		{name: "create amount 0, destination account malformed", call: create(zero, "k", nil, str("acc_0OIl"), nil), code: invalidAmount, msg: "quantity must be positive"},

		{name: "batch of no legs", call: batch("k"), code: invalidRequest, msg: "a batch takes at least 1 leg, not 0", path: "legs", rule: "repeated.min_items"},
		{name: "batch leg asset 0", call: batch("k", leg(func(l *models.InternalTransferBatchLeg) { l.AssetID = 0 })),
			code: invalidRequest, msg: "legs[0]: asset_id is required", path: "legs[0].asset_id", rule: "uint32.gt"},
		{name: "batch leg without a destination", call: batch("k", leg(func(l *models.InternalTransferBatchLeg) { l.DestinationAccountID = nil })),
			code: invalidRequest, msg: "legs[0]: " + oneDestination, path: "legs[0].destination", rule: "required"},
		{name: "batch leg amount 0", call: batch("k", leg(func(l *models.InternalTransferBatchLeg) { l.Quantity = zero })),
			code: invalidAmount, msg: "legs[0]: quantity must be positive"},
		{name: "batch idempotency_key empty", call: batch("", leg(keep)), code: invalidRequest, msg: keyMsg, path: "idempotency_key", rule: "string.min_len"},
		{name: "batch idempotency_key too long", call: batch(long, leg(keep)), code: invalidRequest, msg: "idempotency_key must be at most 128 characters", path: "idempotency_key", rule: "string.max_len"},
		{name: "batch idempotency_key empty, leg asset 0", call: batch("", leg(func(l *models.InternalTransferBatchLeg) { l.AssetID = 0 })),
			code: invalidRequest, msg: "legs[0]: asset_id is required", path: "legs[0].asset_id", rule: "uint32.gt"},
		{name: "batch leg asset 0 and without a destination", call: batch("k", leg(func(l *models.InternalTransferBatchLeg) { l.AssetID, l.DestinationAccountID = 0, nil })),
			code: invalidRequest, msg: "legs[0]: " + oneDestination, path: "legs[0].destination", rule: "required"},
		{name: "batch leg amount 0, later leg asset 0", call: batch("k", leg(func(l *models.InternalTransferBatchLeg) { l.Quantity = zero }), leg(func(l *models.InternalTransferBatchLeg) { l.AssetID = 0 })),
			code: invalidRequest, msg: "legs[1]: asset_id is required", path: "legs[1].asset_id", rule: "uint32.gt"},
		{name: "batch idempotency_key empty, leg amount 0", call: batch("", leg(func(l *models.InternalTransferBatchLeg) { l.Quantity = zero })),
			code: invalidRequest, msg: keyMsg, path: "idempotency_key", rule: "string.min_len"},

		{name: "batch idempotency_key blank, leg amount 0", call: batch("  ", leg(func(l *models.InternalTransferBatchLeg) { l.Quantity = zero })),
			code: invalidRequest, msg: keyMsg},
		{name: "batch leg sub-account malformed", call: batch("k", leg(func(l *models.InternalTransferBatchLeg) { l.SubAccountID = str("acc_0OIl") })),
			code: badSubaccount, msg: "legs[0]: sub_account_id " + notBase58},
		{name: "batch leg destination account 0", call: batch("k", leg(func(l *models.InternalTransferBatchLeg) {
			l.DestinationAccountID = str(publicid.Format(publicid.Account, 0))
		})),
			code: invalidRequest, msg: "legs[0]: destination_account_id must be a non-zero \"acc_\" public ID", path: "legs[0].destination_account_id", rule: "fixed64.gt"},
		{name: "batch leg destination account malformed", call: batch("k", leg(func(l *models.InternalTransferBatchLeg) { l.DestinationAccountID = str("acc_0OIl") })),
			code: "ERROR_CODE_INVALID_DESTINATION", msg: "legs[0]: destination_account_id " + notBase58},
		{name: "batch leg amount 0, later leg sub-account malformed", call: batch("k", leg(func(l *models.InternalTransferBatchLeg) { l.Quantity = zero }), leg(func(l *models.InternalTransferBatchLeg) { l.SubAccountID = str("acc_0OIl") })),
			code: badSubaccount, msg: "legs[1]: sub_account_id " + notBase58},
		{name: "batch read by key, leg asset 0", call: func() error {
			_, err := transfers.GetBatchByKey(ctx, "k", []models.InternalTransferBatchLeg{leg(func(l *models.InternalTransferBatchLeg) { l.AssetID = 0 })})
			return err
		}, msg: "legs[0]: asset_id is required"},
		{name: "batch abandon matching, leg amount 0", call: func() error {
			_, err := transfers.AbandonBatchMatching(ctx, "k", []models.InternalTransferBatchLeg{leg(func(l *models.InternalTransferBatchLeg) { l.Quantity = zero })})
			return err
		}, msg: "legs[0]: quantity must be positive"},

		{name: "batch read request_id empty", call: func() error {
			_, err := transfers.GetBatch(ctx, "")
			return err
		}, code: invalidRequest, msg: "request_id must match ^[1-9][0-9]*$", rule: "message.oneof"},
		{name: "batch read request_id malformed", call: func() error {
			_, err := transfers.GetBatch(ctx, "abc")
			return err
		}, code: invalidRequest, msg: "request_id must match ^[1-9][0-9]*$", path: "request_id", rule: "string.pattern"},
		// The batch read's request_id is at most 39 characters, where the
		// single transfer read's is 128.
		{name: "batch read request_id too long", call: func() error {
			_, err := transfers.GetBatch(ctx, "1"+strings.Repeat("0", 39))
			return err
		}, code: invalidRequest, msg: "request_id must be at most 39 characters", path: "request_id", rule: "string.max_len"},
		{name: "batch read by key empty", call: func() error {
			_, err := transfers.GetBatchByKey(ctx, "", nil)
			return err
		}, code: invalidRequest, msg: keyMsg, rule: "message.oneof"},
		{name: "batch read by key blank", call: func() error {
			_, err := transfers.GetBatchByKey(ctx, "  ", nil)
			return err
		}, code: invalidRequest, msg: keyMsg},
		{name: "batch read by key too long", call: func() error {
			_, err := transfers.GetBatchByKey(ctx, long, nil)
			return err
		}, code: invalidRequest, msg: "idempotency_key must be at most 128 characters", path: "idempotency_key", rule: "string.max_len"},
		{name: "batch abandon key empty", call: func() error {
			_, err := transfers.AbandonBatch(ctx, "")
			return err
		}, code: invalidRequest, msg: keyMsg, path: "idempotency_key", rule: "string.min_len"},
		{name: "batch abandon key too long", call: func() error {
			_, err := transfers.AbandonBatch(ctx, long)
			return err
		}, code: invalidRequest, msg: "idempotency_key must be at most 128 characters", path: "idempotency_key", rule: "string.max_len"},
	})
}
