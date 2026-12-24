package decode

import (
	"strconv"

	"github.com/Fabric-Labs/polyester-sdk-go/catalogs"
	sdkerrors "github.com/Fabric-Labs/polyester-sdk-go/errors"
	authv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/auth/v1"
	lifecyclev1 "github.com/Fabric-Labs/polyester-sdk-go/gen/chain/lifecycle/v1"
	zipperv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/chain/zipper/v1"
	ledgerrdv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/ledger/read/v1"
	marketdatav1 "github.com/Fabric-Labs/polyester-sdk-go/gen/marketdata/v1"
	marketoverviewv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/marketoverview/v1"
	orderbookv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/orderbook/v1"
	orderv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/orders/v1"
	triggersv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/triggers/v1"
	"github.com/Fabric-Labs/polyester-sdk-go/models"
	"google.golang.org/protobuf/proto"
)

func unmarshalProto[T proto.Message](payload []byte, msg T) error {
	if len(payload) == 0 {
		return &sdkerrors.RealtimeError{Msg: "proto decode: empty publication payload"}
	}
	if len(payload) > 8*1024*1024 {
		return &sdkerrors.RealtimeError{Msg: "proto decode: publication exceeds 8388608 bytes"}
	}
	if err := proto.Unmarshal(payload, msg); err != nil {
		return &sdkerrors.RealtimeError{Msg: "proto decode: " + err.Error()}
	}
	return nil
}

// OrderbookDeltaFromBytes parses an orderbook delta protobuf payload.
func OrderbookDeltaFromBytes(payload []byte) (models.OrderBookDeltaUpdate, error) {
	var msg orderbookv1.OrderBookDelta
	if err := unmarshalProto(payload, &msg); err != nil {
		return models.OrderBookDeltaUpdate{}, err
	}
	bids := make([]models.PriceQtyPair, 0, len(msg.GetBids()))
	for _, level := range msg.GetBids() {
		bids = append(bids, models.PriceQtyPair{
			PriceTicks: level.GetPriceTicks(),
			QtyScaled:  level.GetQtyScaled(),
		})
	}
	asks := make([]models.PriceQtyPair, 0, len(msg.GetAsks()))
	for _, level := range msg.GetAsks() {
		asks = append(asks, models.PriceQtyPair{
			PriceTicks: level.GetPriceTicks(),
			QtyScaled:  level.GetQtyScaled(),
		})
	}
	return models.OrderBookDeltaUpdate{
		SymbolID:     msg.GetSymbolId(),
		BookSeqStart: strconv.FormatUint(msg.GetBookSeqStart(), 10),
		BookSeqEnd:   strconv.FormatUint(msg.GetBookSeqEnd(), 10),
		Reset:        msg.GetReset_(),
		Bids:         bids,
		Asks:         asks,
		Ts:           optionalTime(msg.GetTs()),
	}, nil
}

// MarketOverviewBatchFromBytes parses a market overview websocket batch.
// Display Symbol is empty unless a catalog is supplied via MarketOverviewBatchDecoder.
func MarketOverviewBatchFromBytes(payload []byte) (models.MarketOverviewList, error) {
	return MarketOverviewBatchDecoder(nil)(payload)
}

// MarketOverviewBatchDecoder returns a batch decoder that fills display Symbol from catalogs.
// A batch with a row without its symbol_id returns a
// *errors.ResponseContractError, as ListMarketOverview does.
func MarketOverviewBatchDecoder(cats *catalogs.Manager) func([]byte) (models.MarketOverviewList, error) {
	return func(payload []byte) (models.MarketOverviewList, error) {
		var batch marketoverviewv1.MarketOverviewBatch
		if err := unmarshalProto(payload, &batch); err != nil {
			return models.MarketOverviewList{}, err
		}
		for _, row := range batch.GetMarkets() {
			if err := requireID("MarketOverviewBatch", "symbol_id", uint64(row.GetSymbolId())); err != nil {
				return models.MarketOverviewList{}, err
			}
		}
		out, err := marketOverviewEntriesFromProto(batch.GetMarkets(), cats)
		if err != nil {
			return models.MarketOverviewList{}, err
		}
		return models.MarketOverviewList{Markets: out}, nil
	}
}

