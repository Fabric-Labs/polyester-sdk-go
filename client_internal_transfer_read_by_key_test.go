package polyester

import (
	"bytes"
	"context"
	stderrors "errors"
	"testing"

	"connectrpc.com/connect"
	"github.com/Fabric-Labs/polyester-sdk-go/codecs"
	sdkerrors "github.com/Fabric-Labs/polyester-sdk-go/errors"
	transferv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/transfer/v1"
	"github.com/Fabric-Labs/polyester-sdk-go/models"
	"github.com/Fabric-Labs/polyester-sdk-go/publicid"
)

func readByKeyLegs() []models.InternalTransferBatchLeg {
	scale, dest, destAccount := 6, " 0x2222222222222222222222222222222222222222 ", publicid.Format(publicid.Account, 42)
	return []models.InternalTransferBatchLeg{
		{AssetID: 1, Quantity: models.AssetAmountFromDecimal("1.5"), QuantityScale: &scale, DestinationSmartAccountAddress: &dest},
		{AssetID: 3, Quantity: models.AssetAmountFromDecimal("0.000001"), QuantityScale: &scale, DestinationAccountID: &destAccount},
	}
}

func acceptedRead(hash []byte) *transferv1.GetInternalTransferBatchResponse {
	return &transferv1.GetInternalTransferBatchResponse{
		RequestId: "92640625967207661803151833376978068587", Status: transferv1.InternalTransferBatchStatus_BATCH_ACCEPTED,
		Legs: []*transferv1.InternalTransferBatchLegResult{
			{LegIndex: 0, Status: transferv1.InternalTransferBatchLegStatus_LEG_CREDITED, TransferId: "tr-a", FlowId: "flow_A", AssetId: 1},
			{LegIndex: 1, Status: transferv1.InternalTransferBatchLegStatus_LEG_CREDITED, TransferId: "tr-b", FlowId: "flow_B", AssetId: 3},
		},
		RequestHash: hash,
	}
}

// GetBatchByKey reads the batch stored under the key, sending the fingerprint
// of the legs as CreateBatch encodes them, and returns the stored request
// fingerprint. It writes nothing: a read never abandons the key.
func TestInternalTransfersGetBatchByKeyMatchesTheCreate(t *testing.T) {
	defaultSub := publicid.Format(publicid.Account, 9000000001)
	api := &contractAPI{batch: acceptAll}
	client := newContractClient(t, api, &defaultSub)
	if _, err := client.InternalTransfers.CreateBatch(context.Background(), readByKeyLegs(), "rebalance-1"); err != nil {
		t.Fatal(err)
	}
	created := api.sent(t)[0].(*transferv1.BatchCreateInternalTransfersRequest)
	want := codecs.InternalTransferBatchRequestHash(created.GetLegs())
	api.batchRead = acceptedRead(want[:])

	got, err := client.InternalTransfers.GetBatchByKey(context.Background(), "rebalance-1", readByKeyLegs())
	if err != nil {
		t.Fatal(err)
	}
	read := api.sent(t)[1].(*transferv1.GetInternalTransferBatchRequest)
	if read.GetIdempotencyKey() != "rebalance-1" || read.GetRequestId() != "" || read.ExpectedRequestHash == nil || !bytes.Equal(read.GetExpectedRequestHash(), want[:]) {
		t.Fatalf("read = %v, want the key and the create's fingerprint %x", read, want)
	}
	if got.Status != "accepted" || len(got.Legs) != 2 || !bytes.Equal(got.RequestHash, want[:]) {
		t.Fatalf("result = %+v", got)
	}

	// Without legs it reads the stored batch unchecked and still returns its
	// fingerprint, to compare later.
	if _, err := client.InternalTransfers.GetBatchByKey(context.Background(), "rebalance-1", nil); err != nil {
		t.Fatal(err)
	}
	if unchecked := api.sent(t)[2].(*transferv1.GetInternalTransferBatchRequest); unchecked.ExpectedRequestHash != nil {
		t.Fatalf("a read without legs sent a fingerprint: %v", unchecked)
	}
	// GetBatch by request ID is unchanged: no fingerprint either way.
	api.batchRead.RequestHash = nil
	byID, err := client.InternalTransfers.GetBatch(context.Background(), "92640625967207661803151833376978068587")
	if err != nil || byID.RequestHash != nil {
		t.Fatalf("GetBatch = %+v, %v", byID, err)
	}
}

