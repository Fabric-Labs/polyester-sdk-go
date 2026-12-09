package codecs

import (
	"fmt"

	validate "buf.build/gen/go/bufbuild/protovalidate/protocolbuffers/go/buf/validate"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"

	"github.com/Fabric-Labs/polyester-sdk-go/errors"
	orderv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/orders/v1"
	"github.com/Fabric-Labs/polyester-sdk-go/models"
)

// Item limits of each batch operation, read from the public contract's
// validation rule on the request's items field: 20 for BatchCreate, 50 for
// BatchCancel and BatchReplace. A larger batch is refused before sending.
var (
	MaxBatchCreateItems  = contractMaxItems(&orderv1.BatchCreateOrdersRequest{})
	MaxBatchCancelItems  = contractMaxItems(&orderv1.BatchCancelOrdersRequest{})
	MaxBatchReplaceItems = contractMaxItems(&orderv1.BatchReplaceOrdersRequest{})
)

func contractMaxItems(request proto.Message) int {
	return contractMaxRepeated(request, "items")
}

// contractMaxRepeated reads the contract's max_items rule of a repeated
// request field.
func contractMaxRepeated(request proto.Message, name protoreflect.Name) int {
	field := request.ProtoReflect().Descriptor().Fields().ByName(name)
	rules, _ := proto.GetExtension(field.Options(), validate.E_Field).(*validate.FieldRules)
	return int(rules.GetRepeated().GetMaxItems())
}

// batchTooLarge refuses a batch of more than maxItems items with
// ERROR_CODE_BATCH_TOO_LARGE, before any other refusal of the batch.
func batchTooLarge(operation string, lenItems, maxItems int) error {
	if lenItems > maxItems {
		return refusal(orderv1.ErrorCode_ERROR_CODE_BATCH_TOO_LARGE, fmt.Sprintf("%s accepts at most %d items", operation, maxItems))
	}
	return nil
}

// emptyBatch refuses a batch of no items, as the API does, with
// ERROR_CODE_VALIDATION_ERROR naming the request's repeated field with the
// rule ID rule.
func emptyBatch(operation, field, rule string, lenItems int) error {
	if lenItems == 0 {
		return schemaError(operation+" requires at least one item", field, rule)
	}
	return nil
}

// OrderScales holds the catalog scales of one batch item's destination pair.
type OrderScales struct {
	Base  int
	Quote int
}

// BatchCreateOrdersToProto encodes a batch create request. The server admits
// or rejects each item on its own; a batch is never all-or-nothing.
//
// A batch with several mistakes is refused for the first the API meets: too
// many items, then its request ID ("format") and an empty batch
// ("min_items"), which the API checks before the items, then the items in
// order.
func BatchCreateOrdersToProto(items []models.CreateOrderRequest, subAccountID *string, requestID *string, quantityScale, quoteQuantityScale int, itemScales ...OrderScales) (*orderv1.BatchCreateOrdersRequest, error) {
	if err := batchTooLarge("batch_create", len(items), MaxBatchCreateItems); err != nil {
		return nil, err
	}
	resolvedRequestID, err := coalesceRequestID(requestID, "batch-create")
	if err != nil {
		return nil, schemaRefusal(err, "request_id", "format")
	}
	if err := emptyBatch("batch_create", "items", "min_items", len(items)); err != nil {
		return nil, err
	}
	proto := &orderv1.BatchCreateOrdersRequest{
		RequestId: resolvedRequestID,
	}
	if subAccountID != nil {
		sub, err := ParseAccountID(*subAccountID, "sub_account_id")
		if err != nil {
			return nil, err
		}
		proto.SubaccountId = &sub
	}
	if len(itemScales) != 0 && len(itemScales) != len(items) {
		return nil, &errors.ValidationError{Msg: "batch_create requires scales for every item"}
	}
	seenClientOrderIDs := make(map[string]struct{}, len(items))
	for i, item := range items {
		if item.SubAccountID != nil {
			return nil, &errors.ValidationError{Msg: "batch_create item sub_account_id is unsupported; use the batch-level subAccountID"}
		}
		if len(itemScales) != 0 {
			quantityScale, quoteQuantityScale = itemScales[i].Base, itemScales[i].Quote
		}
		encoded, err := OrderIntentToProto(item, quantityScale, quoteQuantityScale)
		if err != nil {
			// A refusal of the whole request names the item's field under
			// its index, as the contract's FieldViolation.field_path does.
			return nil, inBatchCreateItem(err, i)
		}
		if encoded.ClientOrderId != "" {
			if _, duplicate := seenClientOrderIDs[encoded.ClientOrderId]; duplicate {
				return nil, &errors.ValidationError{
					Msg: fmt.Sprintf("batch_create contains duplicate client_order_id %q", encoded.ClientOrderId),
				}
			}
			seenClientOrderIDs[encoded.ClientOrderId] = struct{}{}
		}
		proto.Items = append(proto.Items, encoded)
	}
	return proto, nil
}

