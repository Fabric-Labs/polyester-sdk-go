package decode_test

import (
	"errors"
	"testing"

	"github.com/Fabric-Labs/polyester-sdk-go/codecs/decode"
	sdkerrors "github.com/Fabric-Labs/polyester-sdk-go/errors"
	authv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/auth/v1"
	ledgerrdv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/ledger/read/v1"
	orderv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/orders/v1"
	triggersv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/triggers/v1"
	"google.golang.org/protobuf/proto"
)

func publication(t *testing.T, msg proto.Message) []byte {
	t.Helper()
	payload, err := proto.Marshal(msg)
	if err != nil {
		t.Fatal(err)
	}
	return payload
}

// A realtime publication is checked as the read of the same object is: one
// that carries an object without its ID breaks the contract and is refused
// with a ResponseContractError, never delivered with an empty ID. The same
// publication with its IDs decodes.
func TestRealtimePublicationsRefuseMissingIDs(t *testing.T) {
	trade := func(mutate func(*orderv1.UserTrade)) []byte {
		msg := &orderv1.UserTrade{MatchId: 20, OrderId: 9, SymbolId: 1}
		if mutate != nil {
			mutate(msg)
		}
		return publication(t, &orderv1.UserTradeBatch{Events: []*orderv1.UserTrade{msg}})
	}
	transfer := func(id string) []byte {
		return publication(t, &ledgerrdv1.TransferRowBatch{Events: []*ledgerrdv1.TransferRow{{AssetId: 1, TransferId: id}}})
	}
	triggerEvent := func(id uint64) []byte {
		return publication(t, &triggersv1.TriggerEventBatch{Events: []*triggersv1.TriggerEvent{{TriggerId: id}}})
	}
	userTrades := func(payload []byte) error { _, err := decode.UserTradeBatchFromBytes(payload); return err }
	transfers := func(payload []byte) error { _, err := decode.LedgerTransferBatchFromBytes(payload); return err }
	triggerEvents := func(payload []byte) error { _, err := decode.TriggerEventBatchFromBytes(payload); return err }
	trigger := func(payload []byte) error { _, err := decode.TriggerFromBytes(payload); return err }
	subaccount := func(payload []byte) error { _, err := decode.SubaccountFromBytes(payload); return err }
	subaccountPolicy := func(payload []byte) error { _, err := decode.SubaccountPolicyFromBytes(payload); return err }
	apiPolicy := func(payload []byte) error { _, err := decode.ApiPolicyFromBytes(payload); return err }

	refused := []struct {
		name    string
		decode  func([]byte) error
		payload []byte
	}{
		{"trade without its order ID", userTrades, trade(func(m *orderv1.UserTrade) { m.OrderId = 0 })},
		{"trade without its match ID", userTrades, trade(func(m *orderv1.UserTrade) { m.MatchId = 0 })},
		{"trade without its market", userTrades, trade(func(m *orderv1.UserTrade) { m.SymbolId = 0 })},
		{"trade with a lineage without its ID", userTrades, trade(func(m *orderv1.UserTrade) { m.Lineage = &orderv1.OrderLineage{Generation: 1} })},
		{"transfer with transfer ID 0", transfers, transfer("0")},
		{"transfer without its transfer ID", transfers, transfer("")},
		{"trigger event without its trigger ID", triggerEvents, triggerEvent(0)},
		{"trigger without its trigger ID", trigger, publication(t, &triggersv1.Trigger{SymbolId: 1})},
		{"sub-account without its ID", subaccount, publication(t, &authv1.Subaccount{Label: "desk"})},
		{"sub-account policy without its ID", subaccountPolicy, publication(t, &authv1.SubaccountPolicyView{Name: "desk"})},
		{"API policy without its ID", apiPolicy, publication(t, &authv1.ApiPolicyView{Name: "bot"})},
	}
	for _, tc := range refused {
		var contract *sdkerrors.ResponseContractError
		if err := tc.decode(tc.payload); !errors.As(err, &contract) {
			t.Errorf("%s: err = %v; want a ResponseContractError", tc.name, err)
		}
	}
	accepted := []struct {
		name    string
		decode  func([]byte) error
		payload []byte
	}{
		{"trade", userTrades, trade(nil)},
		{"transfer", transfers, transfer("77001")},
		{"trigger event", triggerEvents, triggerEvent(7)},
		{"trigger", trigger, publication(t, &triggersv1.Trigger{TriggerId: 7, SymbolId: 1})},
		{"sub-account", subaccount, publication(t, &authv1.Subaccount{Id: 5, Label: "desk"})},
		{"sub-account policy", subaccountPolicy, publication(t, &authv1.SubaccountPolicyView{Id: 8, Name: "desk"})},
		{"API policy", apiPolicy, publication(t, &authv1.ApiPolicyView{Id: 8, Name: "bot"})},
	}
	for _, tc := range accepted {
		if err := tc.decode(tc.payload); err != nil {
			t.Errorf("%s: %v", tc.name, err)
		}
	}
}
