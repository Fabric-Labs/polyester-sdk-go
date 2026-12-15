package services

import (
	"context"
	"testing"

	"github.com/Fabric-Labs/polyester-sdk-go/models"
	"github.com/Fabric-Labs/polyester-sdk-go/publicid"
)

// An abandon's blank idempotency key is refused before sending, as the API
// refuses it in its handler after the key's length rules, and before the
// legs of a matching abandon, which only make the fingerprint it sends.
func TestAbandonBatchBlankKeyIsRefusedAsTheAPIRefusesIt(t *testing.T) {
	factory, sent := newUnreachableFactory(t)
	transfers := NewInternalTransfersService(factory, nil, nil)
	ctx := context.Background()
	account := publicid.Format(publicid.Account, 8)
	leg := models.InternalTransferBatchLeg{AssetID: 7, Quantity: models.AssetAmountFromDecimal("1"), DestinationAccountID: &account}
	zeroLeg := leg
	zeroLeg.Quantity = models.AssetAmountFromDecimal("0")
	const keyMsg = "idempotency_key is required"
	requireCodedRefusals(t, sent, []codedRefusal{
		{name: "abandon key blank", call: func() error {
			_, err := transfers.AbandonBatch(ctx, "   ")
			return err
		}, code: invalidRequest, msg: keyMsg},
		{name: "abandon matching key blank", call: func() error {
			_, err := transfers.AbandonBatchMatching(ctx, " \t ", []models.InternalTransferBatchLeg{leg})
			return err
		}, code: invalidRequest, msg: keyMsg},
		{name: "abandon matching key blank, leg amount 0", call: func() error {
			_, err := transfers.AbandonBatchMatching(ctx, "  ", []models.InternalTransferBatchLeg{zeroLeg})
			return err
		}, code: invalidRequest, msg: keyMsg},
		{name: "abandon matching key empty", call: func() error {
			_, err := transfers.AbandonBatchMatching(ctx, "", []models.InternalTransferBatchLeg{leg})
			return err
		}, code: invalidRequest, msg: keyMsg, path: "idempotency_key", rule: "string.min_len"},
	})
}

// A smart account address that is the only destination is sent as given, so
// the API's schema refuses an empty one on its own field, and its handler a
// blank one, which it trims to no address. With another destination it is
// still dropped (see TestInternalTransferDestination).
func TestTransferEmptySmartAccountAddressIsRefusedOnItsField(t *testing.T) {
	factory, sent := newUnreachableFactory(t)
	transfers := NewInternalTransfersService(factory, nil, nil)
	ctx := context.Background()
	amount := models.AssetAmountFromDecimal("1")
	zero := models.AssetAmountFromDecimal("0")
	str := func(v string) *string { return &v }
	create := func(quantity models.AssetAmountInput, key string, address *string) func() error {
		return func() error {
			_, err := transfers.Create(ctx, 7, quantity, key, nil, nil, nil, nil, address, nil)
			return err
		}
	}
	batch := func(address *string, quantity models.AssetAmountInput, assetID uint32) func() error {
		return func() error {
			_, err := transfers.CreateBatch(ctx, []models.InternalTransferBatchLeg{{AssetID: assetID, Quantity: quantity, DestinationSmartAccountAddress: address}}, "k")
			return err
		}
	}
	const (
		emptyMsg = "destination_smart_account_address is required"
		blankMsg = "destination_smart_account_address is not a valid smart account address"
		invalid  = "ERROR_CODE_INVALID_DESTINATION"
	)
	requireCodedRefusals(t, sent, []codedRefusal{
		{name: "create address empty", call: create(amount, "k", str("")),
			code: invalidRequest, msg: emptyMsg, path: "destination_smart_account_address", rule: "string.min_len"},
		{name: "create address empty, idempotency_key empty", call: create(amount, "", str("")),
			code: invalidRequest, msg: emptyMsg, path: "destination_smart_account_address", rule: "string.min_len"},
		{name: "create no destination", call: create(amount, "k", nil),
			code: invalidRequest, msg: "create requires exactly one destination", path: "destination", rule: "required"},
		{name: "create address blank", call: create(amount, "k", str("  ")), code: invalid, msg: blankMsg},
		{name: "create address blank, amount 0", call: create(zero, "k", str("  ")), code: invalidAmount, msg: "quantity must be positive"},
		{name: "create address blank, idempotency_key empty", call: create(amount, "", str(" ")),
			code: invalidRequest, msg: "idempotency_key is required", path: "idempotency_key", rule: "string.min_len"},
		{name: "batch leg address empty", call: batch(str(""), amount, 7),
			code: invalidRequest, msg: "legs[0]: " + emptyMsg, path: "legs[0].destination_smart_account_address", rule: "string.min_len"},
		{name: "batch leg address empty, asset 0", call: batch(str(""), amount, 0),
			code: invalidRequest, msg: "legs[0]: " + emptyMsg, path: "legs[0].destination_smart_account_address", rule: "string.min_len"},
		{name: "batch leg address blank", call: batch(str("\t"), amount, 7), code: invalid, msg: "legs[0]: " + blankMsg},
	})
}