// BatchCancelItemToProto encodes one batch cancel item. Its refusals name
// the item's fields alone (client_order_id); BatchCancelOrdersToProto names
// them under the item's index (items[i].client_order_id).
func BatchCancelItemToProto(item models.BatchCancelItem) (*orderv1.BatchCancelItem, error) {
	return batchCancelItemToProto(item, "")
}

// batchCancelItemToProto encodes one batch cancel item whose request path is
// path (empty for the item alone).
func batchCancelItemToProto(item models.BatchCancelItem, path string) (*orderv1.BatchCancelItem, error) {
	rules := batchCancelItemKeyRules(path)
	if !item.Key.IsSet() {
		return nil, orderKeyRefusal("each batch cancel item requires an OrderKey (OrderKeyByID or OrderKeyByClientID)", rules)
	}
	proto := &orderv1.BatchCancelItem{}
	id, clientOrderID, err := orderKeyIDs(item.Key, rules)
	if err != nil {
		return nil, err
	}
	proto.OrderId, proto.ClientOrderId = id, clientOrderID
	if item.SymbolID != nil {
		proto.SymbolId = *item.SymbolID
	}
	return proto, nil
}

// BatchCancelOrdersToProto encodes a batch cancel request. A batch with
// several mistakes is refused for the first the API meets: too many items,
// then its request ID, then an empty batch or its items in order.
func BatchCancelOrdersToProto(items []models.BatchCancelItem, subAccountID *string, requestID *string) (*orderv1.BatchCancelOrdersRequest, error) {
	sub, zero, err := writeSubaccount(subAccountID)
	if err != nil {
		return nil, err
	}
	proto, err := batchCancelOrdersToProto(items, requestID)
	if err := subaccountInPlace(err, zero); err != nil {
		return nil, err
	}
	proto.SubaccountId = sub
	return proto, nil
}

// batchCancelOrdersToProto is BatchCancelOrdersToProto without the sub-account.
func batchCancelOrdersToProto(items []models.BatchCancelItem, requestID *string) (*orderv1.BatchCancelOrdersRequest, error) {
	if err := batchTooLarge("batch_cancel", len(items), MaxBatchCancelItems); err != nil {
		return nil, err
	}
	resolvedRequestID, err := writeRequestID(requestID, "batch-cancel")
	if err != nil {
		return nil, err
	}
	if err := emptyBatch("batch_cancel", "items", "repeated.min_items", len(items)); err != nil {
		return nil, err
	}
	proto := &orderv1.BatchCancelOrdersRequest{
		RequestId: resolvedRequestID,
	}
	for i, item := range items {
		encoded, err := batchCancelItemToProto(item, fmt.Sprintf("items[%d]", i))
		if err != nil {
			return nil, err
		}
		proto.Items = append(proto.Items, encoded)
	}
	return proto, nil
}

// OrderIdentity supplies the destination pair for typed money compatibility checks.
type OrderIdentity struct {
	Symbol   string
	SymbolID *uint32
}

// BatchReplaceItemToProto encodes one batch replace item. Its refusals name
// the item's fields alone (new_attached_risk...); BatchReplaceOrdersToProto
// names them under the item's index (items[i].new_attached_risk...).
func BatchReplaceItemToProto(item models.BatchReplaceItem, quantityScale int, destination ...OrderIdentity) (*orderv1.BatchReplaceOrderItem, error) {
	identity := OrderIdentity{}
	if len(destination) > 0 {
		identity = destination[0]
	}
	return batchReplaceItemToProto(item, quantityScale, identity, "")
}

