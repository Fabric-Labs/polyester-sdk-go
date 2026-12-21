package decode

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/Fabric-Labs/polyester-sdk-go/codecs"
	sdkerrors "github.com/Fabric-Labs/polyester-sdk-go/errors"
	orderv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/orders/v1"
	"github.com/Fabric-Labs/polyester-sdk-go/internal/ordercode"
	"github.com/Fabric-Labs/polyester-sdk-go/models"
	"google.golang.org/protobuf/proto"
)

// OrderFromProto decodes an order message. A refused batch replacement,
// which Orders.Get answers for 90 seconds without order terms, decodes with
// SymbolID 0, empty side, type, time in force, self-trade prevention mode and
// fee asset, and zero quantities that name no pair.
//
// Every order quantity is a plain proto3 field, so an omitted one is 0 and
// decodes as a zero quantity, as an original quantity of 0 does on a
// canceled order whose total the server took down to its filled quantity.
// A negative quantity returns a *errors.ResponseContractError.
func OrderFromProto(msg *orderv1.Order) (models.Order, error) {
	if msg == nil {
		return models.Order{}, nil
	}
	sid := msg.GetSymbolId()
	// Quantities name the order's pair, so the catalogs can scale them; an
	// order without one leaves them unnamed rather than naming pair 0.
	var qtyPair *uint32
	if sid != 0 {
		qtyPair = &sid
	}
	// qty decodes one quantity; err keeps the first refusal.
	var err error
	qty := func(scaled int64, field string) models.QtyScaled {
		q, qErr := codecs.DecodeQtyScaled(scaled, -1, "", qtyPair, field)
		if qErr != nil && err == nil {
			err = qErr
		}
		return q
	}
	order := models.Order{
		OrderID:       codecs.PublicID(msg, "order_id"),
		SymbolID:      sid,
		ClientOrderID: msg.GetClientOrderId(),
		Side:          codecs.OrderSideName(msg.GetSide()),
		Status:        orderStatusName(msg.GetStatus()),
		OrderType:     codecs.OrderTypeName(msg.GetOrderType()),
		TIF:           codecs.TimeInForceName(msg.GetTimeInForce()),
		// Current accepted total; changes after a successful modify.
		OrigQty:         qty(msg.GetOrigQtyScaled(), "Order.orig_qty_scaled"),
		CumQty:          qty(msg.GetCumQtyScaled(), "Order.cum_qty_scaled"),
		InheritedCumQty: qty(msg.GetInheritedCumQtyScaled(), "Order.inherited_cum_qty_scaled"),
		LeavesQty:       qty(msg.GetLeavesQtyScaled(), "Order.leaves_qty_scaled"),
		DisplayQty:      qty(msg.GetDisplayQtyScaled(), "Order.display_qty_scaled"),
		HiddenQty:       qty(msg.GetHiddenQtyScaled(), "Order.hidden_qty_scaled"),
		Price:           codecs.DecodePriceTicks(msg.GetPriceTicks(), ""),
		AvgPx:           codecs.DecodePriceTicks(msg.GetAvgPriceTicks(), ""),
		CreatedTsNs:     strconv.FormatUint(msg.GetCreatedTsNs(), 10),
		TerminalTsNs:    optionalTsNs(msg.GetTerminalTsNs()),
		Version:         msg.GetVersion(),
		PostOnly:        msg.GetPostOnly(),
		FeeAsset:        feeAssetName(msg.GetFeeAsset()),
		SelfTradePreventionMode: codecs.ProtoEnumName(
			msg.GetSelfTradePreventionMode(), msg.GetSelfTradePreventionMode().Number(),
		),
		SubmittedMaxQuoteDebitScaled: optionalScaledString(
			msg.SubmittedMaxQuoteDebitScaled,
		),
		SubmittedQuoteProceedsScaled: optionalScaledString(
			msg.SubmittedQuoteProceedsScaled,
		),
		AttachedRisk:         attachedRiskFromProto(msg.GetAttachedRisk()),
		Lineage:              orderLineageFromProto(msg.GetLineage()),
		Origin:               orderOriginFromProto(msg.GetOrigin()),
		OrderList:            orderListMembershipFromProto(msg.GetOrderList()),
		MarketClientRefPrice: optionalPriceTicks(msg.GetMarketClientRefPriceTicks()),
		MarketMaxSlippage:    optionalPriceTicks(msg.GetMarketMaxSlippageTicks()),
		MarketMaxSlippageBps: msg.GetMarketMaxSlippageBps(),
		ExpireAt:             codecs.FormatExpireAt(msg.GetExpireAt()),
		BatchRequestID:       codecs.PublicID(msg, "batch_request_id"),
		RejectReason:         orderRejectReasonLabel(msg.GetRejectReason()),
		CancelReason:         OrderCancelReasonLabel(msg.GetCancelReason()),
		AvgPriceE18:          u128(msg.GetAvgPriceE18()),
		CumNotional:          u128(msg.GetCumNotional()),
		FeeTotal:             orderFeeTotalFromProto(msg.GetFeeTotal(), qty),
	}
	if msg.StpReducedQuantity != nil {
		reduced := qty(msg.GetStpReducedQuantity(), "Order.stp_reduced_quantity")
		order.StpReducedQuantity = &reduced
	}
	if err != nil {
		return models.Order{}, err
	}
	return order, nil
}

// orderFeeTotalFromProto decodes an order's fee total; nil when the read
// carries none.
func orderFeeTotalFromProto(msg *orderv1.OrderFeeTotal, qty func(int64, string) models.QtyScaled) *models.OrderFeeTotal {
	if msg == nil {
		return nil
	}
	return &models.OrderFeeTotal{
		AmountE18: u128(msg.GetAmountE18()),
		IsRebate:  msg.GetIsRebate(),
		Qty:       qty(msg.GetQtyScaled(), "OrderFeeTotal.qty_scaled"),
	}
}

// OrderCancelReasonLabel names why a canceled order ended, for example
// "user_request". Unspecified (0) and unset decode as "", and a reason newer
// than this SDK as "unknown(N)".
func OrderCancelReasonLabel(reason orderv1.CancelReason) string {
	return codecs.ProtoEnumName(reason, reason.Number())
}

// orderRejectReasonLabel names a rejected order's refusal, or a refused
// order command, as a lowercase label without the ERROR_CODE_ prefix, for
// example "post_only_cross". Unspecified (0) and unset decode as "", and a
// code newer than this SDK as "UNKNOWN_ERROR_CODE(N)".
func orderRejectReasonLabel(code orderv1.ErrorCode) string {
	if code == orderv1.ErrorCode_ERROR_CODE_UNSPECIFIED {
		return ""
	}
	if name, ok := orderv1.ErrorCode_name[int32(code)]; ok {
		return strings.ToLower(strings.TrimPrefix(name, "ERROR_CODE_"))
	}
	return ordercode.Name(code)
}

// optionalTsNs formats a Unix-nanosecond timestamp; "" when unset (zero).
func optionalTsNs(tsNs uint64) string {
	if tsNs == 0 {
		return ""
	}
	return strconv.FormatUint(tsNs, 10)
}

