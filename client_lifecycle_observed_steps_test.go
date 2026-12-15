package polyester

import (
	"context"
	"testing"

	"connectrpc.com/connect"
	"google.golang.org/protobuf/proto"

	lifecyclev1 "github.com/Fabric-Labs/polyester-sdk-go/gen/chain/lifecycle/v1"
	typev1 "github.com/Fabric-Labs/polyester-sdk-go/gen/polyester/type/v1"
	"github.com/Fabric-Labs/polyester-sdk-go/models"
)

// GetFlowById is public: it records the request without asking for a
// signature.
func (a *contractAPI) GetFlowById(_ context.Context, req *connect.Request[lifecyclev1.GetFlowByIdRequest]) (*connect.Response[lifecyclev1.GetFlowResponse], error) {
	a.mu.Lock()
	a.requests = append(a.requests, proto.Clone(req.Msg))
	a.mu.Unlock()
	return connect.NewResponse(&lifecyclev1.GetFlowResponse{Flow: a.flow}), nil
}

// Both flow detail reads return the flow's observed steps and their
// activities over the wire, not only its summary.
func TestLifecycleFlowReadsReturnObservedSteps(t *testing.T) {
	api := &contractAPI{flow: &lifecyclev1.FlowDetailView{
		Summary: &lifecyclev1.FlowSummaryView{FlowId: "flow_W", FlowKind: lifecyclev1.FlowKind_KIND_DEPOSIT},
		ObservedSteps: []*lifecyclev1.FlowStepView{
			{Sequence: 1, Step: lifecyclev1.FlowStep_FLOW_STEP_SOURCE, MilestoneTxRef: "0x01"},
			{Sequence: 2, Step: lifecyclev1.FlowStep_FLOW_STEP_SETTLEMENT, LifecycleSource: lifecyclev1.LifecycleSource_SOURCE_LEDGER,
				Activities: []*lifecyclev1.FlowStepActivityView{{
					Sequence: 1, TxRef: "7", LedgerTransferId: "7", Kind: lifecyclev1.FlowStepActivityKind_ACTIVITY_TRADING,
					AmountE18: &typev1.U128{Lo: 1_000_000_000_000_000_000},
				}}},
		},
	}}
	client := newContractClient(t, api, nil)
	flowID := "flow_W"
	public, err := client.Lifecycle.GetFlow(context.Background(), nil, &flowID)
	if err != nil {
		t.Fatal(err)
	}
	account, err := client.Lifecycle.GetAccountFlow(context.Background(), flowID, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	for name, flow := range map[string]models.LifecycleFlowDetail{"GetFlow": public, "GetAccountFlow": account} {
		if flow.IntentID != "flow_W" || len(flow.ObservedSteps) != 2 || flow.ObservedSteps[0].MilestoneTxRef != "0x01" || len(flow.ObservedSteps[1].Activities) != 1 {
			t.Fatalf("%s = %+v", name, flow)
		}
		settlement, activity := flow.ObservedSteps[1], flow.ObservedSteps[1].Activities[0]
		if settlement.Step != "settlement" || settlement.LifecycleSource != "ledger" || activity.Kind != "trading" || activity.LedgerTransferID != "xfr_8" ||
			activity.Amount == nil || activity.Amount.Scaled().String() != "1000000000000000000" {
			t.Errorf("%s settlement = %+v", name, settlement)
		}
	}
}
