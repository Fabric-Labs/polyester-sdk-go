package codecs

import (
	"crypto/rand"
	"encoding/hex"
	stderrors "errors"
	"strings"

	"github.com/Fabric-Labs/polyester-sdk-go/errors"
	orderv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/orders/v1"
	"github.com/Fabric-Labs/polyester-sdk-go/internal/localrefusal"
	"github.com/Fabric-Labs/polyester-sdk-go/internal/refusalfault"
	"github.com/Fabric-Labs/polyester-sdk-go/models"
)

// orderListSTPMessage is the refusal of an order list's STP mode the
// contract does not define, or of DECREMENT, which an order list does not
// allow.
const orderListSTPMessage = "self_trade_prevention_mode of an order list must be expire_taker, expire_maker or expire_both; decrement is not allowed on an order list"

// CreateOrderListToProto encodes an order list create on the resolved pair
// symbolID (named symbol in the catalogs) with its base quantity scale. It
// refuses before sending, with an *errors.ValidationError: a client list ID
// that breaks the contract's pattern (ERROR_CODE_CLIENT_LIST_ID_INVALID),
// neither or both of PendingOrder and PendingOco, an unknown side, fee asset
// or STP mode, a quantity or price that is not positive or finer than the
// pair takes, an OCO leg's mistake as an order's attached take-profit or
// stop-loss refuses it, and the STP mode decrement, which an order list does
// not allow (ERROR_CODE_STP_MODE_NOT_ALLOWED, where a mode the contract does
// not name is ERROR_CODE_INVALID_STP_MODE). A sub-account that
// decodes to 0 is refused after them.
func CreateOrderListToProto(symbolID uint32, symbol string, in models.CreateOrderListInput, subAccountID *string, quantityScale int) (*orderv1.CreateOrderListRequest, error) {
	sub, zero, err := writeSubaccount(subAccountID)
	if err != nil {
		return nil, err
	}
	req, err := encodeCreateOrderList(symbolID, symbol, in, quantityScale)
	if err := subaccountInPlace(err, zero); err != nil {
		return nil, err
	}
	req.SubaccountId = sub
	return req, nil
}

// encodeCreateOrderList is CreateOrderListToProto without the sub-account,
// refused for its first mistake in the order of the request's fields.
func encodeCreateOrderList(symbolID uint32, symbol string, in models.CreateOrderListInput, quantityScale int) (*orderv1.CreateOrderListRequest, error) {
	// Field 2, symbol_id.
	if symbolID == 0 {
		return nil, schemaError("orders.create_order_list requires a resolved non-zero symbol_id", "symbol_id", "uint32.gt")
	}
	req := &orderv1.CreateOrderListRequest{SymbolId: symbolID}
	// Field 3, client_list_id: the idempotency key, generated when absent and
	// otherwise sent unchanged.
	if in.ClientListID != nil {
		id, err := ValidateClientListID(*in.ClientListID)
		if err != nil {
			return nil, ClientListIDRefusal(err, req, "client_list_id", *in.ClientListID)
		}
		req.ClientListId = id
	} else {
		req.ClientListId = newClientListID()
	}
	// Field 4, working.
	working, err := orderListLimitToProto(in.Working, "working", symbol, symbolID, quantityScale)
	if err != nil {
		return nil, err
	}
	req.Working = working
	// The pending oneof (fields 5 and 7).
	switch {
	case in.PendingOrder != nil && in.PendingOco != nil:
		// Both can't be put on the wire: pending is a oneof.
		return nil, &errors.ValidationError{Msg: "orders.create_order_list takes exactly one of pending_order or pending_oco, not both"}
	case in.PendingOrder != nil:
		pending, err := orderListLimitToProto(*in.PendingOrder, "pending_order", symbol, symbolID, quantityScale)
		if err != nil {
			return nil, err
		}
		req.Pending = &orderv1.CreateOrderListRequest_PendingOrder{PendingOrder: pending}
	case in.PendingOco != nil:
		pending, err := orderListOcoToProto(*in.PendingOco, symbol, symbolID, quantityScale)
		if err != nil {
			return nil, err
		}
		req.Pending = &orderv1.CreateOrderListRequest_PendingOco{PendingOco: pending}
	default:
		return nil, schemaError("orders.create_order_list requires exactly one of pending_order or pending_oco", "pending", "required")
	}
	// Field 6, stp_mode.
	if in.SelfTradePreventionMode != nil {
		mode, ok := selfTradePreventionModeToProto[strings.ToLower(*in.SelfTradePreventionMode)]
		if !ok {
			return nil, refusal(orderv1.ErrorCode_ERROR_CODE_INVALID_STP_MODE, orderListSTPMessage)
		}
		if mode == orderv1.SelfTradePreventionMode_DECREMENT {
			// A mode the contract names but an order list does not allow, as
			// the API answers it, apart from one it does not name above.
			return nil, refusal(orderv1.ErrorCode_ERROR_CODE_STP_MODE_NOT_ALLOWED, orderListSTPMessage)
		}
		req.StpMode = mode
	}
	return req, nil
}

// orderListLimitToProto encodes the limit member at field ("working" or
// "pending_order").
func orderListLimitToProto(in models.OrderListLimitInput, field, symbol string, symbolID uint32, quantityScale int) (*orderv1.OrderListLimit, error) {
	side, err := orderListSide(in.Side, field)
	if err != nil {
		return nil, err
	}
	qty, err := orderListQty(in.Qty, field, symbol, symbolID, quantityScale)
	if err != nil {
		return nil, err
	}
	if err := negativeAmount(in.Price, field+".price"); err != nil {
		return nil, positiveField(err, field+".price_ticks")
	}
	price, err := positivePriceTicks(in.Price, field+".price", symbol)
	if err != nil {
		return nil, positiveField(tooPreciseAt(err, field+".price_ticks"), field+".price_ticks")
	}
	out := &orderv1.OrderListLimit{Side: side, BaseQtyScaled: qty, PriceTicks: price, PostOnly: in.PostOnly}
	if in.FeeAsset != nil {
		feeAsset, ok := feeAssetToProto[strings.ToLower(*in.FeeAsset)]
		if !ok {
			return nil, &errors.ValidationError{Msg: field + ".fee_asset must be quote or base"}
		}
		out.FeeAsset = feeAsset
	}
	return out, nil
}