// BalanceUpdateFromBytes parses a balance stream publication as the
// generated ledger.read.v1.BalanceUpdate, unchanged: one TRADING step of the
// account's Trading balances at (trading_epoch, trading_sequence), or one
// FUNDING change with its funding_revision. An update with a transfer leg
// without its transfer ID ("0" included) returns a
// *errors.ResponseContractError, as Transfers.List does.
func BalanceUpdateFromBytes(payload []byte) (*ledgerrdv1.BalanceUpdate, error) {
	msg := &ledgerrdv1.BalanceUpdate{}
	if err := unmarshalProto(payload, msg); err != nil {
		return nil, err
	}
	for _, row := range msg.GetTransfers() {
		if _, err := requirePublicID("BalanceUpdate", "transfers.transfer_id", row, "transfer_id"); err != nil {
			return nil, err
		}
	}
	return msg, nil
}

// UserTradeBatchFromBytes parses a private user trade publication: a batch
// of fills, oldest first per trading symbol. (match_id, order_id) identifies a
// fill; a repeated identity replaces the earlier copy. A batch with a fill
// without its match ID, order ID or market, or with a lineage without its ID,
// returns a *errors.ResponseContractError, as the trade reads do.
func UserTradeBatchFromBytes(payload []byte) ([]models.UserTrade, error) {
	var msg orderv1.UserTradeBatch
	if err := unmarshalProto(payload, &msg); err != nil {
		return nil, err
	}
	if err := requireTradeIDs("UserTradeBatch", msg.GetEvents()); err != nil {
		return nil, err
	}
	return userTradesFromProto(msg.GetEvents())
}

// LedgerTransferBatchFromBytes parses a ledger transfer publication: a batch
// of transfer legs, oldest first. (transfer_id, account_code, is_debit)
// identifies a leg; a later leg with the same identity replaces the earlier
// one, and can carry details it lacked. A batch
// with a leg without its transfer ID ("0" included) returns a
// *errors.ResponseContractError, as Transfers.List does.
func LedgerTransferBatchFromBytes(payload []byte) ([]models.LedgerTransfer, error) {
	var msg ledgerrdv1.TransferRowBatch
	if err := unmarshalProto(payload, &msg); err != nil {
		return nil, err
	}
	for _, row := range msg.GetEvents() {
		if _, err := requirePublicID("TransferRowBatch", "transfer_id", row, "transfer_id"); err != nil {
			return nil, err
		}
	}
	out := make([]models.LedgerTransfer, 0, len(msg.GetEvents()))
	for _, row := range msg.GetEvents() {
		out = append(out, TransferRowFromProto(row))
	}
	return out, nil
}

// TriggerFromBytes parses a trigger publication. One without its trigger ID
// returns a *errors.ResponseContractError.
func TriggerFromBytes(payload []byte) (models.Trigger, error) {
	var msg triggersv1.Trigger
	if err := unmarshalProto(payload, &msg); err != nil {
		return models.Trigger{}, err
	}
	if err := requireID("Trigger publication", "trigger_id", msg.GetTriggerId()); err != nil {
		return models.Trigger{}, err
	}
	return TriggerFromProto(&msg)
}