// batchReplaceItemToProto encodes one batch replace item whose request path
// is path (empty for the item alone): its refusals name its fields under it.
func batchReplaceItemToProto(item models.BatchReplaceItem, quantityScale int, identity OrderIdentity, path string) (*orderv1.BatchReplaceOrderItem, error) {
	// The checks follow the order the API validates the item in, and the
	// first mistake is refused: its patch rule, its key oneof and its
	// fields, then new_price_ticks, new_qty_scaled, new_attached_risk and
	// new_client_order_id.
	if (item.NewPrice == nil || !item.NewPrice.IsSet()) && (item.NewQty == nil || !item.NewQty.IsSet()) && item.NewAttachedRisk == nil && !item.ClearAttachedRisk {
		return nil, schemaError("each batch item requires new_price, new_qty, new_attached_risk, and/or clear_attached_risk", path, "batch_replace_item.patch_required")
	}
	rules := batchReplaceItemKeyRules(path)
	if !item.Key.IsSet() {
		return nil, orderKeyRefusal("each batch item requires an OrderKey (OrderKeyByID or OrderKeyByClientID)", rules)
	}
	proto := &orderv1.BatchReplaceOrderItem{}
	id, clientOrderID, err := orderKeyIDs(item.Key, rules)
	if err != nil {
		return nil, err
	}
	if id != 0 {
		proto.Key = &orderv1.BatchReplaceOrderItem_OrderId{OrderId: id}
	} else {
		proto.Key = &orderv1.BatchReplaceOrderItem_ClientOrderId{ClientOrderId: clientOrderID}
	}
	if item.NewPrice != nil && item.NewPrice.IsSet() {
		ticks, err := positivePriceTicks(*item.NewPrice, "new_price", identity.Symbol)
		if err != nil {
			return nil, schemaNotPositive(err, itemPath(path, "new_price_ticks"))
		}
		proto.NewPriceTicks = &ticks
	}
	if item.NewQty != nil && item.NewQty.IsSet() {
		qty, err := orderQtyScaled(*item.NewQty, quantityScale, "new_qty", identity.Symbol, identity.SymbolID)
		if err != nil {
			return nil, schemaNotPositive(err, itemPath(path, "new_qty_scaled"))
		}
		proto.NewQtyScaled = &qty
	}
	risk, err := replacementRiskPolicyToProto(item.NewAttachedRisk, item.ClearAttachedRisk, identity.Symbol, itemPath(path, "new_attached_risk"))
	if err != nil {
		return nil, err
	}
	proto.NewAttachedRisk = risk
	validatedNewID, err := optionalClientOrderID(item.NewClientOrderID, "new_client_order_id", itemPath(path, "new_client_order_id"))
	if err != nil {
		return nil, err
	}
	if validatedNewID != nil {
		proto.NewClientOrderId = *validatedNewID
	}
	return proto, nil
}

// BatchReplaceOrdersToProto encodes a batch replace request. A batch with
// several mistakes is refused for the first the API meets: too many items,
// then its symbol ID and request ID (fields 2 and 3), then an empty batch or
// its items in order.
func BatchReplaceOrdersToProto(items []models.BatchReplaceItem, symbolID uint32, subAccountID *string, requestID *string, quantityScale int, symbol ...string) (*orderv1.BatchReplaceOrdersRequest, error) {
	sub, zero, err := writeSubaccount(subAccountID)
	if err != nil {
		return nil, err
	}
	proto, err := batchReplaceOrdersToProto(items, symbolID, requestID, quantityScale, symbol...)
	if err := subaccountInPlace(err, zero); err != nil {
		return nil, err
	}
	proto.SubaccountId = sub
	return proto, nil
}

// batchReplaceOrdersToProto is BatchReplaceOrdersToProto without the sub-account.
func batchReplaceOrdersToProto(items []models.BatchReplaceItem, symbolID uint32, requestID *string, quantityScale int, symbol ...string) (*orderv1.BatchReplaceOrdersRequest, error) {
	if err := batchTooLarge("batch_replace", len(items), MaxBatchReplaceItems); err != nil {
		return nil, err
	}
	if symbolID == 0 {
		return nil, schemaError("batch_replace requires a resolved symbol_id", "symbol_id", "uint32.gt")
	}
	resolvedRequestID, err := writeRequestID(requestID, "batch-replace")
	if err != nil {
		return nil, err
	}
	if err := emptyBatch("batch_replace", "items", "repeated.min_items", len(items)); err != nil {
		return nil, err
	}
	proto := &orderv1.BatchReplaceOrdersRequest{
		SymbolId:  symbolID,
		RequestId: resolvedRequestID,
	}
	for i, item := range items {
		identity := OrderIdentity{SymbolID: &symbolID}
		if len(symbol) > 0 {
			identity.Symbol = symbol[0]
		}
		// A refusal of the whole request names the item's field under its
		// index, as the contract's FieldViolation.field_path does.
		encoded, err := batchReplaceItemToProto(item, quantityScale, identity, fmt.Sprintf("items[%d]", i))
		if err != nil {
			return nil, err
		}
		proto.Items = append(proto.Items, encoded)
	}
	return proto, nil
}
