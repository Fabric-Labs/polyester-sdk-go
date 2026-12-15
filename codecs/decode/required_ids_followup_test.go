package decode_test

import (
	"errors"
	"testing"

	"github.com/Fabric-Labs/polyester-sdk-go/codecs/decode"
	sdkerrors "github.com/Fabric-Labs/polyester-sdk-go/errors"
	authv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/auth/v1"
	lifecyclev1 "github.com/Fabric-Labs/polyester-sdk-go/gen/chain/lifecycle/v1"
	claimsv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/claims/v1"
	ledgerrdv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/ledger/read/v1"
	ledgerv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/ledger/v1"
	marketoverviewv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/marketoverview/v1"
	orderv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/orders/v1"
	"google.golang.org/protobuf/proto"
)

// requiredIDCase is a decode that must refuse a reply naming an object it
// requires by an ID of 0, or accept one that names it or may leave it out.
type requiredIDCase struct {
	name   string
	decode func() error
}

func requireContractRefusals(t *testing.T, refused, accepted []requiredIDCase) {
	t.Helper()
	for _, tc := range refused {
		var contract *sdkerrors.ResponseContractError
		if err := tc.decode(); !errors.As(err, &contract) {
			t.Errorf("%s: err = %v; want a ResponseContractError", tc.name, err)
		}
	}
	for _, tc := range accepted {
		if err := tc.decode(); err != nil {
			t.Errorf("%s: %v", tc.name, err)
		}
	}
}

func marshal(t *testing.T, msg proto.Message) []byte {
	t.Helper()
	payload, err := proto.Marshal(msg)
	if err != nil {
		t.Fatal(err)
	}
	return payload
}

// An accepted batch cancel item names the order it canceled, and a replace
// item that admitted a successor (REPLACED, admitted or working) names that
// successor: an ID of 0 there breaks the contract. A rejected item that
// resolved no order, and an AMENDED item, which keeps its order and has no
// successor, may leave theirs out.
func TestOrderCommandResultsRefuseZeroRequiredOrderIDs(t *testing.T) {
	cancel := func(status orderv1.BatchCancelResultItem_Status, orderID uint64) func() error {
		return func() error {
			resp := &orderv1.BatchCancelOrdersResponse{Results: []*orderv1.BatchCancelResultItem{{Status: status, OrderId: orderID}}}
			if status == orderv1.BatchCancelResultItem_ACCEPTED {
				resp.AcceptedCount = 1
			} else {
				resp.RejectedCount = 1
			}
			_, err := decode.BatchCancelFromProto(resp)
			return err
		}
	}
	admission := func(status orderv1.BatchReplaceItemAdmissionStatus, action orderv1.ModifyActionTaken, replacement uint64) func() error {
		return func() error {
			resp := &orderv1.BatchReplaceOrdersResponse{
				BatchRequestId: 1, Status: orderv1.BatchReplaceAdmissionStatus_BATCH_REPLACE_ADMISSION_STATUS_ADMITTED,
				Results: []*orderv1.BatchReplaceAdmissionItem{{Status: status, ActionTaken: action, OldOrderId: 7, ReplacementOrderId: replacement}},
			}
			if status == orderv1.BatchReplaceItemAdmissionStatus_BATCH_REPLACE_ITEM_ADMISSION_STATUS_ADMITTED {
				resp.AcceptedCount = 1
			} else {
				resp.Status = orderv1.BatchReplaceAdmissionStatus_BATCH_REPLACE_ADMISSION_STATUS_REJECTED
				resp.RejectedCount = 1
			}
			_, err := decode.BatchReplaceFromProto(resp)
			return err
		}
	}
	status := func(phase orderv1.BatchReplacePhase, action orderv1.ModifyActionTaken, replacement uint64) func() error {
		return func() error {
			resp := &orderv1.GetBatchReplaceStatusResponse{
				BatchRequestId: 1, AdmissionStatus: orderv1.BatchReplaceAdmissionStatus_BATCH_REPLACE_ADMISSION_STATUS_ADMITTED, AcceptedCount: 1,
				Items: []*orderv1.BatchReplaceStatusItem{{Phase: phase, ActionTaken: action, OldOrderId: 7, ReplacementOrderId: replacement}},
			}
			_, err := decode.BatchReplaceStatusFromProto(resp)
			return err
		}
	}
	const (
		admitted = orderv1.BatchReplaceItemAdmissionStatus_BATCH_REPLACE_ITEM_ADMISSION_STATUS_ADMITTED
		refused  = orderv1.BatchReplaceItemAdmissionStatus_BATCH_REPLACE_ITEM_ADMISSION_STATUS_REJECTED
		replaced = orderv1.ModifyActionTaken_REPLACED
		amended  = orderv1.ModifyActionTaken_AMENDED
		none     = orderv1.ModifyActionTaken_MODIFY_ACTION_UNSPECIFIED
	)
	requireContractRefusals(t, []requiredIDCase{
		{"accepted cancel of order 0", cancel(orderv1.BatchCancelResultItem_ACCEPTED, 0)},
		{"admitted REPLACED item with successor 0", admission(admitted, replaced, 0)},
		{"admitted-phase REPLACED item with successor 0", status(orderv1.BatchReplacePhase_BATCH_REPLACE_PHASE_ADMITTED, replaced, 0)},
		{"working-phase REPLACED item with successor 0", status(orderv1.BatchReplacePhase_BATCH_REPLACE_PHASE_WORKING, replaced, 0)},
	}, []requiredIDCase{
		{"accepted cancel of order 7", cancel(orderv1.BatchCancelResultItem_ACCEPTED, 7)},
		{"rejected cancel that resolved no order", cancel(orderv1.BatchCancelResultItem_REJECTED, 0)},
		{"admitted REPLACED item with successor 8", admission(admitted, replaced, 8)},
		{"admitted AMENDED item without a successor", admission(admitted, amended, 0)},
		{"rejected item without a successor", admission(refused, none, 0)},
		{"admitted-phase REPLACED item with successor 8", status(orderv1.BatchReplacePhase_BATCH_REPLACE_PHASE_ADMITTED, replaced, 8)},
		{"working-phase AMENDED item without a successor", status(orderv1.BatchReplacePhase_BATCH_REPLACE_PHASE_WORKING, amended, 0)},
	})
}