// optionalPriceTicks decodes a price that zero (or less) leaves unset.
func optionalPriceTicks(ticks int64) *models.PriceTicks {
	if ticks <= 0 {
		return nil
	}
	price := codecs.DecodePriceTicks(ticks, "")
	return &price
}

// orderListMembershipFromProto decodes the order list that placed an order;
// nil for an order no list placed. The role is its name without LIST_.
func orderListMembershipFromProto(msg *orderv1.OrderListMembership) *models.OrderListMembership {
	if msg == nil {
		return nil
	}
	return &models.OrderListMembership{
		OrderListID: codecs.PublicID(msg, "order_list_id"),
		Role:        strings.TrimPrefix(codecs.ProtoEnumName(msg.GetRole(), msg.GetRole().Number()), "list_"),
	}
}

func orderOriginFromProto(msg *orderv1.OrderOrigin) *models.OrderOrigin {
	if msg == nil {
		return nil
	}
	out := &models.OrderOrigin{
		Scope:       codecs.ProtoEnumName(msg.GetScope(), msg.GetScope().Number()),
		TriggerType: codecs.ProtoEnumName(msg.GetTriggerType(), msg.GetTriggerType().Number()),
		ChildSeq:    msg.GetChildSeq(),
	}
	if msg.TriggerId != nil {
		out.TriggerID = codecs.PublicID(msg, "trigger_id")
	}
	if msg.ParentOrderId != nil {
		out.ParentOrderID = codecs.PublicID(msg, "parent_order_id")
	}
	if msg.SwapId != nil {
		out.SwapID = codecs.PublicID(msg, "swap_id")
	}
	if *out == (models.OrderOrigin{}) {
		return nil
	}
	return out
}

func orderLineageFromProto(msg *orderv1.OrderLineage) *models.OrderLineage {
	if msg == nil || (msg.GetId() == 0 && msg.GetGeneration() == 0) {
		return nil
	}
	return &models.OrderLineage{
		ID:         codecs.PublicID(msg, "id"),
		Generation: msg.GetGeneration(),
	}
}

func orderTransferFromProto(msg *orderv1.OrderTransfer) models.OrderTransfer {
	if msg == nil {
		return models.OrderTransfer{}
	}
	return models.OrderTransfer{
		MatchID:      strconv.FormatUint(msg.GetMatchId(), 10),
		SymbolID:     msg.GetSymbolId(),
		AssetID:      msg.GetAssetId(),
		AmountE18:    u128(msg.GetAmountE18()),
		IsDebit:      msg.GetIsDebit(),
		TransferCode: int32(msg.GetTransferCode()),
		AccountCode:  int32(msg.GetAccountCode()),
		TsNs:         strconv.FormatUint(msg.GetTsNs(), 10),
		TxID:         codecs.PublicID(msg, "tx_id"),
	}
}

func attachedRiskLegStateFromProto(state *orderv1.AttachedRiskLegState) *models.AttachedRiskLegState {
	if !hasMeaningfulAttachedRiskLegState(state) {
		return nil
	}
	out := &models.AttachedRiskLegState{}
	if status := state.GetStatus(); status != orderv1.AttachedRiskLegState_STATUS_UNSPECIFIED {
		out.Status = strings.ToLower(status.String())
	}
	if state.GetArmedTsNs() != 0 {
		out.ArmedTsNs = strconv.FormatUint(state.GetArmedTsNs(), 10)
	}
	if state.GetTerminalTsNs() != 0 {
		out.TerminalTsNs = strconv.FormatUint(state.GetTerminalTsNs(), 10)
	}
	if state.TriggerId != nil && state.GetTriggerId() != 0 {
		out.TriggerID = codecs.PublicID(state, "trigger_id")
	}
	if state.ChildOrderId != nil && state.GetChildOrderId() != 0 {
		out.ChildOrderID = codecs.PublicID(state, "child_order_id")
	}
	return out
}

// hasMeaningfulAttachedRiskLegState reports whether a leg's runtime state
// describes a configured leg. NOT_CONFIGURED means the parent has no such leg.
func hasMeaningfulAttachedRiskLegState(state *orderv1.AttachedRiskLegState) bool {
	return state != nil &&
		state.GetStatus() != orderv1.AttachedRiskLegState_NOT_CONFIGURED &&
		(state.GetStatus() != orderv1.AttachedRiskLegState_STATUS_UNSPECIFIED ||
			state.GetArmedTsNs() != 0 ||
			state.GetTerminalTsNs() != 0 ||
			(state.TriggerId != nil && state.GetTriggerId() != 0) ||
			(state.ChildOrderId != nil && state.GetChildOrderId() != 0))
}

// riskLegFromChild projects an attached take-profit/stop-loss policy and its
// runtime state onto the public RiskLeg. The child execution determines
// order_type/limit_price.
func riskLegFromChild(triggerPriceTicks int64, source orderv1.TriggerPriceSource, child *orderv1.RiskExecution, state *orderv1.AttachedRiskLegState, policyUsable bool) *models.RiskLeg {
	if !policyUsable && !hasMeaningfulAttachedRiskLegState(state) {
		return nil
	}
	leg := &models.RiskLeg{
		State: attachedRiskLegStateFromProto(state),
	}
	if !policyUsable {
		return leg
	}
	if triggerPriceTicks > 0 {
		leg.TriggerPrice = codecs.DecodePriceTicks(triggerPriceTicks, "")
	}
	leg.TriggerPriceSource = codecs.TriggerPriceSourceName(source)
	if child != nil {
		switch {
		case child.GetMarketIoc() != nil:
			leg.OrderType = "market"
		case child.GetLimitGtc() != nil:
			leg.OrderType = "limit"
			leg.LimitPrice = codecs.DecodePriceTicks(child.GetLimitGtc().GetPriceTicks(), "")
		}
	}
	return leg
}

func riskLegFromTakeProfit(policy *orderv1.TakeProfitPolicy, state *orderv1.AttachedRiskLegState) *models.RiskLeg {
	if policy == nil {
		return riskLegFromChild(0, 0, nil, state, false)
	}
	return riskLegFromChild(policy.GetTriggerPriceTicks(), policy.GetTriggerPriceSource(), policy.GetChild(), state, policy.GetTriggerPriceTicks() > 0)
}

func riskLegFromStopLoss(policy *orderv1.StopLossPolicy, state *orderv1.AttachedRiskLegState) *models.RiskLeg {
	if policy == nil {
		return riskLegFromChild(0, 0, nil, state, false)
	}
	return riskLegFromChild(policy.GetTriggerPriceTicks(), policy.GetTriggerPriceSource(), policy.GetChild(), state, policy.GetTriggerPriceTicks() > 0)
}

