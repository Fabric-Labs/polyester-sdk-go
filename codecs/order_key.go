package codecs

import (
	stderrors "errors"

	"github.com/Fabric-Labs/polyester-sdk-go/errors"
	orderv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/orders/v1"
	"github.com/Fabric-Labs/polyester-sdk-go/internal/localrefusal"
	"github.com/Fabric-Labs/polyester-sdk-go/internal/refusalfault"
	"github.com/Fabric-Labs/polyester-sdk-go/models"
	"google.golang.org/protobuf/proto"
)

// orderKeyRules names what the API answers for an order key left out: the
// field path and rule ID of its schema's refusal, in req, the request (or the
// batch item) the key belongs to, whose rule names the violation. An empty
// rule ID leaves the refusal uncoded: the API answers it with no orders
// ErrorCode. clientOrderID names the violation of a refused client order ID,
// and orderID the path of an order ID of 0, which the contract's fixed64.gt
// refuses (empty where the request names no violation for it). With
// zeroIDAsMissing the order ID is no oneof field, which the contract ignores
// at 0: an order ID of 0 is no key, refused as one left out.
type orderKeyRules struct {
	req                      proto.Message
	missingPath, missingRule string
	clientOrderID            clientIDViolation
	orderID                  string
	zeroIDAsMissing          bool
}

// The order key rules of each request, as protovalidate names them. GetOrder
// is answered by the orders read service, whose refusals carry no code.
var (
	getOrderKeyRules = orderKeyRules{clientOrderID: schemaViolation("client_order_id")}
	// A cancel's key rule reads an empty client order ID as none: it
	// refuses an empty one, and the SDK a blank one as it, before the
	// field's own rules.
	cancelOrderKeyRules = orderKeyRules{req: &orderv1.CancelOrderRequest{}, missingRule: "cancel_order.key_required",
		clientOrderID: blankAsMissing("", "cancel_order.key_required", schemaViolation("client_order_id")), orderID: "order_id"}
	modifyOrderKeyRules = orderKeyRules{req: &orderv1.ModifyOrderRequest{}, missingPath: "key", missingRule: "required",
		clientOrderID: schemaViolation("client_order_id"), orderID: "order_id"}
)

// batchCancelItemKeyRules are the order key rules of a batch cancel item
// whose request path is item (empty for the item alone). Its client order ID
// and its order ID are ignored when empty or 0, so the item's own key rule
// refuses a blank client order ID and an order ID of 0.
func batchCancelItemKeyRules(item string) orderKeyRules {
	const keyRule = "batch_cancel_item.key_required"
	req := batchItemContract(item, &orderv1.BatchCancelItem{}, &orderv1.BatchCancelOrdersRequest{})
	return orderKeyRules{req: req, missingPath: item, missingRule: keyRule,
		clientOrderID: blankAsMissing(item, keyRule, schemaViolationIn(req, itemPath(item, "client_order_id"))), zeroIDAsMissing: true}
}

// batchItemContract is the message whose contract rules name the violations
// of a batch item at request path item: the item's own message alone (an
// empty item), the batch request's otherwise. A batch item's client order ID
// rules differ between batch requests.
func batchItemContract(item string, alone, batch proto.Message) proto.Message {
	if item == "" {
		return alone
	}
	return batch
}

// blankAsMissing names a blank client order ID's violation as the key rule
// at path with rule ID keyRule, which reads it as no key, and any other
// refused client order ID's as field does.
func blankAsMissing(path, keyRule string, field clientIDViolation) clientIDViolation {
	return func(trimmed string) (proto.Message, string, string) {
		if trimmed == "" {
			return nil, path, keyRule
		}
		return field(trimmed)
	}
}

// batchReplaceItemKeyRules are the order key rules of a batch replace item
// whose request path is item (empty for the item alone).
func batchReplaceItemKeyRules(item string) orderKeyRules {
	req := batchItemContract(item, &orderv1.BatchReplaceOrderItem{}, &orderv1.BatchReplaceOrdersRequest{})
	return orderKeyRules{req: req, missingPath: itemPath(item, "key"), missingRule: "required",
		clientOrderID: schemaViolationIn(req, itemPath(item, "client_order_id")), orderID: itemPath(item, "order_id")}
}

// orderKeyRefusal is the refusal msg of an order key left out, with the API's
// code and field when rules name them.
func orderKeyRefusal(msg string, rules orderKeyRules) error {
	err := &errors.ValidationError{Msg: msg}
	if rules.missingRule == "" {
		return err
	}
	return localrefusal.Contract(orderv1.ErrorCode_ERROR_CODE_VALIDATION_ERROR, msg, rules.req, rules.missingPath, rules.missingRule)
}

