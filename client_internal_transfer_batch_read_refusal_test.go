package polyester

import (
	"context"
	stderrors "errors"
	"testing"

	"connectrpc.com/connect"
	sdkerrors "github.com/Fabric-Labs/polyester-sdk-go/errors"
	transferv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/transfer/v1"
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