func trailingStopFromPolicy(policy *orderv1.TrailingStopPolicy, state *orderv1.AttachedRiskLegState) *models.TrailingStop {
	if policy == nil {
		if !hasMeaningfulAttachedRiskLegState(state) {
			return nil
		}
		return &models.TrailingStop{State: attachedRiskLegStateFromProto(state)}
	}
	distanceTicks := policy.GetTrailingDistanceTicks()
	distanceBps := policy.GetTrailingDistanceBps()
	policyUsable := distanceTicks > 0 || distanceBps > 0
	if !policyUsable && !hasMeaningfulAttachedRiskLegState(state) {
		return nil
	}
	// OrderType is not on the trailing-stop policy wire. A buy-back limit
	// makes the child a limit IOC at that price; without one it is a market
	// execution.
	out := &models.TrailingStop{
		State: attachedRiskLegStateFromProto(state),
	}
	if !policyUsable {
		return out
	}
	out.DistanceTicks = distanceTicks
	out.DistanceBps = distanceBps
	if ticks := policy.GetMaxSlippageTicks(); ticks > 0 {
		out.MaxSlippageTicks = ticks
	}
	if bps := policy.GetMaxSlippageBps(); bps > 0 {
		out.MaxSlippageBps = bps
	}
	if policy.GetActivationPriceTicks() > 0 {
		out.ActivationPrice = codecs.DecodePriceTicks(policy.GetActivationPriceTicks(), "")
	}
	out.LimitPrice = optionalPriceTicks(policy.GetLimitPriceTicks())
	out.TriggerPriceSource = codecs.TriggerPriceSourceName(policy.GetTriggerPriceSource())
	return out
}

func attachedRiskFromProto(msg *orderv1.AttachedRisk) *models.AttachedRisk {
	if msg == nil {
		return nil
	}
	var takeProfit *models.RiskLeg
	if tp := msg.GetTakeProfit(); tp != nil {
		takeProfit = riskLegFromTakeProfit(tp.GetPolicy(), tp.GetState())
	}
	var trailingStop *models.TrailingStop
	if ts := msg.GetTrailingStop(); ts != nil {
		trailingStop = trailingStopFromPolicy(ts.GetPolicy(), ts.GetState())
	}
	var stopLoss *models.RiskLeg
	if sl := msg.GetStopLoss(); sl != nil {
		stopLoss = riskLegFromStopLoss(sl.GetPolicy(), sl.GetState())
	}
	if takeProfit == nil && stopLoss == nil && trailingStop == nil {
		return nil
	}
	return &models.AttachedRisk{
		TakeProfit:   takeProfit,
		StopLoss:     stopLoss,
		TrailingStop: trailingStop,
		Oco:          msg.GetOco(),
	}
}

func orderStatusName(v orderv1.OrderStatus) string {
	switch v {
	case orderv1.OrderStatus_PENDING:
		return "pending"
	case orderv1.OrderStatus_PENDING_CANCEL:
		return "pending_cancel"
	case orderv1.OrderStatus_WORKING:
		return "working"
	case orderv1.OrderStatus_FILLED:
		return "filled"
	case orderv1.OrderStatus_CANCELED:
		return "canceled"
	case orderv1.OrderStatus_REJECTED:
		return "rejected"
	default:
		return ""
	}
}

// OrdersListFromOpen decodes open orders response. An order without its ID,
// or with a lineage without its ID, returns a *errors.ResponseContractError.
func OrdersListFromOpen(msg *orderv1.GetOpenOrdersResponse) (models.OrdersList, error) {
	if err := requireOrderIDs("GetOpenOrders", msg.GetOrders()...); err != nil {
		return models.OrdersList{}, err
	}
	return ordersList(msg.GetOrders(), msg.GetNextPageToken())
}

// OrdersListFromHistory decodes order history response. An order without its
// ID, or with a lineage without its ID, returns a *errors.ResponseContractError.
func OrdersListFromHistory(msg *orderv1.GetOrderHistoryResponse) (models.OrdersList, error) {
	if err := requireOrderIDs("GetOrderHistory", msg.GetOrders()...); err != nil {
		return models.OrdersList{}, err
	}
	return ordersList(msg.GetOrders(), msg.GetNextPageToken())
}

// requireOrderIDs refuses an order read without the order's ID, or with a
// lineage that has no ID.
func requireOrderIDs(operation string, orders ...*orderv1.Order) error {
	for _, o := range orders {
		if err := requireID(operation, "order_id", o.GetOrderId()); err != nil {
			return err
		}
		if err := requireLineageID(operation, o.GetLineage()); err != nil {
			return err
		}
	}
	return nil
}

// requireLineageID refuses a lineage that is present without its ID.
func requireLineageID(operation string, lineage *orderv1.OrderLineage) error {
	if lineage == nil {
		return nil
	}
	return requireID(operation, "lineage.id", lineage.GetId())
}

// requireTradeIDs refuses a trade without its match ID, order ID or market,
// or with a lineage that has no ID.
func requireTradeIDs(operation string, trades []*orderv1.UserTrade) error {
	for _, t := range trades {
		if err := requireID(operation, "match_id", t.GetMatchId()); err != nil {
			return err
		}
		if err := requireID(operation, "order_id", t.GetOrderId()); err != nil {
			return err
		}
		if err := requireID(operation, "symbol_id", uint64(t.GetSymbolId())); err != nil {
			return err
		}
		if err := requireLineageID(operation, t.GetLineage()); err != nil {
			return err
		}
	}
	return nil
}

func ordersList(orders []*orderv1.Order, token string) (models.OrdersList, error) {
	out, err := OrdersFromProto(orders)
	if err != nil {
		return models.OrdersList{}, err
	}
	return models.OrdersList{Orders: out, NextPageToken: token}, nil
}

// UserTradeFromProto decodes a user trade. A negative quantity returns a
// *errors.ResponseContractError.
func UserTradeFromProto(msg *orderv1.UserTrade) (models.UserTrade, error) {
	if msg == nil {
		return models.UserTrade{}, nil
	}
	sid := msg.GetSymbolId()
	qty, err := codecs.DecodeQtyScaled(msg.GetQtyScaled(), -1, "", &sid, "UserTrade.qty_scaled")
	if err != nil {
		return models.UserTrade{}, err
	}
	return models.UserTrade{
		SymbolID:               sid,
		MatchID:                strconv.FormatUint(msg.GetMatchId(), 10),
		OrderID:                codecs.PublicID(msg, "order_id"),
		Side:                   codecs.OrderSideName(msg.GetSide()),
		Liquidity:              FillRoleName(msg.GetLiquidity()),
		Price:                  codecs.DecodePriceTicks(msg.GetPriceTicks(), ""),
		Qty:                    qty,
		FeeAmountE18:           u128(msg.GetFeeAmountE18()),
		FeeAsset:               feeAssetName(msg.GetFeeAsset()),
		ReferralShareAmountE18: u128(msg.GetReferralShareAmountE18()),
		TsNs:                   strconv.FormatUint(msg.GetTsNs(), 10),
		FeeIsRebate:            msg.GetFeeIsRebate(),
		Lineage:                orderLineageFromProto(msg.GetLineage()),
		IntegratorID:           codecs.PublicID(msg, "integrator_id"),
		IntegratorFeeAmountE18: u128(msg.GetIntegratorFeeAmountE18()),
	}, nil
}