// TriggerEventBatchFromBytes parses a trigger event publication: a batch of
// events, oldest first per trading symbol. (trigger_id, event_type, child_seq,
// ts_ns) identifies an event; a repeated identity replaces the earlier copy.
// A batch with an event without its trigger ID returns a
// *errors.ResponseContractError, as Triggers.ListEvents does.
func TriggerEventBatchFromBytes(payload []byte) ([]models.TriggerEvent, error) {
	var msg triggersv1.TriggerEventBatch
	if err := unmarshalProto(payload, &msg); err != nil {
		return nil, err
	}
	for _, event := range msg.GetEvents() {
		if err := requireID("TriggerEventBatch", "trigger_id", event.GetTriggerId()); err != nil {
			return nil, err
		}
	}
	out := make([]models.TriggerEvent, 0, len(msg.GetEvents()))
	for _, event := range msg.GetEvents() {
		out = append(out, TriggerEventMessageFromProto(event))
	}
	return out, nil
}

// ApiKeyFromBytes parses an API key publication. One without its key ID
// returns a *errors.ResponseContractError, as ListApiKeys does.
func ApiKeyFromBytes(payload []byte) (models.ApiKeySummary, error) {
	var msg authv1.ApiKey
	if err := unmarshalProto(payload, &msg); err != nil {
		return models.ApiKeySummary{}, err
	}
	if err := requireAPIKeyIDs("ApiKey publication", &msg); err != nil {
		return models.ApiKeySummary{}, err
	}
	if row := ApiKeyMessageFromProto(&msg); row != nil {
		return *row, nil
	}
	return models.ApiKeySummary{}, nil
}

// SubaccountFromBytes parses a subaccount publication. One without its ID
// returns a *errors.ResponseContractError.
func SubaccountFromBytes(payload []byte) (models.SubAccount, error) {
	var msg authv1.Subaccount
	if err := unmarshalProto(payload, &msg); err != nil {
		return models.SubAccount{}, err
	}
	if err := requireID("Subaccount publication", "id", msg.GetId()); err != nil {
		return models.SubAccount{}, err
	}
	return SubaccountMessageFromProto(&msg), nil
}

// SubaccountPolicyFromBytes parses a subaccount policy publication. One
// without its ID or with half a template lineage returns a
// *errors.ResponseContractError, as the policy reads do.
func SubaccountPolicyFromBytes(payload []byte) (models.SubaccountPolicy, error) {
	var msg authv1.SubaccountPolicyView
	if err := unmarshalProto(payload, &msg); err != nil {
		return models.SubaccountPolicy{}, err
	}
	if err := policyView("SubaccountPolicy publication", true, msg.GetId(), msg.GetSourceTemplateId(), msg.GetSourceTemplateRevision()); err != nil {
		return models.SubaccountPolicy{}, err
	}
	if row := SubaccountPolicyMessageFromProto(&msg); row != nil {
		return *row, nil
	}
	return models.SubaccountPolicy{}, nil
}

// ApiPolicyFromBytes parses an API key policy publication, as
// SubaccountPolicyFromBytes does.
func ApiPolicyFromBytes(payload []byte) (models.ApiPolicy, error) {
	var msg authv1.ApiPolicyView
	if err := unmarshalProto(payload, &msg); err != nil {
		return models.ApiPolicy{}, err
	}
	if err := policyView("ApiPolicy publication", true, msg.GetId(), msg.GetSourceTemplateId(), msg.GetSourceTemplateRevision()); err != nil {
		return models.ApiPolicy{}, err
	}
	if row := ApiPolicyMessageFromProto(&msg); row != nil {
		return *row, nil
	}
	return models.ApiPolicy{}, nil
}

// FlowSummaryFromBytes parses a lifecycle flow summary publication. One
// without its flow ID returns a *errors.ResponseContractError, as the flow
// reads do.
func FlowSummaryFromBytes(payload []byte) (models.LifecycleFlowSummary, error) {
	var msg lifecyclev1.FlowSummaryView
	if err := unmarshalProto(payload, &msg); err != nil {
		return models.LifecycleFlowSummary{}, err
	}
	if err := requireStringID("FlowSummary publication", "flow_id", msg.GetFlowId()); err != nil {
		return models.LifecycleFlowSummary{}, err
	}
	return FlowSummaryMessageFromProto(&msg), nil
}

