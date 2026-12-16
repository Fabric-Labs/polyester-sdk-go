package polyester

import (
	"context"
	"testing"

	"github.com/Fabric-Labs/polyester-sdk-go/codecs"
	lifecyclev1 "github.com/Fabric-Labs/polyester-sdk-go/gen/chain/lifecycle/v1"
	"github.com/Fabric-Labs/polyester-sdk-go/services"
	"google.golang.org/protobuf/proto"
)

// ListFlowsWith sends each transaction, ID and order filter of the public
// ListFlows request on its own field, and nothing else beside the defaults.
func TestLifecycleListFlowsWithSendsEachFilter(t *testing.T) {
	tx, startedAt, lastActivity := "0xabc", "started_at", "ORDER_BY_LAST_ACTIVITY"
	for _, tc := range []struct {
		name   string
		params services.ListFlowsParams
		want   func(*lifecyclev1.ListFlowsRequest)
	}{
		{"TxRef", services.ListFlowsParams{TxRef: &tx},
			func(r *lifecyclev1.ListFlowsRequest) { r.TxRef = tx }},
		{"PolyesterChainIDs", services.ListFlowsParams{PolyesterChainIDs: []uint32{7, 8}},
			func(r *lifecyclev1.ListFlowsRequest) { r.PolyesterChainIds = []uint32{7, 8} }},
		{"ZippedAssetIDs", services.ListFlowsParams{ZippedAssetIDs: []uint32{3, 4}},
			func(r *lifecyclev1.ListFlowsRequest) { r.ZippedAssetIds = []uint32{3, 4} }},
		{"UnifiedAssetIDs", services.ListFlowsParams{UnifiedAssetIDs: []uint32{1}},
			func(r *lifecyclev1.ListFlowsRequest) { r.UnifiedAssetIds = []uint32{1} }},
		{"OrderBy started_at", services.ListFlowsParams{OrderBy: &startedAt},
			func(r *lifecyclev1.ListFlowsRequest) { r.OrderBy = lifecyclev1.ListOrderBy_ORDER_BY_STARTED_AT }},
		{"OrderBy last activity", services.ListFlowsParams{OrderBy: &lastActivity},
			func(r *lifecyclev1.ListFlowsRequest) { r.OrderBy = lifecyclev1.ListOrderBy_ORDER_BY_LAST_ACTIVITY }},
		{"none", services.ListFlowsParams{},
			func(*lifecyclev1.ListFlowsRequest) {}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			api := &contractAPI{}
			client := newContractClient(t, api, nil)
			if _, err := client.Lifecycle.ListFlowsWith(context.Background(), tc.params); err != nil {
				t.Fatal(err)
			}
			want := &lifecyclev1.ListFlowsRequest{Limit: 50, Sort: lifecyclev1.Sort_SORT_NEWEST}
			tc.want(want)
			sent := api.sent(t)
			if len(sent) != 1 || !proto.Equal(sent[0], want) {
				t.Fatalf("sent %v, want %v", sent, want)
			}
		})
	}
}

// ListFlowsWith refuses before sending an order or an ID filter
// ListAccountFlows refuses.
func TestLifecycleListFlowsWithRefusesABadFilter(t *testing.T) {
	api := &contractAPI{}
	client := newContractClient(t, api, nil)
	tooMany := make([]uint32, codecs.ListAccountFlowsFilterIDsMax+1)
	for i := range tooMany {
		tooMany[i] = uint32(i + 1)
	}
	bad, unspecified := "sideways", "unspecified"
	for name, params := range map[string]services.ListFlowsParams{
		"unknown order":      {OrderBy: &bad},
		"unspecified order":  {OrderBy: &unspecified},
		"zero chain ID":      {PolyesterChainIDs: []uint32{0}},
		"repeated asset ID":  {ZippedAssetIDs: []uint32{3, 3}},
		"101 unified assets": {UnifiedAssetIDs: tooMany},
	} {
		if _, err := client.Lifecycle.ListFlowsWith(context.Background(), params); !isValidation(err) {
			t.Fatalf("%s: err = %T %v", name, err, err)
		}
	}
	if n := len(api.sent(t)); n != 0 {
		t.Fatalf("refused filters were sent: %d requests", n)
	}
}
