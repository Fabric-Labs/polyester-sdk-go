package decode_test

import (
	"reflect"
	"testing"

	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"

	"github.com/Fabric-Labs/polyester-sdk-go/codecs"
	"github.com/Fabric-Labs/polyester-sdk-go/codecs/decode"
	lifecyclev1 "github.com/Fabric-Labs/polyester-sdk-go/gen/chain/lifecycle/v1"
	zipperv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/chain/zipper/v1"
	"github.com/Fabric-Labs/polyester-sdk-go/models"
)

// completedDepositDetailJSON is a flow detail in the shape the API's JSON
// answer has for a completed deposit: five observed steps, a validation step
// with four vote activities, a transfer step with a Funding credit activity,
// and a ledger settlement step whose activity names its ledger transfer.
const completedDepositDetailJSON = `{"flow": {
 "summary": {
  "flowId": "flow_hrkCBpzj338",
  "flowKind": "KIND_DEPOSIT",
  "currentStep": "FLOW_STEP_SETTLEMENT",
  "isTerminal": true
 },
 "observedSteps": [
  {"sequence": 1, "step": "FLOW_STEP_SOURCE", "assetIds": {"zippedAssetId": 3, "unifiedAssetId": 1},
   "polyesterChainId": 2, "amountE18": {"lo": "5400000000000000000"},
   "milestoneTxRef": "0x01", "milestoneTxChainId": 2, "lifecycleSource": "SOURCE_RELAYER",
   "currentConfirmations": 1, "requiredConfirmations": 1, "occurredAtUnixMs": "1797188190157",
   "blockTimeMovingAverageMs": "12000"},
  {"sequence": 2, "step": "FLOW_STEP_REQUEST", "assetIds": {"zippedAssetId": 3, "unifiedAssetId": 1},
   "polyesterChainId": 2, "amountE18": {"lo": "5400000000000000000"},
   "milestoneTxRef": "0x02", "milestoneTxChainId": 888168, "lifecycleSource": "SOURCE_POLYESTER_CHAIN",
   "occurredAtUnixMs": "1797188192000"},
  {"sequence": 3, "step": "FLOW_STEP_VALIDATION", "assetIds": {"zippedAssetId": 3, "unifiedAssetId": 1},
   "polyesterChainId": 2, "amountE18": {"lo": "5400000000000000000"},
   "milestoneTxRef": "0x05", "milestoneTxChainId": 888168, "lifecycleSource": "SOURCE_POLYESTER_CHAIN",
   "approveCount": 3, "validatorCount": 4, "requiredApprovals": 3, "requiredRejections": 2,
   "occurredAtUnixMs": "1797188195000",
   "activities": [
    {"sequence": 1, "txRef": "0x02", "txChainId": 888168, "occurredAtUnixMs": "1797188192000",
     "lifecycleSource": "SOURCE_POLYESTER_CHAIN", "validatorCount": 4, "requiredApprovals": 3,
     "requiredRejections": 2, "amountE18": {"lo": "5400000000000000000"}},
    {"sequence": 2, "txRef": "0x03", "txChainId": 888168, "occurredAtUnixMs": "1797188195000",
     "lifecycleSource": "SOURCE_POLYESTER_CHAIN", "approveCount": 1, "validatorCount": 4,
     "requiredApprovals": 3, "requiredRejections": 2, "amountE18": {"lo": "5400000000000000000"}},
    {"sequence": 3, "txRef": "0x04", "txChainId": 888168, "occurredAtUnixMs": "1797188195000",
     "lifecycleSource": "SOURCE_POLYESTER_CHAIN", "approveCount": 2, "validatorCount": 4,
     "requiredApprovals": 3, "requiredRejections": 2, "amountE18": {"lo": "5400000000000000000"}},
    {"sequence": 4, "txRef": "0x05", "txChainId": 888168, "occurredAtUnixMs": "1797188195000",
     "lifecycleSource": "SOURCE_POLYESTER_CHAIN", "approveCount": 3, "validatorCount": 4,
     "requiredApprovals": 3, "requiredRejections": 2, "amountE18": {"lo": "5400000000000000000"}}
   ]},
  {"sequence": 4, "step": "FLOW_STEP_TRANSFER", "assetIds": {"zippedAssetId": 3, "unifiedAssetId": 1},
   "polyesterChainId": 2, "amountE18": {"lo": "4680000000000000000"},
   "requestFee": {"assetIds": {"zippedAssetId": 3, "unifiedAssetId": 1}, "amountE18": {"lo": "720000000000000000"},
    "recipientAddress": "0x00000000000000000000000000000000000000f1", "status": "REQUEST_FEE_STATUS_SETTLED"},
   "milestoneTxRef": "0x06", "milestoneTxChainId": 888168, "lifecycleSource": "SOURCE_POLYESTER_CHAIN",
   "occurredAtUnixMs": "1797188199000",
   "activities": [
    {"sequence": 1, "txRef": "0x06", "txChainId": 888168, "occurredAtUnixMs": "1797188199000",
     "lifecycleSource": "SOURCE_POLYESTER_CHAIN", "kind": "ACTIVITY_FUNDING",
     "amountE18": {"lo": "4680000000000000000"}}
   ]},
  {"sequence": 5, "step": "FLOW_STEP_SETTLEMENT", "assetIds": {"unifiedAssetId": 1},
   "polyesterChainId": 2, "amountE18": {"lo": "4680000000000000000"},
   "milestoneTxRef": "333030704870562447072956002232205656728", "lifecycleSource": "SOURCE_LEDGER",
   "occurredAtUnixMs": "1797188201165",
   "activities": [
    {"sequence": 1, "txRef": "333030704870562447072956002232205656728", "occurredAtUnixMs": "1797188201165",
     "lifecycleSource": "SOURCE_LEDGER", "ledgerTransferId": "333030704870562447072956002232205656728"}
   ]}
 ],
 "fromLiveState": false
}}`

