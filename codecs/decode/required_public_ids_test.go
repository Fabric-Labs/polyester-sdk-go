package decode_test

import (
	"errors"
	"testing"

	"github.com/Fabric-Labs/polyester-sdk-go/codecs/decode"
	sdkerrors "github.com/Fabric-Labs/polyester-sdk-go/errors"
	ledgerrdv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/ledger/read/v1"
	transferv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/transfer/v1"
)

// creditedBatch is an accepted batch of one leg per transfer ID.
func creditedBatch(transferIDs ...string) *transferv1.BatchCreateInternalTransfersResponse {
	resp := &transferv1.BatchCreateInternalTransfersResponse{RequestId: "req-1", Status: transferv1.InternalTransferBatchStatus_BATCH_ACCEPTED}
	for i, id := range transferIDs {
		resp.Legs = append(resp.Legs, &transferv1.InternalTransferBatchLegResult{
			LegIndex: uint32(i), Status: transferv1.InternalTransferBatchLegStatus_LEG_CREDITED, TransferId: id, FlowId: "flow_2",
		})
	}
	return resp
}

// A resolved destination names its accounts by their "acc_" public IDs,
// whether the server sends them bare or already prefixed, so a caller can
// pass them back to the SDK; one the server leaves out stays empty.
func TestResolvedDestinationAccountIDsArePrefixed(t *testing.T) {
	resp := creditedBatch("77001", "77002", "77003")
	resp.Legs[0].Destination = &transferv1.ResolvedDestination{RootAccountPublicId: "AAo8yKqygTg", SubaccountPublicId: "AAo8yKqygTh"}
	resp.Legs[1].Destination = &transferv1.ResolvedDestination{RootAccountPublicId: "acc_AAo8yKqygTg", SubaccountPublicId: "acc_AAo8yKqygTh"}
	resp.Legs[2].Destination = &transferv1.ResolvedDestination{SmartAccountAddress: "0x2222222222222222222222222222222222222222"}
	got, err := decode.InternalTransferBatchFromProto(resp, 3)
	if err != nil {
		t.Fatal(err)
	}
	for i, want := range [][2]string{{"acc_AAo8yKqygTg", "acc_AAo8yKqygTh"}, {"acc_AAo8yKqygTg", "acc_AAo8yKqygTh"}, {"", ""}} {
		dest := got.Legs[i].Destination
		if dest == nil || dest.RootAccountPublicID != want[0] || dest.SubaccountPublicID != want[1] {
			t.Errorf("leg %d destination = %+v; want root %q, sub-account %q", i, dest, want[0], want[1])
		}
	}
	if got.Legs[0].TransferID != "xfr_Ptc" {
		t.Errorf("leg 0 transfer ID = %q; want xfr_Ptc", got.Legs[0].TransferID)
	}
}

// A required transfer or dust conversion ID the wire carries as decimal
// text names nothing when it is "0", as when it is empty: the reply breaks
// the contract and is refused with a ResponseContractError, never decoded
// with an empty ID. The same reply with a real ID decodes.
func TestRequiredDecimalIDsRefuseZero(t *testing.T) {
	processing := func(id string) *transferv1.GetInternalTransferBatchResponse {
		return &transferv1.GetInternalTransferBatchResponse{RequestId: "req-1", Status: transferv1.InternalTransferBatchStatus_BATCH_PROCESSING,
			Legs: []*transferv1.InternalTransferBatchLegResult{{Status: transferv1.InternalTransferBatchLegStatus_LEG_PROCESSING, TransferId: id}}}
	}
	conversion := func(id string) *transferv1.DustConversion {
		return &transferv1.DustConversion{ConversionId: id, State: transferv1.DustConversionState_DUST_CONVERSION_STATE_COMPLETED}
	}
	cases := []struct {
		name   string
		decode func(id string) error
	}{
		{"CreateInternalTransfer", func(id string) error {
			_, err := decode.InternalTransferFromProto(&transferv1.CreateInternalTransferResponse{RequestId: "req-1", TransferId: id})
			return err
		}},
		{"BatchCreateInternalTransfers credited leg", func(id string) error {
			_, err := decode.InternalTransferBatchFromProto(creditedBatch(id), 1)
			return err
		}},
		{"GetInternalTransferBatch processing leg", func(id string) error {
			_, err := decode.InternalTransferBatchFromGet(processing(id), "req-1")
			return err
		}},
		{"ListTransfers", func(id string) error {
			_, err := decode.TransfersListFromProto(&ledgerrdv1.ListTransfersResponse{Transfers: []*ledgerrdv1.TransferRow{{TransferId: id}}})
			return err
		}},
		{"CreateDustConversion", func(id string) error {
			_, err := decode.DustConversionFromCreate(&transferv1.CreateDustConversionResponse{Conversion: conversion(id)})
			return err
		}},
		{"GetDustConversion", func(id string) error {
			_, err := decode.DustConversionFromGet(&transferv1.GetDustConversionResponse{Conversion: conversion(id)})
			return err
		}},
		{"ListDustConversions", func(id string) error {
			_, err := decode.DustConversionsListFromProto(&transferv1.ListDustConversionsResponse{Conversions: []*transferv1.DustConversion{conversion(id)}})
			return err
		}},
	}
	for _, tc := range cases {
		for _, id := range []string{"0", ""} {
			var contract *sdkerrors.ResponseContractError
			if err := tc.decode(id); !errors.As(err, &contract) {
				t.Errorf("%s with ID %q: err = %v; want a ResponseContractError", tc.name, id, err)
			}
		}
		if err := tc.decode("77001"); err != nil {
			t.Errorf("%s with ID 77001: %v", tc.name, err)
		}
	}
}

// A refused batch's legs moved nothing and may carry no transfer ID: an
// empty one or "0" decodes as no ID.
func TestNotMovedLegsMayOmitTheirTransferID(t *testing.T) {
	for _, id := range []string{"", "0"} {
		got, err := decode.InternalTransferBatchFromProto(&transferv1.BatchCreateInternalTransfersResponse{
			Status: transferv1.InternalTransferBatchStatus_BATCH_REFUSED,
			Legs:   []*transferv1.InternalTransferBatchLegResult{{Status: transferv1.InternalTransferBatchLegStatus_LEG_NOT_MOVED, TransferId: id}},
		}, 1)
		if err != nil || got.Legs[0].TransferID != "" {
			t.Errorf("refused leg with transfer ID %q = %+v, %v; want no ID and no error", id, got.Legs, err)
		}
	}
}