// userTradesFromProto decodes user trades in order.
func userTradesFromProto(msgs []*orderv1.UserTrade) ([]models.UserTrade, error) {
	out := make([]models.UserTrade, 0, len(msgs))
	for _, msg := range msgs {
		trade, err := UserTradeFromProto(msg)
		if err != nil {
			return nil, err
		}
		out = append(out, trade)
	}
	return out, nil
}

func feeAssetName(asset orderv1.FeeAsset) string {
	switch asset {
	case orderv1.FeeAsset_FEE_ASSET_UNSPECIFIED:
		return ""
	case orderv1.FeeAsset_QUOTE:
		return "quote"
	case orderv1.FeeAsset_BASE:
		return "base"
	default:
		return fmt.Sprintf("unknown(%d)", asset)
	}
}

func optionalScaledString(value *int64) string {
	if value == nil {
		return ""
	}
	return strconv.FormatInt(*value, 10)
}

func qtyFromScaled(value int64, field string) (*models.QtyScaled, error) {
	if value == 0 {
		return nil, nil
	}
	qty, err := codecs.DecodeQtyScaled(value, -1, "", nil, field)
	if err != nil {
		return nil, err
	}
	return &qty, nil
}

// requireOrderTransferIDs refuses a settlement transfer leg without its
// transfer ID (tx_id, "0" included).
func requireOrderTransferIDs(operation string, transfers []*orderv1.OrderTransfer) error {
	for _, t := range transfers {
		if _, err := requirePublicID(operation, "transfers.tx_id", t, "tx_id"); err != nil {
			return err
		}
	}
	return nil
}

// UserTradesListFromProto decodes user trades list. A trade without its
// match_id, order_id or symbol_id, or with a lineage without its ID, or a
// settlement transfer without its tx_id, returns a
// *errors.ResponseContractError.
func UserTradesListFromProto(msg *orderv1.GetUserTradesResponse) (models.UserTradesList, error) {
	if err := requireTradeIDs("GetUserTrades", msg.GetTrades()); err != nil {
		return models.UserTradesList{}, err
	}
	if err := requireOrderTransferIDs("GetUserTrades", msg.GetTransfers()); err != nil {
		return models.UserTradesList{}, err
	}
	trades, err := userTradesFromProto(msg.GetTrades())
	if err != nil {
		return models.UserTradesList{}, err
	}
	transfers := make([]models.OrderTransfer, 0, len(msg.GetTransfers()))
	for _, item := range msg.GetTransfers() {
		transfers = append(transfers, orderTransferFromProto(item))
	}
	return models.UserTradesList{
		Trades:        trades,
		Transfers:     transfers,
		NextPageToken: msg.GetNextPageToken(),
	}, nil
}

// GetOrderFromProto decodes get order response. A reply without its order, an
// order without its ID, a trade without its match_id, order_id or symbol_id,
// an order or trade lineage without its ID, or a settlement transfer without
// its tx_id, returns a *errors.ResponseContractError.
func GetOrderFromProto(msg *orderv1.GetOrderResponse) (models.GetOrderResult, error) {
	if msg.GetOrder() == nil {
		return models.GetOrderResult{}, &sdkerrors.ResponseContractError{Operation: "GetOrder", Msg: "missing order"}
	}
	if err := requireOrderIDs("GetOrder", msg.GetOrder()); err != nil {
		return models.GetOrderResult{}, err
	}
	if err := requireTradeIDs("GetOrder", msg.GetTrades()); err != nil {
		return models.GetOrderResult{}, err
	}
	if err := requireOrderTransferIDs("GetOrder", msg.GetTransfers()); err != nil {
		return models.GetOrderResult{}, err
	}
	var order *models.Order
	if msg.GetOrder() != nil {
		o, err := OrderFromProto(msg.GetOrder())
		if err != nil {
			return models.GetOrderResult{}, err
		}
		order = &o
	}
	trades, err := userTradesFromProto(msg.GetTrades())
	if err != nil {
		return models.GetOrderResult{}, err
	}
	transfers := make([]models.OrderTransfer, 0, len(msg.GetTransfers()))
	for _, item := range msg.GetTransfers() {
		transfers = append(transfers, orderTransferFromProto(item))
	}
	return models.GetOrderResult{
		Order:              order,
		Trades:             trades,
		Transfers:          transfers,
		NextPageToken:      msg.GetNextPageToken(),
		ExecutionsComplete: msg.GetExecutionsComplete(),
	}, nil
}

// OrderMutationFromProto decodes order mutation response.
//
// CreateOrderResponse acknowledges admission only and no longer carries a
// status field; synthesize "accepted".
func OrderMutationFromProto(msg *orderv1.CreateOrderResponse) (models.OrderMutationResult, error) {
	if msg.GetOrderId() == 0 {
		return models.OrderMutationResult{}, &sdkerrors.ResponseContractError{Operation: "CreateOrder", Msg: "missing order_id"}
	}
	result := orderMutation("accepted", msg, msg.GetClientOrderId())
	if value := msg.GetResolvedBaseQtyScaled(); value != 0 {
		result.ResolvedBaseQtyScaled = strconv.FormatInt(value, 10)
		qty, err := qtyFromScaled(value, "CreateOrderResponse.resolved_base_qty_scaled")
		if err != nil {
			return models.OrderMutationResult{}, err
		}
		result.ResolvedBaseQty = qty
	}
	result.SubmittedMaxQuoteDebitScaled = optionalScaledString(msg.SubmittedMaxQuoteDebitScaled)
	result.SubmittedQuoteProceedsScaled = optionalScaledString(msg.SubmittedQuoteProceedsScaled)
	result.AttachedRiskTriggerIDs = attachedRiskTriggerIDs(msg)
	result.AcceptedTsNs = pairedTsNs(msg.GetAcceptedAtTsNs(), msg.GetAcceptedAt())
	return result, nil
}

// attachedRiskTriggerIDs reads the attached risk trigger IDs of msg, a reply
// that carries them in take_profit_trigger_id, stop_loss_trigger_id and
// trailing_stop_trigger_id.
func attachedRiskTriggerIDs(msg proto.Message) models.AttachedRiskTriggerIDs {
	return models.AttachedRiskTriggerIDs{
		TakeProfitTriggerID:   codecs.PublicID(msg, "take_profit_trigger_id"),
		StopLossTriggerID:     codecs.PublicID(msg, "stop_loss_trigger_id"),
		TrailingStopTriggerID: codecs.PublicID(msg, "trailing_stop_trigger_id"),
	}
}

// OrderMutationFromCancel decodes cancel response.
func OrderMutationFromCancel(msg *orderv1.CancelOrderResponse) (models.OrderMutationResult, error) {
	if dryRun := DryRunResultFromProto(msg.GetDryRunResult()); dryRun != nil {
		// A dry run names the order and leaves the status unset.
		if err := requireID("CancelOrder", "order_id", msg.GetOrderId()); err != nil {
			return models.OrderMutationResult{}, err
		}
		result := orderMutation("dry_run", msg, "")
		result.DryRunResult = dryRun
		return result, nil
	}
	status := cancelOrderStatusName(msg.GetStatus())
	if msg.GetOrderId() == 0 || status == "" {
		return models.OrderMutationResult{}, &sdkerrors.ResponseContractError{Operation: "CancelOrder", Msg: "missing order_id or status"}
	}
	return orderMutation(status, msg, ""), nil
}