// FlowDetailFromBytes parses a lifecycle flow detail publication: the flow's
// summary and its observed steps.
func FlowDetailFromBytes(payload []byte) (models.LifecycleFlowDetail, error) {
	var msg lifecyclev1.FlowDetailView
	if err := unmarshalProto(payload, &msg); err != nil {
		return models.LifecycleFlowDetail{}, err
	}
	if msg.GetSummary() == nil {
		return models.LifecycleFlowDetail{}, &sdkerrors.RealtimeError{
			Msg: "proto decode: flow detail is missing summary",
		}
	}
	if err := requireStringID("FlowDetail publication", "flow_id", msg.GetSummary().GetFlowId()); err != nil {
		return models.LifecycleFlowDetail{}, err
	}
	return FlowDetailMessageFromProto(&msg), nil
}

// AccountIdentityFromBytes parses a public identity update.
func AccountIdentityFromBytes(payload []byte) (models.AccountIdentity, error) {
	var msg authv1.AccountIdentity
	if err := unmarshalProto(payload, &msg); err != nil {
		return models.AccountIdentity{}, err
	}
	return AccountIdentityFromProto(&msg), nil
}

// AddressBookInvalidationFromBytes parses an address book invalidation event.
func AddressBookInvalidationFromBytes(payload []byte) (models.AddressBookViewInvalidation, error) {
	var msg authv1.AddressBookViewInvalidated
	if err := unmarshalProto(payload, &msg); err != nil {
		return models.AddressBookViewInvalidation{}, err
	}
	return AddressBookInvalidationFromProto(&msg), nil
}

// MarketTradeBatchFromBytes returns a decoder for public market trade
// publications: a batch of trades in execution order, oldest first.
func MarketTradeBatchFromBytes(quantityScale int) func([]byte) ([]models.MarketTrade, error) {
	return func(payload []byte) ([]models.MarketTrade, error) {
		var msg marketdatav1.MarketTradeBatch
		if err := unmarshalProto(payload, &msg); err != nil {
			return nil, err
		}
		return marketTradesFromProto(msg.GetEvents(), quantityScale)
	}
}

// CandlePointFromBytes returns a decoder for candle point publications.
func CandlePointFromBytes(symbolID uint32, timeframe string, volumeScale int) func([]byte) (models.Candle, error) {
	return func(payload []byte) (models.Candle, error) {
		var point marketdatav1.CandlePoint
		if err := unmarshalProto(payload, &point); err != nil {
			return models.Candle{}, err
		}
		return CandlePointFromProto(&point, symbolID, timeframe, volumeScale), nil
	}
}

// PriceBandFromBytes returns a decoder for price band publications, whose
// payload is the price band read's response. symbol labels the prices.
func PriceBandFromBytes(symbol string) func([]byte) (models.LivePriceBand, error) {
	return func(payload []byte) (models.LivePriceBand, error) {
		var msg marketdatav1.GetPriceBandResponse
		if err := unmarshalProto(payload, &msg); err != nil {
			return models.LivePriceBand{}, err
		}
		return PriceBandFromProto(&msg, symbol)
	}
}

// HeatmapLiveBucketFromBytes parses a heatmap live bucket publication.
func HeatmapLiveBucketFromBytes(payload []byte) (models.ApiData, error) {
	var msg marketdatav1.HeatmapLiveBucket
	if err := unmarshalProto(payload, &msg); err != nil {
		return models.ApiData{}, err
	}
	return APIDataFromProto(&msg)
}

// ZippedAssetSupplyBatchFromBytes parses a zipper supply batch publication.
func ZippedAssetSupplyBatchFromBytes(payload []byte, scaleFn func(uint32) (int, bool)) (models.ZippedAssetSupplyBatch, error) {
	var msg zipperv1.ZippedAssetSupplyBatch
	if err := unmarshalProto(payload, &msg); err != nil {
		return models.ZippedAssetSupplyBatch{}, err
	}
	return ZippedAssetSupplyBatchFromProto(&msg, scaleFn)
}