// A stored batch from another request is refused with
// BATCH_REQUEST_HASH_MISMATCH; a key no batch was submitted under answers
// NOT_FOUND; an abandoned key reads "abandoned" with no fingerprint. None is
// retryable, and none writes anything.
func TestInternalTransfersGetBatchByKeyRefusals(t *testing.T) {
	api := &contractAPI{batchReadErr: transferRefusal(connect.CodeFailedPrecondition, transferv1.ErrorCode_ERROR_CODE_BATCH_REQUEST_HASH_MISMATCH)}
	client := newContractClient(t, api, nil)
	_, err := client.InternalTransfers.GetBatchByKey(context.Background(), "k", readByKeyLegs())
	if !sdkerrors.IsBatchRequestHashMismatch(err) || sdkerrors.IsRetryable(err) || sdkerrors.MutationOutcomeUnknown(err) {
		t.Fatalf("mismatch: err = %T %v", err, err)
	}

	api.batchReadErr = transferRefusal(connect.CodeNotFound, transferv1.ErrorCode_ERROR_CODE_NOT_FOUND)
	_, err = client.InternalTransfers.GetBatchByKey(context.Background(), "unused", nil)
	var apiErr *sdkerrors.APIError
	if !stderrors.As(err, &apiErr) || apiErr.Code != "ERROR_CODE_NOT_FOUND" || sdkerrors.IsRetryable(err) || sdkerrors.IsBatchRequestHashMismatch(err) {
		t.Fatalf("unknown key: err = %T %v", err, err)
	}

	api.batchReadErr = nil
	api.batchRead = &transferv1.GetInternalTransferBatchResponse{Status: transferv1.InternalTransferBatchStatus_BATCH_ABANDONED}
	got, err := client.InternalTransfers.GetBatchByKey(context.Background(), "abandoned-1", readByKeyLegs())
	if err != nil || got.Status != "abandoned" || got.RequestID != "" || len(got.Legs) != 0 || got.RequestHash != nil {
		t.Fatalf("abandoned key: %+v, %v", got, err)
	}
	for _, msg := range api.sent(t) {
		if _, ok := msg.(*transferv1.GetInternalTransferBatchRequest); !ok {
			t.Fatalf("a read sent %T", msg)
		}
	}
}

// A read by key whose reply has no 32-byte fingerprint, or an abandoned reply
// with one, breaks the contract; a bad key or bad legs are refused before
// sending.
func TestInternalTransfersGetBatchByKeyChecks(t *testing.T) {
	api := &contractAPI{}
	client := newContractClient(t, api, nil)
	for name, reply := range map[string]*transferv1.GetInternalTransferBatchResponse{
		"no fingerprint":           acceptedRead(nil),
		"short fingerprint":        acceptedRead(make([]byte, 31)),
		"abandoned with one":       {Status: transferv1.InternalTransferBatchStatus_BATCH_ABANDONED, RequestHash: make([]byte, 32)},
		"abandoned with legs":      {Status: transferv1.InternalTransferBatchStatus_BATCH_ABANDONED, Legs: acceptedRead(nil).Legs},
		"abandoned with a request": {Status: transferv1.InternalTransferBatchStatus_BATCH_ABANDONED, RequestId: "1"},
	} {
		api.batchRead = reply
		_, err := client.InternalTransfers.GetBatchByKey(context.Background(), "k", nil)
		var contract *sdkerrors.ResponseContractError
		if !stderrors.As(err, &contract) {
			t.Fatalf("%s: err = %T %v, want a response contract error", name, err, err)
		}
	}
	before := len(api.sent(t))
	noAsset := readByKeyLegs()[:1]
	noAsset[0].AssetID = 0
	for name, call := range map[string]func() error{
		"empty key": func() error {
			_, err := client.InternalTransfers.GetBatchByKey(context.Background(), "", nil)
			return err
		},
		"empty legs": func() error {
			_, err := client.InternalTransfers.GetBatchByKey(context.Background(), "k", []models.InternalTransferBatchLeg{})
			return err
		},
		"leg without an asset": func() error {
			_, err := client.InternalTransfers.GetBatchByKey(context.Background(), "k", noAsset)
			return err
		},
	} {
		var validation *sdkerrors.ValidationError
		if err := call(); !stderrors.As(err, &validation) {
			t.Fatalf("%s: err = %T %v, want refused before sending", name, err, err)
		}
	}
	if len(api.sent(t)) != before {
		t.Fatal("a refused read was sent")
	}
}

// A checked read (one sending expected_request_hash) whose reply carries
// another 32-byte request_hash breaks the contract: it never answers another
// batch's outcome. An unchecked read returns the stored hash as sent.
func TestInternalTransfersGetBatchByKeyChecksTheReturnedFingerprint(t *testing.T) {
	other := bytes.Repeat([]byte{0xab}, 32)
	api := &contractAPI{batchRead: acceptedRead(other)}
	client := newContractClient(t, api, nil)
	_, err := client.InternalTransfers.GetBatchByKey(context.Background(), "rebalance-1", readByKeyLegs())
	var contract *sdkerrors.ResponseContractError
	if !stderrors.As(err, &contract) || sdkerrors.IsBatchRequestHashMismatch(err) {
		t.Fatalf("checked read of another request's batch: err = %T %v, want a response contract error", err, err)
	}
	got, err := client.InternalTransfers.GetBatchByKey(context.Background(), "rebalance-1", nil)
	if err != nil || !bytes.Equal(got.RequestHash, other) {
		t.Fatalf("unchecked read = %+v, %v", got, err)
	}
}