func requireOrderKey(key models.OrderKey, op string, rules orderKeyRules) error {
	if !key.IsSet() {
		return orderKeyRefusal(op+" requires an OrderKey (OrderKeyByID or OrderKeyByClientID)", rules)
	}
	return nil
}

// orderKeyID decodes an order key's order ID as ParseFieldID does. One that
// is no valid order identifier (it decodes to 0, is not an "ord_" public ID,
// is out of range or is not canonical) is refused with the contract's
// ERROR_CODE_INVALID_ORDER_ID. One that decodes to 0 also names the
// violation the API's request validation reports for it where rules name its
// path: the contract's fixed64.gt at order_id. Where the contract ignores an
// order ID of 0 (rules.zeroIDAsMissing) it is no key: the key rule's
// ERROR_CODE_VALIDATION_ERROR, with the SDK's message.
func orderKeyID(value string, rules orderKeyRules) (uint64, error) {
	id, err := ParseFieldID((*orderv1.CancelOrderRequest)(nil), "order_id", value, "order_id")
	if err == nil {
		return id, nil
	}
	const code = orderv1.ErrorCode_ERROR_CODE_INVALID_ORDER_ID
	var validation *errors.ValidationError
	if stderrors.Is(err, refusalfault.ErrZeroID) && stderrors.As(err, &validation) {
		switch {
		case rules.zeroIDAsMissing:
			return 0, orderKeyRefusal(validation.Msg, rules)
		case rules.orderID != "":
			return 0, localrefusal.Contract(code, validation.Msg, rules.req, rules.orderID, "fixed64.gt")
		}
	}
	return 0, coded(err, code)
}

// orderKeyIDs encodes key, a set order key, as its order ID or its client
// order ID: exactly one of them is non-zero.
func orderKeyIDs(key models.OrderKey, rules orderKeyRules) (uint64, string, error) {
	if orderID, ok := key.OrderID(); ok {
		id, err := orderKeyID(orderID, rules)
		return id, "", err
	}
	clientOrderID, _ := key.ClientOrderID()
	validated, err := requiredClientOrderID(clientOrderID, "client_order_id", rules.clientOrderID)
	return 0, validated, err
}

// ApplyOrderKeyToGet sets GetOrderRequest.Key from a typed OrderKey.
func ApplyOrderKeyToGet(req *orderv1.GetOrderRequest, key models.OrderKey) error {
	if err := requireOrderKey(key, "get", getOrderKeyRules); err != nil {
		return err
	}
	id, clientOrderID, err := orderKeyIDs(key, getOrderKeyRules)
	if err != nil {
		return err
	}
	if id != 0 {
		req.Key = &orderv1.GetOrderRequest_OrderId{OrderId: id}
		return nil
	}
	req.Key = &orderv1.GetOrderRequest_ClientOrderId{ClientOrderId: clientOrderID}
	return nil
}

// ApplyOrderKeyToCancel sets CancelOrderRequest.Key from a typed OrderKey.
func ApplyOrderKeyToCancel(req *orderv1.CancelOrderRequest, key models.OrderKey) error {
	if err := requireOrderKey(key, "cancel", cancelOrderKeyRules); err != nil {
		return err
	}
	id, clientOrderID, err := orderKeyIDs(key, cancelOrderKeyRules)
	if err != nil {
		return err
	}
	if id != 0 {
		req.Key = &orderv1.CancelOrderRequest_OrderId{OrderId: id}
		return nil
	}
	req.Key = &orderv1.CancelOrderRequest_ClientOrderId{ClientOrderId: clientOrderID}
	return nil
}

// ApplyOrderKeyToModify sets ModifyOrderRequest.Key from a typed OrderKey.
func ApplyOrderKeyToModify(req *orderv1.ModifyOrderRequest, key models.OrderKey) error {
	if err := requireOrderKey(key, "modify", modifyOrderKeyRules); err != nil {
		return err
	}
	id, clientOrderID, err := orderKeyIDs(key, modifyOrderKeyRules)
	if err != nil {
		return err
	}
	if id != 0 {
		req.Key = &orderv1.ModifyOrderRequest_OrderId{OrderId: id}
		return nil
	}
	req.Key = &orderv1.ModifyOrderRequest_ClientOrderId{ClientOrderId: clientOrderID}
	return nil
}
