package decode

import (
	"fmt"
	"strconv"

	"github.com/Fabric-Labs/polyester-sdk-go/codecs"
	orderv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/orders/v1"
	privatewsv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/privatews/v1"
	"github.com/Fabric-Labs/polyester-sdk-go/models"
)

// OrdersFromProto decodes orders with the same decoder as the order reads.
// An order with a negative quantity returns a *errors.ResponseContractError.
func OrdersFromProto(msgs []*orderv1.Order) ([]models.Order, error) {
	out := make([]models.Order, 0, len(msgs))
	for _, msg := range msgs {
		order, err := OrderFromProto(msg)
		if err != nil {
			return nil, err
		}
		out = append(out, order)
	}
	return out, nil
}

// OrderStreamOrdersFromProto decodes the orders of a private order stream
// snapshot or unit as OrdersFromProto does. An order without its order ID,
// or with a lineage without its ID, returns a *errors.ResponseContractError
// naming operation, as the order reads refuse it: the stream neither keeps
// nor delivers any order of such a frame.
func OrderStreamOrdersFromProto(operation string, msgs []*orderv1.Order) ([]models.Order, error) {
	if err := requireOrderIDs(operation, msgs...); err != nil {
		return nil, err
	}
	return OrdersFromProto(msgs)
}

// OrderUnitRemovedIDsFromProto returns the public IDs of the orders a private
// order stream unit removes, in order. A removed order ID of 0, which names
// no order, returns a *errors.ResponseContractError.
func OrderUnitRemovedIDsFromProto(unit *privatewsv1.Unit) ([]string, error) {
	out := make([]string, 0, len(unit.GetRemovedOrderIds()))
	for _, id := range unit.GetRemovedOrderIds() {
		if err := requireID("Unit", "removed_order_ids", id); err != nil {
			return nil, err
		}
		out = append(out, codecs.FormatFieldID(unit, "removed_order_ids", id))
	}
	return out, nil
}

// UnavailableOrderIDsFromProto returns the public IDs of the orders an
// Unavailable of the private order stream names, in order. An order ID of 0
// returns a *errors.ResponseContractError.
func UnavailableOrderIDsFromProto(msg *privatewsv1.Unavailable) ([]string, error) {
	for _, id := range msg.GetOrderIds() {
		if err := requireID("Unavailable", "order_ids", id); err != nil {
			return nil, err
		}
	}
	return codecs.PublicIDs(msg, "order_ids"), nil
}

// OrderUnitEventsFromProto decodes a private order stream unit's events, in
// order. orders are the unit's changed orders; a fill takes its quantity's
// symbol from its order there. Events of a kind this SDK does not know are
// skipped. An order event without its order ID, or a fill with a negative
// quantity, returns a *errors.ResponseContractError.
func OrderUnitEventsFromProto(events []*privatewsv1.UnitEvent, orders []*orderv1.Order) ([]models.OrderUnitEvent, error) {
	out := make([]models.OrderUnitEvent, 0, len(events))
	for _, event := range events {
		switch kind := event.GetKind().(type) {
		case *privatewsv1.UnitEvent_Order:
			order, err := orderEventFromProto(kind.Order, orders)
			if err != nil {
				return nil, err
			}
			out = append(out, models.OrderUnitEvent{Order: order})
		case *privatewsv1.UnitEvent_Outcome:
			out = append(out, models.OrderUnitEvent{Outcome: commandOutcomeFromProto(kind.Outcome)})
		}
	}
	return out, nil
}

