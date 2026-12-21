package decode

import (
	"github.com/Fabric-Labs/polyester-sdk-go/codecs"
	sdkerrors "github.com/Fabric-Labs/polyester-sdk-go/errors"
	orderv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/orders/v1"
	"github.com/Fabric-Labs/polyester-sdk-go/internal/ordercode"
	"github.com/Fabric-Labs/polyester-sdk-go/models"
)

// CreateOrderListFromProto decodes an order list create receipt. A reply
// without the list ID returns a *errors.ResponseContractError.
func CreateOrderListFromProto(msg *orderv1.CreateOrderListResponse) (models.CreateOrderListResult, error) {
	if err := requireID("CreateOrderList", "order_list_id", msg.GetOrderListId()); err != nil {
		return models.CreateOrderListResult{}, err
	}
	return models.CreateOrderListResult{
		OrderListID:    codecs.PublicID(msg, "order_list_id"),
		ClientListID:   msg.GetClientListId(),
		SymbolID:       msg.GetSymbolId(),
		WorkingOrderID: codecs.PublicID(msg, "working_order_id"),
		AcceptedTsNs:   msg.GetAcceptedAtTsNs(),
	}, nil
}

// CancelOrderListFromProto decodes an order list cancel reply. A reply
// without the list ID returns a *errors.ResponseContractError.
func CancelOrderListFromProto(msg *orderv1.CancelOrderListResponse) (models.CancelOrderListResult, error) {
	if err := requireID("CancelOrderList", "order_list_id", msg.GetOrderListId()); err != nil {
		return models.CancelOrderListResult{}, err
	}
	return models.CancelOrderListResult{
		OrderListID:    codecs.PublicID(msg, "order_list_id"),
		Revision:       msg.GetRevision(),
		Phase:          codecs.OrderListPhaseName(msg.GetPhase()),
		Drained:        msg.GetDrained(),
		WorkingOrderID: codecs.PublicID(msg, "working_order_id"),
		SymbolID:       msg.GetSymbolId(),
		UpdatedTsNs:    msg.GetUpdatedAtTsNs(),
		ClientListID:   msg.GetClientListId(),
		DryRunResult:   DryRunResultFromProto(msg.GetDryRunResult()),
	}, nil
}

// GetOrderListFromProto decodes an order list read. A reply without its
// list, or a list without its ID, returns a *errors.ResponseContractError: a
// list that does not exist is refused by the API with its own error, never
// answered with an empty success.
func GetOrderListFromProto(msg *orderv1.GetOrderListResponse) (models.OrderList, error) {
	if msg.GetOrderList() == nil {
		return models.OrderList{}, &sdkerrors.ResponseContractError{Operation: "GetOrderList", Msg: "missing order_list"}
	}
	return orderListFromProto("GetOrderList", msg.GetOrderList())
}

// OrderListsPageFromProto decodes a page of order lists. A list without its
// ID returns a *errors.ResponseContractError.
func OrderListsPageFromProto(msg *orderv1.ListOrderListsResponse) (models.OrderListsPage, error) {
	out := make([]models.OrderList, 0, len(msg.GetOrderLists()))
	for _, list := range msg.GetOrderLists() {
		decoded, err := orderListFromProto("ListOrderLists", list)
		if err != nil {
			return models.OrderListsPage{}, err
		}
		out = append(out, decoded)
	}
	return models.OrderListsPage{OrderLists: out, NextPageToken: msg.GetNextPageToken()}, nil
}