// refundedWithdrawDetailJSON is a withdrawal Zipper rejected: its REFUNDED
// step returns the amount net of the kept request fee to the smart account
// that sent it.
const refundedWithdrawDetailJSON = `{"flow": {
 "summary": {
  "flowId": "flow_YbECEsRU1iQ",
  "flowKind": "KIND_WITHDRAW",
  "currentStep": "FLOW_STEP_REFUNDED",
  "isTerminal": true,
  "amountE18": {"lo": "2500000000000001"}
 },
 "observedSteps": [
  {"sequence": 1, "step": "FLOW_STEP_REQUEST", "assetIds": {}, "polyesterChainId": 3,
   "amountE18": {"lo": "2500000000000001"}, "milestoneTxRef": "0x11", "milestoneTxChainId": 888168,
   "lifecycleSource": "SOURCE_POLYESTER_CHAIN", "occurredAtUnixMs": "1797132016000"},
  {"sequence": 3, "step": "FLOW_STEP_REFUNDED", "assetIds": {"zippedAssetId": 4, "unifiedAssetId": 4},
   "polyesterChainId": 3, "amountE18": {"lo": "2200000000000001"},
   "requestFee": {"assetIds": {"zippedAssetId": 4, "unifiedAssetId": 4}, "amountE18": {"lo": "300000000000000"},
    "recipientAddress": "0x00000000000000000000000000000000000000f1", "status": "REQUEST_FEE_STATUS_KEPT"},
   "milestoneTxRef": "0x13", "milestoneTxChainId": 888168, "lifecycleSource": "SOURCE_POLYESTER_CHAIN",
   "lifecycleReason": "ZIPPER_VALIDATION_REJECTED",
   "zipperReason": {"code": "WITHDRAWAL_AMOUNT_INVALID", "reasonId": "reject.withdrawal.amount_invalid",
    "message": "Withdrawal amount in the request is invalid."},
   "occurredAtUnixMs": "1797132022000",
   "refundAddress": "0x00000000000000000000000000000000000000a1"}
 ]
}}`

func flowResponse(t *testing.T, body string) *lifecyclev1.GetFlowResponse {
	t.Helper()
	msg := &lifecyclev1.GetFlowResponse{}
	if err := protojson.Unmarshal([]byte(body), msg); err != nil {
		t.Fatal(err)
	}
	return msg
}

func e18(lo uint64) *models.AssetAmountScaled {
	amount := codecs.DecodeAssetAmountBig(codecs.U128ToBig(0, lo), codecs.LedgerScale, models.QuantityDomainLedgerE18, nil)
	return &amount
}

