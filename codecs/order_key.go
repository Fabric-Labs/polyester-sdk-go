package codecs

import (
	"github.com/Fabric-Labs/polyester-sdk-go/errors"
	orderv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/orders/v1"
	"github.com/Fabric-Labs/polyester-sdk-go/internal/localrefusal"
	"github.com/Fabric-Labs/polyester-sdk-go/models"
)

// orderKeyRules names what the API answers for an order key it refuses with
// its request schema: the field path and rule ID of a key left out, and of an
// order ID of 0. An empty rule ID leaves that refusal uncoded: the API answers
// it with no orders ErrorCode.
type orderKeyRules struct {
	missingPath, missingRule string
	zeroPath, zeroRule       string
}

// The order key rules of each request, as protovalidate names them. GetOrder
// is answered by the orders read service, whose refusals carry no code. A
// cancel's message-level rule is evaluated before its fields, so the API
// lists it first for an order ID of 0 too.
var (
	getOrderKeyRules    = orderKeyRules{}
	cancelOrderKeyRules = orderKeyRules{missingRule: "cancel_order.key_required", zeroRule: "cancel_order.key_required"}
	modifyOrderKeyRules = orderKeyRules{missingPath: "key", missingRule: "required", zeroPath: "order_id", zeroRule: "fixed64.gt"}
)

// batchCancelItemKeyRules are the order key rules of a batch cancel item
// whose request path is item (empty for the item alone). Its order ID is
// ignored when 0, so the item's own key rule refuses it.
func batchCancelItemKeyRules(item string) orderKeyRules {
	return orderKeyRules{missingPath: item, missingRule: "batch_cancel_item.key_required", zeroPath: item, zeroRule: "batch_cancel_item.key_required"}
}

// batchReplaceItemKeyRules are the order key rules of a batch replace item
// whose request path is item (empty for the item alone).
func batchReplaceItemKeyRules(item string) orderKeyRules {
	return orderKeyRules{missingPath: itemPath(item, "key"), missingRule: "required", zeroPath: itemPath(item, "order_id"), zeroRule: "fixed64.gt"}
}

// orderKeyRefusal is the refusal msg of an order key left out, with the API's
// code and field when rules name them.
func orderKeyRefusal(msg string, rules orderKeyRules) error {
	err := &errors.ValidationError{Msg: msg}
	if rules.missingRule == "" {
		return err
	}
	return schemaRefusal(err, rules.missingPath, rules.missingRule)
}

func requireOrderKey(key models.OrderKey, op string, rules orderKeyRules) error {
	if !key.IsSet() {
		return orderKeyRefusal(op+" requires an OrderKey (OrderKeyByID or OrderKeyByClientID)", rules)
	}
	return nil
}

// orderKeyID decodes an order key's order ID as IDToInt does. One that
// decodes to 0 is refused as rules name it; one that is no public ID (not
// base58, out of range or not canonical) with ERROR_CODE_INVALID_ORDER_ID.
func orderKeyID(value string, rules orderKeyRules) (uint64, error) {
	id, err := IDToInt(value, "order_id")
	switch {
	case err == nil:
		return id, nil
	case localrefusal.IsZeroID(err, "order_id"):
		if rules.zeroRule == "" {
			return 0, err
		}
		return 0, schemaRefusal(err, rules.zeroPath, rules.zeroRule)
	}
	return 0, coded(err, orderv1.ErrorCode_ERROR_CODE_INVALID_ORDER_ID)
}

// orderKeyIDs encodes key, a set order key, as its order ID or its client
// order ID: exactly one of them is non-zero. clientOrderIDPath is the
// request path of the client order ID.
func orderKeyIDs(key models.OrderKey, rules orderKeyRules, clientOrderIDPath string) (uint64, string, error) {
	if orderID, ok := key.OrderID(); ok {
		id, err := orderKeyID(orderID, rules)
		return id, "", err
	}
	clientOrderID, _ := key.ClientOrderID()
	validated, err := requiredClientOrderID(clientOrderID, "client_order_id", clientOrderIDPath)
	return 0, validated, err
}

// ApplyOrderKeyToGet sets GetOrderRequest.Key from a typed OrderKey.
func ApplyOrderKeyToGet(req *orderv1.GetOrderRequest, key models.OrderKey) error {
	if err := requireOrderKey(key, "get", getOrderKeyRules); err != nil {
		return err
	}
	id, clientOrderID, err := orderKeyIDs(key, getOrderKeyRules, "client_order_id")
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
	id, clientOrderID, err := orderKeyIDs(key, cancelOrderKeyRules, "client_order_id")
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
	id, clientOrderID, err := orderKeyIDs(key, modifyOrderKeyRules, "client_order_id")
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