func cancelOrderStatusName(status orderv1.CancelOrderResponse_Status) string {
	switch status {
	case orderv1.CancelOrderResponse_ACCEPTED:
		return "accepted"
	default:
		return ""
	}
}

// orderMutation is the result of an order write whose reply msg names the
// order in its order_id.
func orderMutation(status string, msg proto.Message, clientOrderID string) models.OrderMutationResult {
	return models.OrderMutationResult{
		Status:        status,
		OrderID:       codecs.PublicID(msg, "order_id"),
		ClientOrderID: clientOrderID,
	}
}

// PreviewOrderFromProto decodes the advisory PreviewOrder admission response.
//
// baseScale / symbol come from the service layer (catalog lookup) so resolved
// base quantity can be typed when present. Fee/quote estimates are no longer on
// the wire.
func PreviewOrderFromProto(
	msg *orderv1.PreviewOrderResponse,
	baseScale int,
	symbol string,
	symbolID *uint32,
) (models.PreviewOrderResult, error) {
	if msg == nil {
		return models.PreviewOrderResult{}, nil
	}
	if msg.GetEvaluatedAt() == nil {
		return models.PreviewOrderResult{}, &sdkerrors.ResponseContractError{
			Operation: "PreviewOrder",
			Msg:       "successful response is missing evaluated_at",
		}
	}
	result := models.PreviewOrderResult{}
	if msg.Admissible != nil {
		admissible := msg.GetAdmissible()
		result.Admissible = &admissible
	}
	if rejection := msg.GetRejection(); rejection != nil {
		result.Rejection = orderErrorDetailFromProto(rejection)
		if rejection.PriceBandLimitTicks != nil {
			limit := codecs.DecodePriceTicks(rejection.GetPriceBandLimitTicks(), symbol)
			result.Rejection.PriceBandLimit = &limit
		}
	}
	if msg.ResolvedBaseQtyScaled != nil {
		value := msg.GetResolvedBaseQtyScaled()
		result.ResolvedBaseQtyScaled = strconv.FormatInt(value, 10)
		qty, err := codecs.DecodeQtyScaled(value, baseScale, symbol, symbolID, "PreviewOrderResponse.resolved_base_qty_scaled")
		if err != nil {
			return models.PreviewOrderResult{}, err
		}
		result.ResolvedBaseQty = &qty
	}
	if msg.ProtectedPriceBoundTicks != nil {
		price := codecs.DecodePriceTicks(msg.GetProtectedPriceBoundTicks(), symbol)
		result.ProtectedPriceBound = &price
	}
	result.EvaluatedAtMs = msg.GetEvaluatedAt().AsTime().UnixMilli()
	return result, nil
}

func orderErrorDetailFromProto(msg *orderv1.ErrorDetail) *models.OrderErrorDetail {
	if msg == nil {
		return nil
	}
	return &models.OrderErrorDetail{
		Code:       ordercode.Name(msg.GetCode()),
		Violations: fieldViolationsFromProto(msg),
		RateLimit:  RateLimitDetailFromProto(msg.GetRateLimit()),
	}
}

// fieldViolationsFromProto copies the field violations of an order error
// detail in the order sent; nil when it has none.
func fieldViolationsFromProto(msg *orderv1.ErrorDetail) []models.OrderFieldViolation {
	violations := msg.GetViolations()
	if len(violations) == 0 {
		return nil
	}
	out := make([]models.OrderFieldViolation, 0, len(violations))
	for _, v := range violations {
		if v == nil {
			continue
		}
		out = append(out, models.OrderFieldViolation{
			FieldPath: v.GetFieldPath(),
			RuleID:    v.GetRuleId(),
			Message:   v.GetMessage(),
		})
	}
	return out
}

// ModifyOrderFromProto decodes modify order response.
func ModifyOrderFromProto(msg *orderv1.ModifyOrderResponse) (models.ModifyOrderResult, error) {
	if dryRun := DryRunResultFromProto(msg.GetDryRunResult()); dryRun != nil {
		// A dry run leaves the other outcome fields empty.
		return models.ModifyOrderResult{TsNs: pairedTsNs(msg.GetTsNs(), msg.GetTs()), DryRunResult: dryRun}, nil
	}
	action := modifyActionName(msg.GetActionTaken())
	if action == "" || msg.GetOldOrderId() == 0 || msg.GetFinalOrderId() == 0 {
		return models.ModifyOrderResult{}, &sdkerrors.ResponseContractError{Operation: "ModifyOrder", Msg: "missing action_taken, old_order_id, or final_order_id"}
	}
	return models.ModifyOrderResult{
		ActionTaken:            action,
		OldOrderID:             codecs.PublicID(msg, "old_order_id"),
		FinalOrderID:           codecs.PublicID(msg, "final_order_id"),
		Code:                   ordercode.FromName(msg.GetCode()),
		TsNs:                   pairedTsNs(msg.GetTsNs(), msg.GetTs()),
		AttachedRiskTriggerIDs: attachedRiskTriggerIDs(msg),
	}, nil
}

// ModifyOrderResultReadFromProto decodes a GetModifyOrderResult reply. An
// answered result is an applied modification, with its action and order IDs,
// or a rejected one, with no action and its code; anything else, an answered
// phase without a result or a reply without a phase, breaks the contract.
func ModifyOrderResultReadFromProto(msg *orderv1.GetModifyOrderResultResponse) (models.ModifyOrderResultRead, error) {
	out := models.ModifyOrderResultRead{RequestID: msg.GetRequestId()}
	switch phase := msg.GetPhase(); phase {
	case orderv1.ModifyOrderResultPhase_MODIFY_ORDER_RESULT_PHASE_IN_FLIGHT:
		out.Phase = "in_flight"
		return out, nil
	case orderv1.ModifyOrderResultPhase_MODIFY_ORDER_RESULT_PHASE_ANSWERED:
		out.Phase = "answered"
	case orderv1.ModifyOrderResultPhase_MODIFY_ORDER_RESULT_PHASE_UNSPECIFIED:
		return models.ModifyOrderResultRead{}, &sdkerrors.ResponseContractError{Operation: "GetModifyOrderResult", Msg: "missing phase"}
	default:
		out.Phase = fmt.Sprintf("unknown(%d)", int32(phase))
		return out, nil
	}
	result := msg.GetResult()
	if result == nil {
		return models.ModifyOrderResultRead{}, &sdkerrors.ResponseContractError{Operation: "GetModifyOrderResult", Msg: "answered without a result"}
	}
	if result.GetActionTaken() == orderv1.ModifyActionTaken_MODIFY_ACTION_UNSPECIFIED {
		if result.GetCode() == "" {
			return models.ModifyOrderResultRead{}, &sdkerrors.ResponseContractError{Operation: "GetModifyOrderResult", Msg: "answered result has neither an action nor a code"}
		}
		out.Result = &models.ModifyOrderResult{
			OldOrderID:   codecs.PublicID(result, "old_order_id"),
			FinalOrderID: codecs.PublicID(result, "final_order_id"),
			Code:         ordercode.FromName(result.GetCode()),
			TsNs:         pairedTsNs(result.GetTsNs(), result.GetTs()),
		}
		return out, nil
	}
	applied, err := ModifyOrderFromProto(result)
	if err != nil {
		return models.ModifyOrderResultRead{}, &sdkerrors.ResponseContractError{Operation: "GetModifyOrderResult", Msg: "answered result: missing action_taken, old_order_id, or final_order_id"}
	}
	out.Result = &applied
	return out, nil
}