func TestFlowDetailKeepsEveryObservedStepAndActivity(t *testing.T) {
	flow, err := decode.FlowFromGetResponse(flowResponse(t, completedDepositDetailJSON))
	if err != nil {
		t.Fatal(err)
	}
	if flow.IntentID != "flow_hrkCBpzj338" || flow.FlowKind != "deposit" || flow.LatestStep != "settlement" || !flow.IsTerminal {
		t.Fatalf("summary = %+v", flow.LifecycleFlowSummary)
	}
	if len(flow.ObservedSteps) != 5 {
		t.Fatalf("observed steps = %d, want 5", len(flow.ObservedSteps))
	}
	var steps, refs []string
	for _, step := range flow.ObservedSteps {
		steps = append(steps, step.Step)
		for _, activity := range step.Activities {
			refs = append(refs, activity.TxRef)
		}
	}
	if want := []string{"source", "request", "validation", "transfer", "settlement"}; !reflect.DeepEqual(steps, want) {
		t.Errorf("steps = %v, want %v", steps, want)
	}
	if want := []string{"0x02", "0x03", "0x04", "0x05", "0x06", "333030704870562447072956002232205656728"}; !reflect.DeepEqual(refs, want) {
		t.Errorf("activity tx refs = %v, want %v", refs, want)
	}

	source := flow.ObservedSteps[0]
	sourceAt := ms(1797188190157)
	wantSource := models.LifecycleFlowStep{
		Sequence: 1, Step: "source", ZippedAssetID: 3, UnifiedAssetID: 1, PolyesterChainID: 2,
		Amount: e18(5_400_000_000_000_000_000), MilestoneTxRef: "0x01", MilestoneTxChainID: 2,
		LifecycleSource: "relayer", LifecycleReason: "unspecified",
		CurrentConfirmations: 1, RequiredConfirmations: 1,
		OccurredAt: &sourceAt, BlockTimeMovingAverageMs: 12000,
	}
	if !reflect.DeepEqual(source, wantSource) {
		t.Errorf("source step =\n%+v\nwant\n%+v", source, wantSource)
	}

	validation := flow.ObservedSteps[2]
	if validation.ApproveCount != 3 || validation.ValidatorCount != 4 || validation.RequiredApprovals != 3 || validation.RequiredRejections != 2 || len(validation.Activities) != 4 {
		t.Errorf("validation step = %+v", validation)
	}
	voteAt := ms(1797188195000)
	wantVote := models.LifecycleFlowStepActivity{
		Sequence: 2, TxRef: "0x03", TxChainID: 888168, OccurredAt: &voteAt,
		LifecycleSource: "polyester_chain", LifecycleReason: "unspecified", Kind: "unspecified",
		ApproveCount: 1, ValidatorCount: 4, RequiredApprovals: 3, RequiredRejections: 2,
		Amount: e18(5_400_000_000_000_000_000),
	}
	if !reflect.DeepEqual(validation.Activities[1], wantVote) {
		t.Errorf("vote activity =\n%+v\nwant\n%+v", validation.Activities[1], wantVote)
	}

	transfer := flow.ObservedSteps[3]
	wantFee := &models.LifecycleRequestFee{
		ZippedAssetID: 3, UnifiedAssetID: 1, Amount: e18(720_000_000_000_000_000),
		RecipientAddress: "0x00000000000000000000000000000000000000f1", Status: "settled",
	}
	if !reflect.DeepEqual(transfer.RequestFee, wantFee) || transfer.Activities[0].Kind != "funding" || !reflect.DeepEqual(transfer.Activities[0].Amount, e18(4_680_000_000_000_000_000)) {
		t.Errorf("transfer step = %+v", transfer)
	}

	settlement := flow.ObservedSteps[4]
	ledger := settlement.Activities[0]
	if settlement.LifecycleSource != "ledger" || settlement.MilestoneTxChainID != 0 || ledger.LedgerTransferID != "333030704870562447072956002232205656728" || ledger.Amount != nil || ledger.TxChainID != 0 {
		t.Errorf("settlement step = %+v", settlement)
	}
}