func orderEventFromProto(msg *privatewsv1.OrderEvent, orders []*orderv1.Order) (*models.OrderEvent, error) {
	if err := requireID("OrderEvent", "order_id", msg.GetOrderId()); err != nil {
		return nil, err
	}
	event := &models.OrderEvent{
		OrderID: codecs.PublicID(msg, "order_id"),
		Version: msg.GetVersion(),
		Kind:    orderEventKind(msg.GetKind()),
	}
	event.RejectReason = orderRejectReasonLabel(msg.GetRejectReason())
	event.CancelReason = OrderCancelReasonLabel(msg.GetCancelReason())
	if id := msg.GetReplacementOrderId(); id != 0 {
		event.ReplacementOrderID = codecs.PublicID(msg, "replacement_order_id")
	}
	var symbolID *uint32
	for _, order := range orders {
		if order.GetOrderId() == msg.GetOrderId() {
			id := order.GetSymbolId()
			symbolID = &id
			break
		}
	}
	event.Side = codecs.OrderSideName(msg.GetSide())
	cumulative, err := codecs.DecodeQtyScaled(msg.GetCumulativeQtyScaled(), -1, "", symbolID, "OrderEvent.cumulative_qty_scaled")
	if err != nil {
		return nil, err
	}
	event.CumulativeQty = cumulative
	if fill := msg.GetFill(); fill != nil {
		qty, err := codecs.DecodeQtyScaled(fill.GetQtyScaled(), -1, "", symbolID, "OrderEvent.fill.qty_scaled")
		if err != nil {
			return nil, err
		}
		event.Fill = &models.OrderFill{
			MatchID: strconv.FormatUint(fill.GetMatchId(), 10),
			Ordinal: fill.GetOrdinal(),
			Role:    FillRoleName(fill.GetRole()),
			Qty:     qty,
			Price:   codecs.DecodePriceTicks(fill.GetPriceTicks(), ""),
		}
	}
	return event, nil
}

func commandOutcomeFromProto(msg *privatewsv1.CommandOutcome) *models.OrderCommandOutcome {
	outcome := &models.OrderCommandOutcome{
		Kind:          commandOutcomeKind(msg.GetKind()),
		ClientOrderID: msg.GetClientOrderId(),
	}
	if id := msg.GetOrderId(); id != 0 {
		outcome.OrderID = codecs.PublicID(msg, "order_id")
	}
	if id := msg.GetNewOrderId(); id != 0 {
		outcome.NewOrderID = codecs.PublicID(msg, "new_order_id")
	}
	outcome.Reason = orderRejectReasonLabel(msg.GetReason())
	return outcome
}

func orderEventKind(kind privatewsv1.OrderEvent_Kind) models.OrderEventKind {
	switch kind {
	case privatewsv1.OrderEvent_ACCEPTED:
		return models.OrderEventAccepted
	case privatewsv1.OrderEvent_FILLED:
		return models.OrderEventFilled
	case privatewsv1.OrderEvent_CANCELED:
		return models.OrderEventCanceled
	case privatewsv1.OrderEvent_REJECTED:
		return models.OrderEventRejected
	case privatewsv1.OrderEvent_REPLACED:
		return models.OrderEventReplaced
	case privatewsv1.OrderEvent_ATTACHED_RISK:
		return models.OrderEventAttachedRisk
	default:
		return models.OrderEventKind(fmt.Sprintf("unknown(%d)", kind))
	}
}

func commandOutcomeKind(kind privatewsv1.CommandOutcome_Kind) models.OrderCommandOutcomeKind {
	switch kind {
	case privatewsv1.CommandOutcome_AMEND_REJECTED:
		return models.OrderOutcomeAmendRejected
	case privatewsv1.CommandOutcome_CANCEL_REJECTED:
		return models.OrderOutcomeCancelRejected
	case privatewsv1.CommandOutcome_REPLACE_REJECTED:
		return models.OrderOutcomeReplaceRejected
	case privatewsv1.CommandOutcome_REJECTED:
		return models.OrderOutcomeRejected
	case privatewsv1.CommandOutcome_CANCEL_ALL_DONE:
		return models.OrderOutcomeCancelAllDone
	default:
		return models.OrderCommandOutcomeKind(fmt.Sprintf("unknown(%d)", kind))
	}
}

// FillRoleName is a fill's liquidity role, as UserTrade.Liquidity and
// OrderFill.Role name it: "maker", "taker", "auction" for a fill of a call
// auction's uncross, "" when unset, and "unknown(n)" for a value this SDK
// does not know.
func FillRoleName(role orderv1.Fill_Role) string {
	switch role {
	case orderv1.Fill_MAKER:
		return "maker"
	case orderv1.Fill_TAKER:
		return "taker"
	case orderv1.Fill_AUCTION:
		return "auction"
	case orderv1.Fill_ROLE_UNSPECIFIED:
		return ""
	default:
		return fmt.Sprintf("unknown(%d)", role)
	}
}
