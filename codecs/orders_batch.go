package codecs

import (
	"fmt"

	validate "buf.build/gen/go/bufbuild/protovalidate/protocolbuffers/go/buf/validate"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"

	"github.com/Fabric-Labs/polyester-sdk-go/errors"
	orderv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/orders/v1"
	"github.com/Fabric-Labs/polyester-sdk-go/internal/localrefusal"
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

// refuseEmptyBatch keeps the schema refusal of a batch of no items, naming
// the request's repeated field with the rule ID rule, when lenItems is 0.
func refuseEmptyBatch(refused *localrefusal.Order, operation, field, rule string, lenItems int) {
	if lenItems == 0 {
		refused.Refuse(operation+" requires at least one item", field, rule)
	}
}

// OrderScales holds the catalog scales of one batch item's destination pair.
type OrderScales struct {
	Base  int
	Quote int
}

// BatchCreateOrdersToProto encodes a batch create request. The server admits
// or rejects each item on its own; a batch is never all-or-nothing.
//
// A batch with several mistakes is refused as the API refuses it: too many
// items first, then an item's mistake with a specific code, then the request
// ID ("format"), then an empty batch ("min_items"), then an item's schema
// refusal.
func BatchCreateOrdersToProto(items []models.CreateOrderRequest, subAccountID *string, requestID *string, quantityScale, quoteQuantityScale int, itemScales ...OrderScales) (*orderv1.BatchCreateOrdersRequest, error) {
	if err := batchTooLarge("batch_create", len(items), MaxBatchCreateItems); err != nil {
		return nil, err
	}
	var refused localrefusal.Order
	resolvedRequestID, err := coalesceRequestID(requestID, "batch-create")
	if err != nil {
		refused.Refuse(err.Error(), "request_id", "format")
	}
	refuseEmptyBatch(&refused, "batch_create", "items", "min_items", len(items))
	proto := &orderv1.BatchCreateOrdersRequest{
		RequestId: resolvedRequestID,
	}
	if subAccountID != nil {
		sub, err := ParseAccountID(*subAccountID, "sub_account_id")
		if err != nil {
			return nil, refused.Fail(err)
		}
		proto.SubaccountId = &sub
	}
	if len(itemScales) != 0 && len(itemScales) != len(items) {
		return nil, refused.Fail(&errors.ValidationError{Msg: "batch_create requires scales for every item"})
	}
	seenClientOrderIDs := make(map[string]struct{}, len(items))
	for i, item := range items {
		if item.SubAccountID != nil {
			return nil, refused.Fail(&errors.ValidationError{Msg: "batch_create item sub_account_id is unsupported; use the batch-level subAccountID"})
		}
		if len(itemScales) != 0 {
			quantityScale, quoteQuantityScale = itemScales[i].Base, itemScales[i].Quote
		}
		encoded, err := OrderIntentToProto(item, quantityScale, quoteQuantityScale)
		if err != nil {
			// A refusal of the whole request names the item's field under
			// its index, as the contract's FieldViolation.field_path does.
			if err := refused.Check(inBatchCreateItem(err, i)); err != nil {
				return nil, err
			}
			continue
		}
		if encoded.ClientOrderId != "" {
			if _, duplicate := seenClientOrderIDs[encoded.ClientOrderId]; duplicate {
				return nil, refused.Fail(&errors.ValidationError{
					Msg: fmt.Sprintf("batch_create contains duplicate client_order_id %q", encoded.ClientOrderId),
				})
			}
			seenClientOrderIDs[encoded.ClientOrderId] = struct{}{}
		}
		proto.Items = append(proto.Items, encoded)
	}
	if err := refused.Err(); err != nil {
		return nil, err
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
// several mistakes is refused as the API refuses it: too many items first,
// then an item's mistake with a specific code, then the request ID, then an
// empty batch, then an item's schema refusal.
func BatchCancelOrdersToProto(items []models.BatchCancelItem, subAccountID *string, requestID *string) (*orderv1.BatchCancelOrdersRequest, error) {
	if err := batchTooLarge("batch_cancel", len(items), MaxBatchCancelItems); err != nil {
		return nil, err
	}
	var refused localrefusal.Order
	resolvedRequestID, err := writeRequestID(requestID, "batch-cancel")
	if err := refused.Check(err); err != nil {
		return nil, err
	}
	refuseEmptyBatch(&refused, "batch_cancel", "items", "repeated.min_items", len(items))
	proto := &orderv1.BatchCancelOrdersRequest{
		RequestId: resolvedRequestID,
	}
	if subAccountID != nil {
		sub, err := ParseAccountID(*subAccountID, "sub_account_id")
		if err != nil {
			return nil, refused.Fail(err)
		}
		proto.SubaccountId = &sub
	}
	for i, item := range items {
		encoded, err := batchCancelItemToProto(item, fmt.Sprintf("items[%d]", i))
		if err != nil {
			if err := refused.Check(err); err != nil {
				return nil, err
			}
			continue
		}
		proto.Items = append(proto.Items, encoded)
	}
	if err := refused.Err(); err != nil {
		return nil, err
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
	// A mistake with a specific code wins over a schema refusal. Schema
	// refusals follow the order the API lists them in: the item's patch
	// rule, its key oneof, then its fields in declaration order.
	var refused localrefusal.Order
	if (item.NewPrice == nil || !item.NewPrice.IsSet()) && (item.NewQty == nil || !item.NewQty.IsSet()) && item.NewAttachedRisk == nil && !item.ClearAttachedRisk {
		refused.Refuse("each batch item requires new_price, new_qty, new_attached_risk, and/or clear_attached_risk", path, "batch_replace_item.patch_required")
	}
	rules := batchReplaceItemKeyRules(path)
	proto := &orderv1.BatchReplaceOrderItem{}
	if !item.Key.IsSet() {
		if err := refused.Check(orderKeyRefusal("each batch item requires an OrderKey (OrderKeyByID or OrderKeyByClientID)", rules)); err != nil {
			return nil, err
		}
	} else {
		id, clientOrderID, err := orderKeyIDs(item.Key, rules)
		if err := refused.Check(err); err != nil {
			return nil, err
		}
		if id != 0 {
			proto.Key = &orderv1.BatchReplaceOrderItem_OrderId{OrderId: id}
		} else {
			proto.Key = &orderv1.BatchReplaceOrderItem_ClientOrderId{ClientOrderId: clientOrderID}
		}
	}
	if item.NewPrice != nil && item.NewPrice.IsSet() {
		ticks, err := positivePriceTicks(*item.NewPrice, "new_price", identity.Symbol)
		if err := refused.Check(schemaNotPositive(err, itemPath(path, "new_price_ticks"))); err != nil {
			return nil, err
		}
		proto.NewPriceTicks = &ticks
	}
	if item.NewQty != nil && item.NewQty.IsSet() {
		qty, err := orderQtyScaled(*item.NewQty, quantityScale, "new_qty", identity.Symbol, identity.SymbolID)
		if err := refused.Check(schemaNotPositive(err, itemPath(path, "new_qty_scaled"))); err != nil {
			return nil, err
		}
		proto.NewQtyScaled = &qty
	}
	risk, err := replacementRiskPolicyToProto(item.NewAttachedRisk, item.ClearAttachedRisk, identity.Symbol, itemPath(path, "new_attached_risk"))
	if err := refused.Check(err); err != nil {
		return nil, err
	}
	proto.NewAttachedRisk = risk
	validatedNewID, err := optionalClientOrderID(item.NewClientOrderID, "new_client_order_id", itemPath(path, "new_client_order_id"))
	if err != nil {
		return nil, refused.Fail(err)
	}
	if validatedNewID != nil {
		proto.NewClientOrderId = *validatedNewID
	}
	if err := refused.Err(); err != nil {
		return nil, err
	}
	return proto, nil
}

// BatchReplaceOrdersToProto encodes a batch replace request. A batch with
// several mistakes is refused as the API refuses it: too many items first,
// then an item's mistake with a specific code, then the symbol ID and the
// request ID, then an empty batch, then an item's schema refusal.
func BatchReplaceOrdersToProto(items []models.BatchReplaceItem, symbolID uint32, subAccountID *string, requestID *string, quantityScale int, symbol ...string) (*orderv1.BatchReplaceOrdersRequest, error) {
	if err := batchTooLarge("batch_replace", len(items), MaxBatchReplaceItems); err != nil {
		return nil, err
	}
	var refused localrefusal.Order
	if symbolID == 0 {
		refused.Refuse("batch_replace requires a resolved symbol_id", "symbol_id", "uint32.gt")
	}
	resolvedRequestID, err := writeRequestID(requestID, "batch-replace")
	if err := refused.Check(err); err != nil {
		return nil, err
	}
	refuseEmptyBatch(&refused, "batch_replace", "items", "repeated.min_items", len(items))
	proto := &orderv1.BatchReplaceOrdersRequest{
		SymbolId:  symbolID,
		RequestId: resolvedRequestID,
	}
	if subAccountID != nil {
		sub, err := ParseAccountID(*subAccountID, "sub_account_id")
		if err != nil {
			return nil, refused.Fail(err)
		}
		proto.SubaccountId = &sub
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
			if err := refused.Check(err); err != nil {
				return nil, err
			}
			continue
		}
		proto.Items = append(proto.Items, encoded)
	}
	if err := refused.Err(); err != nil {
		return nil, err
	}
	return proto, nil
}
