package polyester

import (
	"context"
	stderrors "errors"
	"testing"

	"connectrpc.com/connect"
	sdkerrors "github.com/Fabric-Labs/polyester-sdk-go/errors"
	transferv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/transfer/v1"
	"github.com/Fabric-Labs/polyester-sdk-go/models"
)

func refusedRead(requestID string, hash []byte) *transferv1.GetInternalTransferBatchResponse {
	return &transferv1.GetInternalTransferBatchResponse{
		RequestId: requestID, Status: transferv1.InternalTransferBatchStatus_BATCH_REFUSED,
		Legs: []*transferv1.InternalTransferBatchLegResult{
			{LegIndex: 0, Status: transferv1.InternalTransferBatchLegStatus_LEG_NOT_MOVED, AssetId: 1},
			{LegIndex: 1, Status: transferv1.InternalTransferBatchLegStatus_LEG_NOT_MOVED, AssetId: 3, ErrorCode: transferv1.ErrorCode_ERROR_CODE_SOURCE_ACCOUNT_INACTIVE},
		},
		RequestHash: hash,
	}
}

// A batch refused before it had a request ID reads by its key only, with an
// empty RequestID; one refused later keeps its request ID, and reads by
// either selector with its per-leg reasons.
func TestInternalTransfersReadARefusedBatch(t *testing.T) {
	hash := make([]byte, 32)
	api := &contractAPI{batchRead: refusedRead("", hash)}
	client := newContractClient(t, api, nil)
	byKey, err := client.InternalTransfers.GetBatchByKey(context.Background(), "rebalance-42", nil)
	if err != nil || byKey.Status != "refused" || byKey.RequestID != "" || len(byKey.Legs) != 2 ||
		byKey.Legs[1].Status != "not_moved" || byKey.Legs[1].ErrorCode == "" {
		t.Fatalf("by key = %+v, %v", byKey, err)
	}

	const requestID = "92640625967207661803151833376978068587"
	api.batchRead = refusedRead(requestID, hash)
	if byKey, err = client.InternalTransfers.GetBatchByKey(context.Background(), "rebalance-42", nil); err != nil || byKey.RequestID != requestID || byKey.Status != "refused" {
		t.Fatalf("by key, with a request ID = %+v, %v", byKey, err)
	}
	api.batchRead = refusedRead(requestID, nil)
	byID, err := client.InternalTransfers.GetBatch(context.Background(), requestID)
	if err != nil || byID.Status != "refused" || byID.RequestID != requestID || byID.Legs[1].ErrorCode != byKey.Legs[1].ErrorCode {
		t.Fatalf("by ID = %+v, %v", byID, err)
	}
}

// A refused batch is final whatever code its legs carry. FUNDS_LOCK_CONFLICT and
// INSUFFICIENT_FUNDS can leave a call's outcome unknown as its error, but as a
// refused leg's reason they are only that: a create, either read and an abandon
// return the refusal, never an error.
func TestInternalTransfersRefusedBatchIsFinalWhateverItsReason(t *testing.T) {
	const requestID = "92640625967207661803151833376978068587"
	ctx := context.Background()
	scale, dest := 18, "0x2222222222222222222222222222222222222222"
	legs := []models.InternalTransferBatchLeg{{AssetID: 1, Quantity: models.AssetAmountFromDecimal("1"), QuantityScale: &scale, DestinationSmartAccountAddress: &dest}}
	for code, label := range map[transferv1.ErrorCode]string{
		transferv1.ErrorCode_ERROR_CODE_FUNDS_LOCK_CONFLICT: "funds_lock_conflict",
		transferv1.ErrorCode_ERROR_CODE_INSUFFICIENT_FUNDS:  "insufficient_funds",
	} {
		refused := transferv1.InternalTransferBatchStatus_BATCH_REFUSED
		stored := []*transferv1.InternalTransferBatchLegResult{{Status: transferv1.InternalTransferBatchLegStatus_LEG_NOT_MOVED, AssetId: 1, ErrorCode: code}}
		api := &contractAPI{
			batch: func(*transferv1.BatchCreateInternalTransfersRequest) *transferv1.BatchCreateInternalTransfersResponse {
				return &transferv1.BatchCreateInternalTransfersResponse{RequestId: requestID, Status: refused, Legs: stored}
			},
			batchRead: &transferv1.GetInternalTransferBatchResponse{RequestId: requestID, Status: refused, Legs: stored, RequestHash: make([]byte, 32)},
			abandon: func(*transferv1.AbandonInternalTransferBatchRequest) (*transferv1.AbandonInternalTransferBatchResponse, error) {
				return &transferv1.AbandonInternalTransferBatchResponse{RequestId: requestID, Status: refused, Legs: stored}, nil
			},
		}
		transfers := newContractClient(t, api, nil).InternalTransfers
		for name, call := range map[string]func() (models.InternalTransferBatchResult, error){
			"CreateBatch":   func() (models.InternalTransferBatchResult, error) { return transfers.CreateBatch(ctx, legs, "k") },
			"GetBatch":      func() (models.InternalTransferBatchResult, error) { return transfers.GetBatch(ctx, requestID) },
			"GetBatchByKey": func() (models.InternalTransferBatchResult, error) { return transfers.GetBatchByKey(ctx, "k", nil) },
			"AbandonBatch":  func() (models.InternalTransferBatchResult, error) { return transfers.AbandonBatch(ctx, "k") },
		} {
			got, err := call()
			if err != nil || got.Status != "refused" || len(got.Legs) != 1 || got.Legs[0].Status != "not_moved" || got.Legs[0].ErrorCode != label {
				t.Errorf("%s, %s: %+v, %v", label, name, got, err)
			}
		}
	}
}

// A source sub-account whose owner the server cannot verify answers
// UNAVAILABLE by key: a *errors.ServerError naming the code, never a refusal
// of the batch or of the caller's access, read again with either selector.
func TestInternalTransfersGetBatchByKeyUnavailable(t *testing.T) {
	api := &contractAPI{batchReadErr: transferRefusal(connect.CodeUnavailable, transferv1.ErrorCode_ERROR_CODE_SERVICE_UNAVAILABLE)}
	client := newContractClient(t, api, nil)
	_, err := client.InternalTransfers.GetBatchByKey(context.Background(), "rebalance-42", nil)
	var server *sdkerrors.ServerError
	if !stderrors.As(err, &server) || server.Code != "ERROR_CODE_SERVICE_UNAVAILABLE" || sdkerrors.IsBatchRequestHashMismatch(err) {
		t.Fatalf("err = %T %v, want a ServerError with ERROR_CODE_SERVICE_UNAVAILABLE", err, err)
	}
}