func modifyActionName(v orderv1.ModifyActionTaken) string {
	switch v {
	case orderv1.ModifyActionTaken_AMENDED:
		return "amended"
	case orderv1.ModifyActionTaken_REPLACED:
		return "replaced"
	default:
		return ""
	}
}

// CancelAllFromProto decodes cancel all response.
func CancelAllFromProto(msg *orderv1.CancelAllOrdersResponse) (models.CancelAllOrdersResult, error) {
	status := cancelAllStatusName(msg.GetStatus())
	if status == "" {
		return models.CancelAllOrdersResult{}, &sdkerrors.ResponseContractError{Operation: "CancelAllOrders",
			Msg: fmt.Sprintf("invalid CancelAllOrders response: unknown status %d", msg.GetStatus()),
		}
	}
	matched, submitted, failed := msg.GetMatchedOrders(), msg.GetSubmittedCancels(), msg.GetFailedCancels()
	if status == "submitted" && uint64(submitted)+uint64(failed) != uint64(matched) {
		return models.CancelAllOrdersResult{}, &sdkerrors.ResponseContractError{Operation: "CancelAllOrders", Msg: "submitted and failed counts do not equal matched_orders"}
	}
	if status == "dry_run" && (submitted != 0 || failed != 0 || msg.GetTotalCancelled() != 0 || len(msg.GetCancelledOrders()) != 0) {
		return models.CancelAllOrdersResult{}, &sdkerrors.ResponseContractError{Operation: "CancelAllOrders", Msg: "dry_run reported submitted, failed or cancelled orders"}
	}
	var cancelled []models.CancelledOrder
	for _, order := range msg.GetCancelledOrders() {
		if err := requireID("CancelAllOrders", "order_id", order.GetOrderId()); err != nil {
			return models.CancelAllOrdersResult{}, err
		}
		cancelled = append(cancelled, models.CancelledOrder{
			OrderID:       codecs.PublicID(order, "order_id"),
			ClientOrderID: order.GetClientOrderId(),
		})
	}
	return models.CancelAllOrdersResult{
		Status:           status,
		MatchedOrders:    int(msg.GetMatchedOrders()),
		SubmittedCancels: int(msg.GetSubmittedCancels()),
		FailedCancels:    int(msg.GetFailedCancels()),
		CancelledOrders:  cancelled,
		TotalCancelled:   int(msg.GetTotalCancelled()),
		Truncated:        msg.GetTruncated(),
		ListingStatus:    cancelAllListingStatusName(msg.GetListingStatus()),
		MatchedTriggers:  int(msg.GetMatchedTriggers()),
		TsNs:             pairedTsNs(msg.GetTsNs(), msg.GetTs()),
	}, nil
}

func cancelAllStatusName(status orderv1.CancelAllOrdersResponse_Status) string {
	switch status {
	case orderv1.CancelAllOrdersResponse_SUBMITTED:
		return "submitted"
	case orderv1.CancelAllOrdersResponse_DRY_RUN:
		return "dry_run"
	default:
		return ""
	}
}

func cancelAllListingStatusName(status orderv1.CancelAllOrdersResponse_ListingStatus) string {
	switch status {
	case orderv1.CancelAllOrdersResponse_LISTING_UNSPECIFIED:
		return ""
	case orderv1.CancelAllOrdersResponse_INCLUDED:
		return "included"
	case orderv1.CancelAllOrdersResponse_NOT_RETAINED_READ_OPEN_ORDERS:
		return "not_retained_read_open_orders"
	default:
		return fmt.Sprintf("unknown(%d)", status)
	}
}

// BatchReplaceFromProto decodes batch replace admission receipt.
func BatchReplaceFromProto(msg *orderv1.BatchReplaceOrdersResponse) (models.BatchReplaceOrdersResult, error) {
	if msg.GetBatchRequestId() == 0 {
		return models.BatchReplaceOrdersResult{}, &sdkerrors.ResponseContractError{
			Operation: "BatchReplaceOrders", Msg: "missing batch_request_id",
		}
	}
	status := batchReplaceAdmissionStatusName(msg.GetStatus())
	if status == "" {
		return models.BatchReplaceOrdersResult{}, &sdkerrors.ResponseContractError{
			Operation: "BatchReplaceOrders",
			Msg:       fmt.Sprintf("unknown admission status: %d", msg.GetStatus()),
		}
	}
	results := make([]models.BatchReplaceAdmissionItem, 0, len(msg.GetResults()))
	decodedAccepted := 0
	decodedRejected := 0
	for _, item := range msg.GetResults() {
		itemStatus := batchReplaceItemAdmissionStatusName(item.GetStatus())
		switch itemStatus {
		case "admitted":
			decodedAccepted++
		case "rejected":
			decodedRejected++
		default:
			return models.BatchReplaceOrdersResult{}, &sdkerrors.ResponseContractError{
				Operation: "BatchReplaceOrders",
				Msg:       fmt.Sprintf("batch replace response has unknown item status: %d", item.GetStatus()),
			}
		}
		// An admitted item names the order it targets, and a REPLACED one
		// its successor; a rejected item may name neither.
		if itemStatus == "admitted" {
			if err := requireID("BatchReplaceOrders", "admitted item old_order_id", item.GetOldOrderId()); err != nil {
				return models.BatchReplaceOrdersResult{}, err
			}
			if item.GetActionTaken() == orderv1.ModifyActionTaken_REPLACED {
				if err := requireID("BatchReplaceOrders", "REPLACED item replacement_order_id", item.GetReplacementOrderId()); err != nil {
					return models.BatchReplaceOrdersResult{}, err
				}
			}
		}
		results = append(results, models.BatchReplaceAdmissionItem{
			ItemIndex:          item.GetItemIndex(),
			Status:             itemStatus,
			OldOrderID:         codecs.PublicID(item, "old_order_id"),
			ReplacementOrderID: codecs.PublicID(item, "replacement_order_id"),
			ClientOrderID:      item.GetClientOrderId(),
			Code:               ordercode.Refusal(item.GetError(), item.GetCode()),
			ActionTaken:        modifyActionName(item.GetActionTaken()),
			ExistingOrderID:    codecs.PublicID(item.GetError(), "existing_order_id"),
			RateLimit:          RateLimitDetailFromProto(item.GetError().GetRateLimit()),
			Violations:         fieldViolationsFromProto(item.GetError()),
		})
	}
	accepted := int(msg.GetAcceptedCount())
	rejected := int(msg.GetRejectedCount())
	if accepted != decodedAccepted || rejected != decodedRejected || accepted+rejected != len(results) {
		return models.BatchReplaceOrdersResult{}, &sdkerrors.ResponseContractError{
			Operation: "BatchReplaceOrders",
			Msg: fmt.Sprintf(
				"batch replace response counts do not match decoded outcomes: accepted=%d/%d rejected=%d/%d results=%d",
				accepted, decodedAccepted, rejected, decodedRejected, len(results),
			),
		}
	}
	return models.BatchReplaceOrdersResult{
		BatchRequestID: codecs.PublicID(msg, "batch_request_id"),
		Status:         status,
		Results:        results,
		AcceptedCount:  accepted,
		RejectedCount:  rejected,
		AcceptedTsNs:   pairedTsNs(msg.GetAcceptedTsNs(), msg.GetAcceptedTs()),
	}, nil
}

