package decode_test

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/Fabric-Labs/polyester-sdk-go/codecs/decode"
	typev1 "github.com/Fabric-Labs/polyester-sdk-go/gen/polyester/type/v1"
	transferv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/transfer/v1"
	"github.com/Fabric-Labs/polyester-sdk-go/models"
	"github.com/Fabric-Labs/polyester-sdk-go/publicid"
)

func oneTokenReceipt(status transferv1.InternalTransferStatus) *transferv1.CreateInternalTransferResponse {
	return &transferv1.CreateInternalTransferResponse{
		RequestId:  "req",
		TransferId: "xfer",
		AssetId:    7,
		AssetCode:  "USDT",
		AmountE18:  &typev1.U128{Lo: 1_000_000_000_000_000_000},
		Status:     status,
	}
}

// Receipts that differ only in their status decode to different
// results.
func TestInternalTransferReceiptKeepsItsStatus(t *testing.T) {
	decoded := map[transferv1.InternalTransferStatus]models.InternalTransferResult{}
	for _, status := range []transferv1.InternalTransferStatus{
		transferv1.InternalTransferStatus_INTERNAL_TRANSFER_STATUS_ACCEPTED,
		transferv1.InternalTransferStatus_INTERNAL_TRANSFER_STATUS_REJECTED,
		transferv1.InternalTransferStatus_INTERNAL_TRANSFER_STATUS_FAILED,
	} {
		result, err := decode.InternalTransferFromProto(oneTokenReceipt(status))
		if err != nil {
			t.Fatal(err)
		}
		for other, seen := range decoded {
			if reflect.DeepEqual(seen, result) {
				t.Fatalf("%v and %v decode to the same result %+v", other, status, result)
			}
		}
		decoded[status] = result
	}
	for status, want := range map[transferv1.InternalTransferStatus]string{
		transferv1.InternalTransferStatus_INTERNAL_TRANSFER_STATUS_ACCEPTED:    "accepted",
		transferv1.InternalTransferStatus_INTERNAL_TRANSFER_STATUS_REJECTED:    "rejected",
		transferv1.InternalTransferStatus_INTERNAL_TRANSFER_STATUS_FAILED:      "failed",
		transferv1.InternalTransferStatus_INTERNAL_TRANSFER_STATUS_UNSPECIFIED: "",
		transferv1.InternalTransferStatus(42):                                  "UNKNOWN(42)",
	} {
		result, err := decode.InternalTransferFromProto(oneTokenReceipt(status))
		if err != nil || result.Status != want {
			t.Fatalf("%v: status %q err %v, want %q", status, result.Status, err, want)
		}
		qty, qtyErr := result.Quantity.Int64()
		if qtyErr == nil && qty != 1_000_000_000_000_000_000 {
			t.Fatalf("%v: quantity %d", status, qty)
		}
	}
	// A receipt without IDs is still a contract violation, whatever its status.
	missing := oneTokenReceipt(transferv1.InternalTransferStatus_INTERNAL_TRANSFER_STATUS_REJECTED)
	missing.TransferId = ""
	if _, err := decode.InternalTransferFromProto(missing); err == nil {
		t.Fatal("missing transfer_id accepted")
	}
}

// The receipt carries the destination the server resolved, as a batch leg
// does, and when the service accepted the transfer. An account's main account
// is its own root. A reply without either leaves both unset, in JSON too.
func TestInternalTransferReceiptKeepsItsDestinationAndAcceptance(t *testing.T) {
	const acceptedTsNs, address = 1_763_330_000_123_456_789, "0x2222222222222222222222222222222222222222"
	for name, account := range map[string]uint64{"a sub-account": 7, "the main account": 42} {
		msg := oneTokenReceipt(transferv1.InternalTransferStatus_INTERNAL_TRANSFER_STATUS_ACCEPTED)
		msg.AcceptedAtTsNs = acceptedTsNs
		msg.Destination = &transferv1.ResolvedDestination{RootAccountId: 42, AccountId: account, SmartAccountAddress: address}
		got, err := decode.InternalTransferFromProto(msg)
		if err != nil {
			t.Fatal(err)
		}
		want := &models.ResolvedDestination{
			RootAccountID:       publicid.Format(publicid.Account, 42),
			AccountID:           publicid.Format(publicid.Account, account),
			SmartAccountAddress: address,
		}
		if got.AcceptedTsNs != acceptedTsNs || !reflect.DeepEqual(got.Destination, want) {
			t.Fatalf("%s: accepted %d, destination %+v, want %+v", name, got.AcceptedTsNs, got.Destination, want)
		}
	}
	bare, err := decode.InternalTransferFromProto(oneTokenReceipt(transferv1.InternalTransferStatus_INTERNAL_TRANSFER_STATUS_ACCEPTED))
	if err != nil || bare.Destination != nil || bare.AcceptedTsNs != 0 {
		t.Fatalf("receipt without either: %+v, %v", bare, err)
	}
	encoded, err := json.Marshal(bare)
	if err != nil || strings.Contains(string(encoded), "destination") || strings.Contains(string(encoded), "accepted_ts_ns") {
		t.Fatalf("json=%s, %v", encoded, err)
	}
}
