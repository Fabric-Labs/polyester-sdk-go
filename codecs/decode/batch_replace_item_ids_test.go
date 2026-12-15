package decode_test

import (
	"testing"

	"github.com/Fabric-Labs/polyester-sdk-go/codecs/decode"
	orderv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/orders/v1"
)

// Every batch replace item past admission names the order it targeted, and a
// REPLACED one names its successor through the terminal phase too, since
// TERMINAL is the successor (or the amended order) reaching a terminal
// state. Only a rejected item may leave both out.
func TestBatchReplaceItemsRequireTheirOrderIDs(t *testing.T) {
	status := func(phase orderv1.BatchReplacePhase, action orderv1.ModifyActionTaken, old, replacement uint64) func() error {
		return func() error {
			_, err := decode.BatchReplaceStatusFromProto(&orderv1.GetBatchReplaceStatusResponse{
				BatchRequestId: 1, AdmissionStatus: orderv1.BatchReplaceAdmissionStatus_BATCH_REPLACE_ADMISSION_STATUS_ADMITTED, AcceptedCount: 1,
				Items: []*orderv1.BatchReplaceStatusItem{{Phase: phase, ActionTaken: action, OldOrderId: old, ReplacementOrderId: replacement}},
			})
			return err
		}
	}
	admission := func(itemStatus orderv1.BatchReplaceItemAdmissionStatus, action orderv1.ModifyActionTaken, old, replacement uint64) func() error {
		return func() error {
			resp := &orderv1.BatchReplaceOrdersResponse{
				BatchRequestId: 1, Status: orderv1.BatchReplaceAdmissionStatus_BATCH_REPLACE_ADMISSION_STATUS_ADMITTED, AcceptedCount: 1,
				Results: []*orderv1.BatchReplaceAdmissionItem{{Status: itemStatus, ActionTaken: action, OldOrderId: old, ReplacementOrderId: replacement}},
			}
			if itemStatus == orderv1.BatchReplaceItemAdmissionStatus_BATCH_REPLACE_ITEM_ADMISSION_STATUS_REJECTED {
				resp.Status, resp.AcceptedCount, resp.RejectedCount = orderv1.BatchReplaceAdmissionStatus_BATCH_REPLACE_ADMISSION_STATUS_REJECTED, 0, 1
			}
			_, err := decode.BatchReplaceFromProto(resp)
			return err
		}
	}
	const (
		admittedPhase = orderv1.BatchReplacePhase_BATCH_REPLACE_PHASE_ADMITTED
		workingPhase  = orderv1.BatchReplacePhase_BATCH_REPLACE_PHASE_WORKING
		terminalPhase = orderv1.BatchReplacePhase_BATCH_REPLACE_PHASE_TERMINAL
		rejectedPhase = orderv1.BatchReplacePhase_BATCH_REPLACE_PHASE_REJECTED
		admitted      = orderv1.BatchReplaceItemAdmissionStatus_BATCH_REPLACE_ITEM_ADMISSION_STATUS_ADMITTED
		refused       = orderv1.BatchReplaceItemAdmissionStatus_BATCH_REPLACE_ITEM_ADMISSION_STATUS_REJECTED
		replaced      = orderv1.ModifyActionTaken_REPLACED
		amended       = orderv1.ModifyActionTaken_AMENDED
		none          = orderv1.ModifyActionTaken_MODIFY_ACTION_UNSPECIFIED
	)
	requireContractRefusals(t, []requiredIDCase{
		{"terminal REPLACED item with successor 0", status(terminalPhase, replaced, 7, 0)},
		{"admitted AMENDED item with old order 0", status(admittedPhase, amended, 0, 0)},
		{"working AMENDED item with old order 0", status(workingPhase, amended, 0, 0)},
		{"terminal AMENDED item with old order 0", status(terminalPhase, amended, 0, 0)},
		{"terminal REPLACED item with old order 0", status(terminalPhase, replaced, 0, 9)},
		{"admission: admitted AMENDED item with old order 0", admission(admitted, amended, 0, 0)},
		{"admission: admitted REPLACED item with old order 0", admission(admitted, replaced, 0, 9)},
	}, []requiredIDCase{
		{"terminal AMENDED item with old order 7 and no successor", status(terminalPhase, amended, 7, 0)},
		{"terminal REPLACED item with successor 9", status(terminalPhase, replaced, 7, 9)},
		{"working REPLACED item with successor 9", status(workingPhase, replaced, 7, 9)},
		{"rejected item without either ID", status(rejectedPhase, none, 0, 0)},
		{"admission: admitted AMENDED item with old order 7", admission(admitted, amended, 7, 0)},
		{"admission: rejected item without either ID", admission(refused, none, 0, 0)},
	})
}
