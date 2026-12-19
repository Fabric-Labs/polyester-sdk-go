package services

import (
	"context"
	"strings"
	"testing"

	"github.com/Fabric-Labs/polyester-sdk-go/models"
	"github.com/Fabric-Labs/polyester-sdk-go/publicid"
)

// A transfer, dust conversion or withdraw string that holds NUL (U+0000) is
// refused before sending, as the API refuses it: after the field's own rules
// and before its handler, with ERROR_CODE_INVALID_REQUEST and the message
// "<field path>: must not contain NUL (U+0000)", naming no field violation.
// It covers the strings the SDK already checks locally.
func TestTransferAndWithdrawStringsWithNULAreRefused(t *testing.T) {
	factory, sent := newUnreachableFactory(t)
	transfers := NewInternalTransfersService(factory, nil, nil)
	dust := NewDustConversionsService(factory, nil)
	withdraws := NewWithdrawService(factory, nil)
	ctx := context.Background()
	const nulKey = "batch\x00key"
	nul := func(path string) string { return path + ": must not contain NUL (U+0000)" }
	account := publicid.Format(publicid.Account, 8)
	leg := models.InternalTransferBatchLeg{AssetID: 7, Quantity: models.AssetAmountFromDecimal("1"), DestinationAccountID: &account}
	amount := models.AssetAmountFromDecimal("1")
	deadline := uint64(4_000_000_000)
	sig := []byte("signature")
	requireCodedRefusals(t, sent, []codedRefusal{
		{name: "transfer create", call: func() error {
			_, err := transfers.Create(ctx, 7, amount, nulKey, nil, nil, &account, nil, nil, nil)
			return err
		}, code: invalidRequest, msg: nul("idempotency_key")},
		{name: "transfer batch create", call: func() error {
			_, err := transfers.CreateBatch(ctx, []models.InternalTransferBatchLeg{leg}, nulKey)
			return err
		}, code: invalidRequest, msg: nul("idempotency_key")},
		{name: "transfer get batch by key", call: func() error {
			_, err := transfers.GetBatchByKey(ctx, nulKey, nil)
			return err
		}, code: invalidRequest, msg: nul("idempotency_key")},
		{name: "transfer abandon", call: func() error {
			_, err := transfers.AbandonBatch(ctx, nulKey)
			return err
		}, code: invalidRequest, msg: nul("idempotency_key")},
		{name: "transfer abandon matching", call: func() error {
			_, err := transfers.AbandonBatchMatching(ctx, nulKey, []models.InternalTransferBatchLeg{leg})
			return err
		}, code: invalidRequest, msg: nul("idempotency_key")},
		{name: "dust convert key", call: func() error {
			_, err := dust.Convert(ctx, "q1", nulKey, nil, nil)
			return err
		}, code: invalidRequest, msg: nul("idempotency_key")},
		{name: "dust convert quote", call: func() error {
			_, err := dust.Convert(ctx, "q\x001", "k1", nil, nil)
			return err
		}, code: invalidRequest, msg: nul("quote_id")},
		{name: "withdraw key", call: func() error {
			_, err := withdraws.CreateToFunding(ctx, 7, amount, sig, nulKey, "42", &deadline, nil, nil, "", 0)
			return err
		}, code: invalidRequest, msg: nul("payload.idempotency_key")},
		// Both hold NUL: the address comes first, in the payload's field order.
		{name: "withdraw address before key", call: func() error {
			_, err := withdraws.CreateToExternalChain(ctx, 7, amount, sig, 3, "0xabc\x00", nulKey, "42", &deadline, nil, nil, 0)
			return err
		}, code: invalidRequest, msg: nul("payload.destination_address")},
		// A nonce of 0 is the handler's refusal: NUL in the key is met first.
		{name: "withdraw key before a handler mistake", call: func() error {
			_, err := withdraws.CreateToFunding(ctx, 7, amount, sig, nulKey, "0", &deadline, nil, nil, "", 0)
			return err
		}, code: invalidRequest, msg: nul("payload.idempotency_key")},
		{name: "validate destination", call: func() error {
			_, err := withdraws.ValidateDestination(ctx, 6, "0xabc\x00")
			return err
		}, code: invalidRequest, msg: nul("destination_address")},
	})
}

// The field's own length rule comes before NUL, and characters other than NUL
// are left to the API.
func TestTransferKeyLengthRuleComesBeforeNUL(t *testing.T) {
	factory, _ := newUnreachableFactory(t)
	transfers := NewInternalTransfersService(factory, nil, nil)
	_, err := transfers.AbandonBatch(context.Background(), "\x00"+strings.Repeat("k", 200))
	if err == nil || strings.Contains(err.Error(), "NUL") {
		t.Fatalf("err = %v, want the length rule's refusal", err)
	}
	_, err = transfers.AbandonBatch(context.Background(), "k \x01 é")
	if err != nil && strings.Contains(err.Error(), "NUL") {
		t.Fatalf("err = %v, want no NUL refusal", err)
	}
}