// A transfer leg or reward transfer names its transfer: a transfer ID of "0"
// (or empty) breaks the contract wherever the reply carries one.
func TestTransferLegsRefuseZeroTransferIDs(t *testing.T) {
	balance := func(id string) func() error {
		return func() error {
			_, err := decode.BalanceUpdateFromBytes(marshal(t, &ledgerrdv1.BalanceUpdate{
				Account: ledgerv1.AccountCode_TRADING, TradingEpoch: 1, TradingSequence: 1,
				Transfers: []*ledgerrdv1.TransferRow{{AssetId: 1, TransferId: id}},
			}))
			return err
		}
	}
	claim := func(id string) func() error {
		return func() error {
			_, err := decode.DailyClaimFromProto(&claimsv1.ClaimDailyRewardResponse{
				ClaimId: "dcl_0123456789abcdef0123456789abcdef", Transfers: []*claimsv1.DailyClaimTransfer{{AssetId: 1, TransferId: id}},
			})
			return err
		}
	}
	trades := func(id string) func() error {
		return func() error {
			_, err := decode.UserTradesListFromProto(&orderv1.GetUserTradesResponse{Transfers: []*orderv1.OrderTransfer{{MatchId: 1, TxId: id}}})
			return err
		}
	}
	order := func(id string) func() error {
		return func() error {
			_, err := decode.GetOrderFromProto(&orderv1.GetOrderResponse{
				Order: &orderv1.Order{OrderId: 7}, Transfers: []*orderv1.OrderTransfer{{MatchId: 1, TxId: id}},
			})
			return err
		}
	}
	var refused, accepted []requiredIDCase
	for _, path := range []struct {
		name   string
		decode func(string) func() error
	}{
		{"balance update leg", balance}, {"daily claim transfer", claim}, {"GetUserTrades transfer", trades}, {"GetOrder transfer", order},
	} {
		refused = append(refused, requiredIDCase{path.name + ` "0"`, path.decode("0")}, requiredIDCase{path.name + " empty", path.decode("")})
		accepted = append(accepted, requiredIDCase{path.name + " 77001", path.decode("77001")})
	}
	accepted = append(accepted, requiredIDCase{"funding balance update", func() error {
		_, err := decode.BalanceUpdateFromBytes(marshal(t, &ledgerrdv1.BalanceUpdate{Account: ledgerv1.AccountCode_FUNDING}))
		return err
	}})
	requireContractRefusals(t, refused, accepted)
}