// orderListFromProto decodes one order list. Its quantities name the list's
// pair, for ScaleOrderList to scale. A negative quantity returns a
// *errors.ResponseContractError.
func orderListFromProto(operation string, msg *orderv1.OrderList) (models.OrderList, error) {
	if err := requireID(operation, "order_list_id", msg.GetOrderListId()); err != nil {
		return models.OrderList{}, err
	}
	sid := msg.GetSymbolId()
	var err error
	qty := func(scaled int64, field string) models.QtyScaled {
		q, qErr := codecs.DecodeQtyScaled(scaled, -1, "", &sid, field)
		if qErr != nil && err == nil {
			err = qErr
		}
		return q
	}
	limit := func(msg *orderv1.OrderListLimit) models.OrderListLimit {
		return models.OrderListLimit{
			Side:     codecs.OrderSideName(msg.GetSide()),
			Qty:      qty(msg.GetBaseQtyScaled(), "OrderListLimit.base_qty_scaled"),
			Price:    codecs.DecodePriceTicks(msg.GetPriceTicks(), ""),
			PostOnly: msg.GetPostOnly(),
			FeeAsset: feeAssetName(msg.GetFeeAsset()),
		}
	}
	out := models.OrderList{
		OrderListID:             codecs.PublicID(msg, "order_list_id"),
		ClientListID:            msg.GetClientListId(),
		SymbolID:                sid,
		CreatedTsNs:             msg.GetCreatedAtTsNs(),
		UpdatedTsNs:             msg.GetUpdatedAtTsNs(),
		Revision:                msg.GetRevision(),
		Phase:                   codecs.OrderListPhaseName(msg.GetPhase()),
		Drained:                 msg.GetDrained(),
		Working:                 limit(msg.GetWorking()),
		WorkingOrderID:          codecs.PublicID(msg, "working_order_id"),
		PendingOrderID:          codecs.PublicID(msg, "pending_order_id"),
		TakeProfitTriggerID:     codecs.PublicID(msg, "take_profit_trigger_id"),
		StopLossTriggerID:       codecs.PublicID(msg, "stop_loss_trigger_id"),
		SelfTradePreventionMode: codecs.ProtoEnumName(msg.GetStpMode(), msg.GetStpMode().Number()),
		CanceledByCancelAll:     msg.GetCanceledByCancelAll(),
		FundingPolicy:           orderListFundingPolicyName(msg.GetFundingPolicy()),
	}
	switch pending := msg.GetPending().(type) {
	case *orderv1.OrderList_PendingOrder:
		order := limit(pending.PendingOrder)
		out.PendingOrder = &order
	case *orderv1.OrderList_PendingOco:
		oco := pending.PendingOco
		out.PendingOco = &models.OrderListOco{
			Side:       codecs.OrderSideName(oco.GetSide()),
			Qty:        qty(oco.GetBaseQtyScaled(), "OrderListOco.base_qty_scaled"),
			TakeProfit: riskLegFromTakeProfit(oco.GetTakeProfit(), nil),
			StopLoss:   riskLegFromStopLoss(oco.GetStopLoss(), nil),
		}
	}
	if msg.Failure != nil {
		out.Failure = ordercode.Name(msg.GetFailure())
	}
	if msg.FailureStage != nil {
		out.FailureStage = orderListFailureStageName(msg.GetFailureStage())
	}
	if err != nil {
		return models.OrderList{}, err
	}
	return out, nil
}

// orderListFundingPolicyName names when an order list's pending member
// locks its funds: "on_activation", "" for unspecified, and "unknown(N)" for
// a policy newer than this SDK.
func orderListFundingPolicyName(policy orderv1.OrderListFundingPolicy) string {
	switch policy {
	case orderv1.OrderListFundingPolicy_LIST_FUNDING_UNSPECIFIED:
		return ""
	case orderv1.OrderListFundingPolicy_ON_ACTIVATION:
		return "on_activation"
	default:
		return codecs.ProtoEnumName(policy, policy.Number())
	}
}

// orderListFailureStageName names the step of an order list that was
// refused: "working_refused", "activation_refused" or "pending_refused", ""
// for unspecified, and "unknown(N)" for a stage newer than this SDK.
func orderListFailureStageName(stage orderv1.OrderListFailureStage) string {
	switch stage {
	case orderv1.OrderListFailureStage_LIST_FAILURE_UNSPECIFIED:
		return ""
	case orderv1.OrderListFailureStage_LIST_WORKING_REFUSED:
		return "working_refused"
	case orderv1.OrderListFailureStage_LIST_ACTIVATION_REFUSED:
		return "activation_refused"
	case orderv1.OrderListFailureStage_LIST_PENDING_REFUSED:
		return "pending_refused"
	default:
		return codecs.ProtoEnumName(stage, stage.Number())
	}
}

// ScaleOrderList attaches the pair's base quantity scale to an order list's
// quantities: Working.Qty, and PendingOrder.Qty or PendingOco.Qty.
func ScaleOrderList(list models.OrderList, scales BaseQuantityScales) models.OrderList {
	list.Working.Qty = scaleQty(list.Working.Qty, scales)
	if list.PendingOrder != nil {
		pending := *list.PendingOrder
		pending.Qty = scaleQty(pending.Qty, scales)
		list.PendingOrder = &pending
	}
	if list.PendingOco != nil {
		pending := *list.PendingOco
		pending.Qty = scaleQty(pending.Qty, scales)
		list.PendingOco = &pending
	}
	return list
}

// ScaleOrderListsPage attaches the pair's base quantity scale to each
// listed order list's quantities.
func ScaleOrderListsPage(page models.OrderListsPage, scales BaseQuantityScales) models.OrderListsPage {
	for i := range page.OrderLists {
		page.OrderLists[i] = ScaleOrderList(page.OrderLists[i], scales)
	}
	return page
}