// BatchReplaceStatusFromProto decodes get batch replace status response.
func BatchReplaceStatusFromProto(msg *orderv1.GetBatchReplaceStatusResponse) (models.BatchReplaceStatusResult, error) {
	if msg.GetBatchRequestId() == 0 {
		return models.BatchReplaceStatusResult{}, &sdkerrors.ResponseContractError{
			Operation: "GetBatchReplaceStatus", Msg: "missing batch_request_id",
		}
	}
	admission := batchReplaceAdmissionStatusName(msg.GetAdmissionStatus())
	if admission == "" {
		return models.BatchReplaceStatusResult{}, &sdkerrors.ResponseContractError{
			Operation: "GetBatchReplaceStatus",
			Msg:       fmt.Sprintf("unknown admission status: %d", msg.GetAdmissionStatus()),
		}
	}
	items := make([]models.BatchReplaceStatusItem, 0, len(msg.GetItems()))
	rejectedPhases := 0
	for _, item := range msg.GetItems() {
		phase := batchReplacePhaseName(item.GetPhase())
		if phase == "" {
			return models.BatchReplaceStatusResult{}, &sdkerrors.ResponseContractError{
				Operation: "GetBatchReplaceStatus",
				Msg:       fmt.Sprintf("unknown batch replace phase: %d", item.GetPhase()),
			}
		}
		if phase == "rejected" {
			rejectedPhases++
		}
		// Past admission (admitted, working or terminal, where the successor
		// or the amended order reached a terminal state) an item names the
		// order it targets, and a REPLACED one its successor. A rejected item
		// may name neither.
		if phase != "rejected" {
			if err := requireID("GetBatchReplaceStatus", "item old_order_id", item.GetOldOrderId()); err != nil {
				return models.BatchReplaceStatusResult{}, err
			}
			if item.GetActionTaken() == orderv1.ModifyActionTaken_REPLACED {
				if err := requireID("GetBatchReplaceStatus", "REPLACED item replacement_order_id", item.GetReplacementOrderId()); err != nil {
					return models.BatchReplaceStatusResult{}, err
				}
			}
		}
		replacementOrderID := ""
		if item.GetReplacementOrderId() != 0 {
			replacementOrderID = codecs.PublicID(item, "replacement_order_id")
		}
		items = append(items, models.BatchReplaceStatusItem{
			ItemIndex:          item.GetItemIndex(),
			Phase:              phase,
			OldOrderID:         codecs.PublicID(item, "old_order_id"),
			ReplacementOrderID: replacementOrderID,
			OrderStatus:        orderStatusName(item.GetOrderStatus()),
			Code:               ordercode.FromName(item.GetCode()),
			UpdatedTsNs:        item.GetUpdatedTsNs(),
			ActionTaken:        modifyActionName(item.GetActionTaken()),
		})
	}
	// The counts describe admission. An item admitted and then refused when
	// applied reads rejected but still counts as accepted, so only the
	// admission rejections bound the rejected phases.
	accepted := int(msg.GetAcceptedCount())
	rejected := int(msg.GetRejectedCount())
	if rejected > rejectedPhases || accepted+rejected != len(items) {
		return models.BatchReplaceStatusResult{}, &sdkerrors.ResponseContractError{
			Operation: "GetBatchReplaceStatus",
			Msg: fmt.Sprintf(
				"batch replace status counts do not match decoded phases: accepted=%d rejected=%d rejected_phases=%d items=%d",
				accepted, rejected, rejectedPhases, len(items),
			),
		}
	}
	return models.BatchReplaceStatusResult{
		BatchRequestID:  codecs.PublicID(msg, "batch_request_id"),
		AdmissionStatus: admission,
		Items:           items,
		AcceptedCount:   accepted,
		RejectedCount:   rejected,
		AcceptedTsNs:    msg.GetAcceptedTsNs(),
		UpdatedTsNs:     msg.GetUpdatedTsNs(),
	}, nil
}

func batchReplaceAdmissionStatusName(v orderv1.BatchReplaceAdmissionStatus) string {
	switch v {
	case orderv1.BatchReplaceAdmissionStatus_BATCH_REPLACE_ADMISSION_STATUS_ADMITTED:
		return "admitted"
	case orderv1.BatchReplaceAdmissionStatus_BATCH_REPLACE_ADMISSION_STATUS_PARTIALLY_ADMITTED:
		return "partially_admitted"
	case orderv1.BatchReplaceAdmissionStatus_BATCH_REPLACE_ADMISSION_STATUS_REJECTED:
		return "rejected"
	default:
		return ""
	}
}

func batchReplaceItemAdmissionStatusName(v orderv1.BatchReplaceItemAdmissionStatus) string {
	switch v {
	case orderv1.BatchReplaceItemAdmissionStatus_BATCH_REPLACE_ITEM_ADMISSION_STATUS_ADMITTED:
		return "admitted"
	case orderv1.BatchReplaceItemAdmissionStatus_BATCH_REPLACE_ITEM_ADMISSION_STATUS_REJECTED:
		return "rejected"
	default:
		return ""
	}
}

func batchReplacePhaseName(v orderv1.BatchReplacePhase) string {
	switch v {
	case orderv1.BatchReplacePhase_BATCH_REPLACE_PHASE_ADMITTED:
		return "admitted"
	case orderv1.BatchReplacePhase_BATCH_REPLACE_PHASE_WORKING:
		return "working"
	case orderv1.BatchReplacePhase_BATCH_REPLACE_PHASE_REJECTED:
		return "rejected"
	case orderv1.BatchReplacePhase_BATCH_REPLACE_PHASE_TERMINAL:
		return "terminal"
	default:
		return ""
	}
}