// orderListOcoToProto encodes the pending OCO. Its legs are the attached
// take-profit and stop-loss an order's attached risk takes, encoded and
// refused alike.
func orderListOcoToProto(in models.OrderListOcoInput, symbol string, symbolID uint32, quantityScale int) (*orderv1.OrderListOco, error) {
	const field = "pending_oco"
	side, err := orderListSide(in.Side, field)
	if err != nil {
		return nil, err
	}
	qty, err := orderListQty(in.Qty, field, symbol, symbolID, quantityScale)
	if err != nil {
		return nil, err
	}
	ticks, source, child, err := riskLegToProto(in.TakeProfit, field+".take_profit", symbol, true, nil)
	if err != nil {
		return nil, err
	}
	takeProfit := &orderv1.TakeProfitPolicy{TriggerPriceTicks: ticks, Child: child, TriggerPriceSource: source}
	if ticks, source, child, err = riskLegToProto(in.StopLoss, field+".stop_loss", symbol, true, nil); err != nil {
		return nil, err
	}
	stopLoss := &orderv1.StopLossPolicy{TriggerPriceTicks: ticks, Child: child, TriggerPriceSource: source}
	return &orderv1.OrderListOco{Side: side, BaseQtyScaled: qty, TakeProfit: takeProfit, StopLoss: stopLoss}, nil
}

// orderListSide reads a member's side label, refused with INVALID_SIDE as
// an OCO's is.
func orderListSide(label, field string) (orderv1.Side, error) {
	side, ok := orderSideToProto[strings.ToLower(label)]
	if !ok {
		return side, refusal(orderv1.ErrorCode_ERROR_CODE_INVALID_SIDE, field+".side must be buy or sell")
	}
	return side, nil
}

// orderListQty resolves a member's base quantity at the pair's scale. A
// quantity finer than the scale is refused with ERROR_CODE_QTY_STEP_SIZE,
// and one that is not positive with the contract's int64.gt rule.
func orderListQty(in models.QtyInput, field, symbol string, symbolID uint32, quantityScale int) (int64, error) {
	if err := negativeAmount(in, field+".qty"); err != nil {
		return 0, positiveField(err, field+".base_qty_scaled")
	}
	qty, err := orderQtyScaled(in, quantityScale, field+".qty", symbol, &symbolID)
	if err == nil && qty <= 0 {
		err = refusalfault.New(field+".qty must be positive", refusalfault.ErrNotPositive)
	}
	if err != nil {
		return 0, positiveField(tooPreciseAt(err, field+".base_qty_scaled"), field+".base_qty_scaled")
	}
	return qty, nil
}

// positiveField gives the refusal of a value that is not positive
// (refusalfault.ErrNotPositive) the API's schema refusal of the contract's
// int64.gt rule at path. Any other error is returned as it is.
func positiveField(err error, path string) error {
	if !stderrors.Is(err, refusalfault.ErrNotPositive) {
		return err
	}
	return localrefusal.Schema(err, path, "int64.gt")
}

// newClientListID generates an order list's idempotency key when the caller
// gives none.
func newClientListID() string {
	var b [6]byte
	_, _ = rand.Read(b[:])
	return "ol-" + hex.EncodeToString(b[:])
}

// orderListPhaseToProto maps an order list phase label to the contract's
// value.
var orderListPhaseToProto = map[string]orderv1.OrderListPhase{
	"waiting_working":    orderv1.OrderListPhase_WAITING_WORKING,
	"waiting_settlement": orderv1.OrderListPhase_WAITING_SETTLEMENT,
	"pending_submitted":  orderv1.OrderListPhase_PENDING_SUBMITTED,
	"failed":             orderv1.OrderListPhase_LIST_FAILED,
	"canceled":           orderv1.OrderListPhase_LIST_CANCELED,
	"ended":              orderv1.OrderListPhase_LIST_ENDED,
}

// OrderListPhaseFilter reads an order list phase filter label:
// "waiting_working", "waiting_settlement", "pending_submitted", "failed",
// "canceled" or "ended", and "" for every phase. Another label is refused
// with an *errors.ValidationError.
func OrderListPhaseFilter(label string) (orderv1.OrderListPhase, error) {
	if label == "" {
		return orderv1.OrderListPhase_LIST_PHASE_UNSPECIFIED, nil
	}
	phase, ok := orderListPhaseToProto[label]
	if !ok {
		return phase, &errors.ValidationError{Msg: "phase must be waiting_working, waiting_settlement, pending_submitted, failed, canceled or ended, or empty for every phase"}
	}
	return phase, nil
}

// OrderListPhaseName names an order list phase with the label
// OrderListPhaseFilter reads: "" for unspecified, and "unknown(N)" for a
// phase newer than this SDK.
func OrderListPhaseName(phase orderv1.OrderListPhase) string {
	if phase == orderv1.OrderListPhase_LIST_PHASE_UNSPECIFIED {
		return ""
	}
	for label, value := range orderListPhaseToProto {
		if value == phase {
			return label
		}
	}
	return "unknown(" + itoa(int(phase)) + ")"
}