func TestFlowDetailKeepsTheRefundOfARejectedWithdrawal(t *testing.T) {
	flow, err := decode.FlowFromGetResponse(flowResponse(t, refundedWithdrawDetailJSON))
	if err != nil {
		t.Fatal(err)
	}
	if len(flow.ObservedSteps) != 2 {
		t.Fatalf("observed steps = %d, want 2", len(flow.ObservedSteps))
	}
	if request := flow.ObservedSteps[0]; request.ZippedAssetID != 0 || request.UnifiedAssetID != 0 || request.Activities != nil {
		t.Errorf("request step = %+v", request)
	}
	at := ms(1797132022000)
	want := models.LifecycleFlowStep{
		Sequence: 3, Step: "refunded", ZippedAssetID: 4, UnifiedAssetID: 4, PolyesterChainID: 3,
		Amount: e18(2_200_000_000_000_001),
		RequestFee: &models.LifecycleRequestFee{
			ZippedAssetID: 4, UnifiedAssetID: 4, Amount: e18(300_000_000_000_000),
			RecipientAddress: "0x00000000000000000000000000000000000000f1", Status: "kept",
		},
		MilestoneTxRef: "0x13", MilestoneTxChainID: 888168, LifecycleSource: "polyester_chain",
		LifecycleReason: "zipper_validation_rejected",
		ZipperReason: &models.ZipperReasonDetails{
			Code:     int32(zipperv1.ZipperReasonCode_WITHDRAWAL_AMOUNT_INVALID),
			ReasonID: "reject.withdrawal.amount_invalid",
			Message:  "Withdrawal amount in the request is invalid.",
		},
		OccurredAt:    &at,
		RefundAddress: "0x00000000000000000000000000000000000000a1",
	}
	got := flow.ObservedSteps[1]
	if !reflect.DeepEqual(got, want) {
		t.Errorf("refunded step =\n%+v\nwant\n%+v", got, want)
	}
	if got.Amount.Scaled().String() != "2200000000000001" {
		t.Errorf("refunded amount = %s", got.Amount.Scaled())
	}
}

// GetAccountFlow and the flow detail stream decode the same detail as GetFlow.
func TestEveryFlowDetailReadKeepsObservedSteps(t *testing.T) {
	detail := flowResponse(t, completedDepositDetailJSON).GetFlow()
	want, err := decode.FlowFromGetResponse(&lifecyclev1.GetFlowResponse{Flow: detail})
	if err != nil {
		t.Fatal(err)
	}
	account, err := decode.AccountFlowFromGetResponse(&lifecyclev1.GetAccountFlowResponse{Flow: detail})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(account, want) {
		t.Errorf("GetAccountFlow =\n%+v\nwant\n%+v", account, want)
	}
	payload, err := proto.Marshal(detail)
	if err != nil {
		t.Fatal(err)
	}
	streamed, err := decode.FlowDetailFromBytes(payload)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(streamed, want) {
		t.Errorf("flow detail stream =\n%+v\nwant\n%+v", streamed, want)
	}
}

// A step or activity value newer than this SDK reads as unknown_<kind>_<n>,
// never as unspecified, and a flow without observed steps has none.
func TestFlowDetailReadsNewerStepValues(t *testing.T) {
	flow, err := decode.FlowFromGetResponse(&lifecyclev1.GetFlowResponse{Flow: &lifecyclev1.FlowDetailView{
		Summary: &lifecyclev1.FlowSummaryView{FlowId: "flow_hrkCBpzj338"},
		ObservedSteps: []*lifecyclev1.FlowStepView{{
			Sequence:        1,
			LifecycleSource: 99,
			LifecycleReason: 77,
			Activities: []*lifecyclev1.FlowStepActivityView{{
				LifecycleSource: 98,
				LifecycleReason: 76,
				Kind:            42,
			}},
		}},
	}})
	if err != nil {
		t.Fatal(err)
	}
	step := flow.ObservedSteps[0]
	if step.LifecycleSource != "unknown_source_99" || step.LifecycleReason != "unknown_reason_77" {
		t.Errorf("step = %+v", step)
	}
	activity := step.Activities[0]
	if activity.LifecycleSource != "unknown_source_98" || activity.LifecycleReason != "unknown_reason_76" || activity.Kind != "unknown_activity_kind_42" {
		t.Errorf("activity = %+v", activity)
	}

	empty, err := decode.FlowFromGetResponse(&lifecyclev1.GetFlowResponse{Flow: &lifecyclev1.FlowDetailView{
		Summary: &lifecyclev1.FlowSummaryView{FlowId: "flow_hrkCBpzj338"},
	}})
	if err != nil {
		t.Fatal(err)
	}
	if empty.ObservedSteps != nil {
		t.Errorf("observed steps = %+v, want none", empty.ObservedSteps)
	}
}