// BatchCreateFromProto decodes batch create response.
//
// Per-item results now carry an Accepted/Rejected outcome oneof instead of flat
// status/order_id/code fields.
func BatchCreateFromProto(msg *orderv1.BatchCreateOrdersResponse) (models.BatchCreateOrdersResult, error) {
	results := make([]models.BatchCreateResultItem, 0, len(msg.GetResults()))
	decodedAccepted := 0
	decodedRejected := 0
	for _, item := range msg.GetResults() {
		out := models.BatchCreateResultItem{
			ClientOrderID: item.GetClientOrderId(),
		}
		if accepted := item.GetAccepted(); accepted != nil {
			decodedAccepted++
			if err := requireID("BatchCreateOrders", "order_id", accepted.GetOrderId()); err != nil {
				return models.BatchCreateOrdersResult{}, err
			}
			out.Status = "accepted"
			out.OrderID = codecs.PublicID(accepted, "order_id")
			if value := accepted.GetResolvedBaseQtyScaled(); value != 0 {
				out.ResolvedBaseQtyScaled = strconv.FormatInt(value, 10)
				qty, err := qtyFromScaled(value, "BatchCreateResultItem.accepted.resolved_base_qty_scaled")
				if err != nil {
					return models.BatchCreateOrdersResult{}, err
				}
				out.ResolvedBaseQty = qty
			}
			out.SubmittedMaxQuoteDebitScaled = optionalScaledString(accepted.SubmittedMaxQuoteDebitScaled)
			out.SubmittedQuoteProceedsScaled = optionalScaledString(accepted.SubmittedQuoteProceedsScaled)
			out.AttachedRiskTriggerIDs = attachedRiskTriggerIDs(accepted)
		} else if rejected := item.GetRejected(); rejected != nil {
			decodedRejected++
			out.Status = "rejected"
			if err := rejected.GetError(); err != nil {
				out.Code = ordercode.Name(err.GetCode())
				out.RateLimit = RateLimitDetailFromProto(err.GetRateLimit())
				out.Violations = fieldViolationsFromProto(err)
				if err.ExistingOrderId != nil {
					out.ExistingOrderID = codecs.PublicID(err, "existing_order_id")
				}
			} else {
				out.Code = ordercode.Name(orderv1.ErrorCode_ERROR_CODE_UNSPECIFIED)
			}
		} else {
			return models.BatchCreateOrdersResult{}, &sdkerrors.ResponseContractError{Operation: "BatchCreateOrders",
				Msg: "batch create response item has neither accepted nor rejected outcome",
			}
		}
		results = append(results, out)
	}
	accepted := int(msg.GetAcceptedCount())
	rejected := int(msg.GetRejectedCount())
	if accepted != decodedAccepted || rejected != decodedRejected ||
		accepted+rejected != len(results) {
		return models.BatchCreateOrdersResult{}, &sdkerrors.ResponseContractError{Operation: "BatchCreateOrders",
			Msg: fmt.Sprintf(
				"batch create response counts do not match decoded outcomes: accepted=%d/%d rejected=%d/%d results=%d",
				accepted, decodedAccepted, rejected, decodedRejected, len(results),
			),
		}
	}
	return models.BatchCreateOrdersResult{
		Results:       results,
		AcceptedCount: accepted,
		RejectedCount: rejected,
		TsNs:          pairedTsNs(msg.GetTsNs(), msg.GetTs()),
	}, nil
}

// BatchCancelFromProto decodes batch cancel response.
func BatchCancelFromProto(msg *orderv1.BatchCancelOrdersResponse) (models.BatchCancelOrdersResult, error) {
	results := make([]models.BatchCancelResultItem, 0, len(msg.GetResults()))
	decodedAccepted := 0
	decodedRejected := 0
	for _, item := range msg.GetResults() {
		status := batchCancelItemStatusName(item.GetStatus())
		switch status {
		case "accepted":
			decodedAccepted++
		case "rejected":
			decodedRejected++
		default:
			return models.BatchCancelOrdersResult{}, &sdkerrors.ResponseContractError{Operation: "BatchCancelOrders",
				Msg: fmt.Sprintf("batch cancel response has unknown status: %d", item.GetStatus()),
			}
		}
		if status == "accepted" {
			if err := requireID("BatchCancelOrders", "accepted item order_id", item.GetOrderId()); err != nil {
				return models.BatchCancelOrdersResult{}, err
			}
		}
		results = append(results, models.BatchCancelResultItem{
			Status:        status,
			OrderID:       codecs.PublicID(item, "order_id"),
			ClientOrderID: item.GetClientOrderId(),
			Code:          ordercode.Refusal(item.GetError(), item.GetCode()),
			RateLimit:     RateLimitDetailFromProto(item.GetError().GetRateLimit()),
			Violations:    fieldViolationsFromProto(item.GetError()),
		})
	}
	accepted := int(msg.GetAcceptedCount())
	rejected := int(msg.GetRejectedCount())
	if accepted != decodedAccepted || rejected != decodedRejected ||
		accepted+rejected != len(results) {
		return models.BatchCancelOrdersResult{}, &sdkerrors.ResponseContractError{Operation: "BatchCancelOrders", Msg: fmt.Sprintf(
			"batch cancel response counts do not match decoded outcomes: accepted=%d/%d rejected=%d/%d results=%d",
			accepted, decodedAccepted, rejected, decodedRejected, len(results),
		)}
	}
	return models.BatchCancelOrdersResult{
		Results:       results,
		AcceptedCount: accepted,
		RejectedCount: rejected,
		TsNs:          pairedTsNs(msg.GetTsNs(), msg.GetTs()),
	}, nil
}

// CancelAllAfterFromProto decodes cancel-all-after response.
func CancelAllAfterFromProto(msg *orderv1.CancelAllAfterResponse) (models.CancelAllAfterResult, error) {
	status := cancelAllAfterStatusName(msg.GetStatus())
	if status == "" {
		return models.CancelAllAfterResult{}, &sdkerrors.ResponseContractError{Operation: "CancelAllAfter",
			Msg: fmt.Sprintf("invalid CancelAllAfter response: unknown status %d", msg.GetStatus()),
		}
	}
	return models.CancelAllAfterResult{
		Status:              status,
		EffectiveTimeoutSec: int(msg.GetEffectiveTimeoutSec()),
		ExpiresAtTsNs:       strconv.FormatUint(msg.GetExpiresAtTsNs(), 10),
		EffectiveScope:      deadManSwitchScopeFromProto(msg.GetEffectiveScope()),
		TsNs:                pairedTsNs(msg.GetTsNs(), msg.GetTs()),
	}, nil
}

func deadManSwitchScopeFromProto(msg *orderv1.DeadManSwitchScope) *models.DeadManSwitchScope {
	if msg == nil {
		return nil
	}
	return &models.DeadManSwitchScope{
		AccountID: codecs.PublicID(msg, "account_id"),
		SymbolID:  msg.GetSymbolId(),
		Side:      codecs.OrderSideName(msg.GetSide()),
	}
}

func cancelAllAfterStatusName(status orderv1.CancelAllAfterResponse_Status) string {
	switch status {
	case orderv1.CancelAllAfterResponse_ARMED:
		return "armed"
	case orderv1.CancelAllAfterResponse_DISABLED:
		return "disabled"
	default:
		return ""
	}
}

func batchCancelItemStatusName(status orderv1.BatchCancelResultItem_Status) string {
	switch status {
	case orderv1.BatchCancelResultItem_ACCEPTED:
		return "accepted"
	case orderv1.BatchCancelResultItem_REJECTED:
		return "rejected"
	default:
		return ""
	}
}