// An address book entry's tag_ids each name a tag: an element of 0 breaks
// the contract.
func TestAddressBookViewRefusesTagIDZero(t *testing.T) {
	view := func(tags ...uint64) *authv1.GetAddressBookViewResponse {
		return &authv1.GetAddressBookViewResponse{Entries: &authv1.AddressBookEntriesView{
			External: []*authv1.ExternalAddressBookEntry{{AddressBookEntryId: 1, TagIds: tags}},
			Internal: []*authv1.InternalAddressBookEntry{{AddressBookEntryId: 2, TagIds: tags}},
		}}
	}
	internalOnly := &authv1.GetAddressBookViewResponse{Entries: &authv1.AddressBookEntriesView{
		Internal: []*authv1.InternalAddressBookEntry{{AddressBookEntryId: 2, TagIds: []uint64{5, 0}}},
	}}
	requireContractRefusals(t, []requiredIDCase{
		{"tag_ids [5, 0]", func() error { _, err := decode.AddressBookViewFromProto(view(5, 0)); return err }},
		{"internal entry tag_ids [5, 0]", func() error { _, err := decode.AddressBookViewFromProto(internalOnly); return err }},
	}, []requiredIDCase{
		{"tag_ids [5, 6]", func() error { _, err := decode.AddressBookViewFromProto(view(5, 6)); return err }},
		{"no tag_ids", func() error { _, err := decode.AddressBookViewFromProto(view()); return err }},
	})
}

// A market overview, API key or lifecycle flow publication is checked as the
// read of the same object is: without its market, key ID or flow ID it
// breaks the contract.
func TestPublicationsRefuseWhatTheirReadsRefuse(t *testing.T) {
	overview := func(symbolID uint32) func() error {
		return func() error {
			_, err := decode.MarketOverviewBatchFromBytes(marshal(t, &marketoverviewv1.MarketOverviewBatch{Markets: []*marketoverviewv1.MarketOverview{{SymbolId: symbolID}}}))
			return err
		}
	}
	apiKey := func(keyID string) func() error {
		return func() error {
			_, err := decode.ApiKeyFromBytes(marshal(t, &authv1.ApiKey{KeyId: keyID, Label: "bot"}))
			return err
		}
	}
	summary := func(flowID string) func() error {
		return func() error {
			_, err := decode.FlowSummaryFromBytes(marshal(t, &lifecyclev1.FlowSummaryView{FlowId: flowID, FlowKind: lifecyclev1.FlowKind_KIND_TRANSFER}))
			return err
		}
	}
	detail := func(flowID string) func() error {
		return func() error {
			_, err := decode.FlowDetailFromBytes(marshal(t, &lifecyclev1.FlowDetailView{Summary: &lifecyclev1.FlowSummaryView{FlowId: flowID, FlowKind: lifecyclev1.FlowKind_KIND_TRANSFER}}))
			return err
		}
	}
	requireContractRefusals(t, []requiredIDCase{
		{"market overview without its symbol", overview(0)},
		{"API key without its key ID", apiKey("")},
		{"flow summary without its flow ID", summary("")},
		{"flow detail without its flow ID", detail("")},
	}, []requiredIDCase{
		{"market overview", overview(1)},
		{"API key", apiKey("ak_0123456789abcdef0123456789abcdef")},
		{"flow summary", summary("flow_2")},
		{"flow detail", detail("flow_2")},
	})
}
