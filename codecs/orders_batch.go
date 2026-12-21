package codecs

import (
	stderrors "errors"
	"fmt"
	"strconv"

	validate "buf.build/gen/go/bufbuild/protovalidate/protocolbuffers/go/buf/validate"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"

	"github.com/Fabric-Labs/polyester-sdk-go/errors"
	orderv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/orders/v1"
	"github.com/Fabric-Labs/polyester-sdk-go/internal/localrefusal"
	"github.com/Fabric-Labs/polyester-sdk-go/internal/refusalfault"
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
// An item's own mistake that the API answers on the item (symbol_id 0, a
// missing side, size or order type, a quantity or price that is not positive,
// a quote amount on the wrong side or execution, a base fee on a sell, a GTD
// expiry missing or out of range, a peg it does not allow, a slippage cap out
// of range, an attached risk it refuses, a client order ID it refuses, or one
// an earlier item uses) is sent as written: the API rejects that item alone,
// in Results, and the other items proceed.
//
// What can't reach the API as an item is refused before sending, for the
// whole batch, for the first the API meets: too many items, then its request
// ID ("format") and an empty batch ("min_items"), which the API checks before
// the items, then the items in order (an item sub-account, an unknown label,
// two sizings or two values of another oneof, a malformed decimal or one
// finer than its scale, a field the item's execution has no slot for, or an
// attached risk with no leg or an activation price of 0, which the wire
// would carry as no risk and no activation price, or a trailing maximum of 0
// unless the parent buys, which it would carry as no maximum).
func BatchCreateOrdersToProto(items []models.CreateOrderRequest, subAccountID *string, requestID *string, quantityScale, quoteQuantityScale int, itemScales ...OrderScales) (*orderv1.BatchCreateOrdersRequest, error) {
	if err := batchTooLarge("batch_create", len(items), MaxBatchCreateItems); err != nil {
		return nil, atField(err, "items", "max_items")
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
	for i, item := range items {
		if item.SubAccountID != nil {
			return nil, itemRefusal(fmt.Sprintf("items[%d]", i), &errors.ValidationError{Msg: "batch_create item sub_account_id is unsupported; use the batch-level subAccountID"})
		}
		if item.ClientOrderID != nil {
			if err := blankClientOrderID(*item.ClientOrderID, "client_order_id"); err != nil {
				return nil, itemRefusal(fmt.Sprintf("items[%d]", i), err)
			}
		}
		if len(itemScales) != 0 {
			quantityScale, quoteQuantityScale = itemScales[i].Base, itemScales[i].Quote
		}
		encoded, err := orderIntentToProto(item, quantityScale, quoteQuantityScale, sendCreateItemMistakes)
		if err != nil {
			// A refusal of the whole request names the item's field under
			// its index, as the contract's FieldViolation.field_path does.
			return nil, inBatchCreateItem(err, i)
		}
		// A client order ID an earlier item uses is sent too: the API
		// rejects the later item alone.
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
		return nil, itemRefusal(path, err)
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
// As on a modify, a mistake of the item's shape (ERROR_CODE_VALIDATION_ERROR)
// answers only when no mistake with a precise code follows.
func batchReplaceItemToProto(item models.BatchReplaceItem, quantityScale int, identity OrderIdentity, path string) (*orderv1.BatchReplaceOrderItem, error) {
	// A mistake the API's handler checks after the request's fields (a value
	// off the pair's grid, an attached risk's handler rule) is held until the
	// item's fields pass, then returned marked by handlerCheck, for the batch
	// to hold until every item's fields pass.
	checks := &orderChecks{mode: sendReplaceItemMistakes, request: true}
	encoded, err := encodeBatchReplaceItem(item, quantityScale, identity, path, checks)
	if err != nil {
		return nil, checks.answer(err)
	}
	if held := checks.settle(); held != nil {
		return nil, held
	}
	return encoded, nil
}

// encodeBatchReplaceItem is batchReplaceItemToProto's encoding, with the
// refusals of the item's shape and those the API's handler answers after the
// request's fields held in checks.
func encodeBatchReplaceItem(item models.BatchReplaceItem, quantityScale int, identity OrderIdentity, path string, checks *orderChecks) (*orderv1.BatchReplaceOrderItem, error) {
	// The checks follow the order the API validates the item in: its patch
	// rule, its key oneof and its fields, then new_price_ticks,
	// new_qty_scaled, new_attached_risk and new_client_order_id.
	if (item.NewPrice == nil || !item.NewPrice.IsSet()) && (item.NewQty == nil || !item.NewQty.IsSet()) && item.NewAttachedRisk == nil && !item.ClearAttachedRisk {
		checks.holdShape(schemaError("each batch item requires new_price, new_qty, new_attached_risk, and/or clear_attached_risk", path, "batch_replace_item.patch_required"))
	}
	rules := batchReplaceItemKeyRules(path)
	proto := &orderv1.BatchReplaceOrderItem{}
	if !item.Key.IsSet() {
		checks.holdShape(orderKeyRefusal("each batch item requires an OrderKey (OrderKeyByID or OrderKeyByClientID)", rules))
	} else {
		id, clientOrderID, err := orderKeyIDs(item.Key, rules)
		if err := checks.holdValidation(itemRefusal(path, err)); err != nil {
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
		if err != nil {
			if err := holdReplacementGrid(checks, err, path, "new_price_ticks", "tick_size"); err != nil {
				return nil, err
			}
			ticks = gridPlaceholder
		}
		proto.NewPriceTicks = &ticks
	}
	if item.NewQty != nil && item.NewQty.IsSet() {
		qty, err := orderQtyScaled(*item.NewQty, quantityScale, "new_qty", identity.Symbol, identity.SymbolID)
		if err != nil {
			if err := holdReplacementGrid(checks, err, path, "new_qty_scaled", "step_size"); err != nil {
				return nil, err
			}
			qty = gridPlaceholder
		}
		proto.NewQtyScaled = &qty
	}
	// The item's attached risk is refused as a modify's new_attached_risk,
	// then named under the item.
	risk, err := replacementRiskPolicyToProto(item.NewAttachedRisk, item.ClearAttachedRisk, identity.Symbol, "new_attached_risk", sendReplaceItemMistakes)
	if err != nil {
		if err := underItem(path, err); !checks.keep(err) {
			if err := checks.holdValidation(err); err != nil {
				return nil, err
			}
		}
	}
	proto.NewAttachedRisk = risk
	validatedNewID, err := optionalClientOrderID(item.NewClientOrderID, "new_client_order_id", itemPath(path, "new_client_order_id"))
	if err := checks.holdValidation(err); err != nil {
		return nil, err
	}
	if validatedNewID != nil {
		proto.NewClientOrderId = *validatedNewID
	}
	return proto, nil
}

// underItem names err, a refusal of a field of the batch item at item
// ("items[1]") as a single request words it, under that item: a refusal that
// names no field reads "items[1]: " before its message (itemRefusal), and one
// that names a field keeps its message, each violation's path under the item
// (items[1].new_attached_risk). Any other error, and every refusal when item
// is empty, is returned as it is.
func underItem(item string, err error) error {
	validation, ok := err.(*errors.ValidationError)
	if !ok || item == "" || len(validation.Violations) == 0 {
		return itemRefusal(item, err)
	}
	named := *validation
	named.Violations = make([]errors.FieldViolation, len(validation.Violations))
	for i, violation := range validation.Violations {
		violation.FieldPath = itemPath(item, violation.FieldPath)
		named.Violations[i] = violation
	}
	named.Metadata = errors.ViolationMetadata(named.Violations)
	return &named
}

// BatchReplaceOrdersToProto encodes a batch replace request. A batch with
// several mistakes is refused for the first the API meets: too many items,
// then two items targeting the same order (the request's message rule), then
// its symbol ID and request ID (fields 2 and 3), then an empty batch or its
// items in order. As the API's request validation does, it answers the first
// mistake with a precise code, of any item, before a mistake of the
// request's or an item's shape (ERROR_CODE_VALIDATION_ERROR).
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
	checks := &orderChecks{mode: sendReplaceItemMistakes, request: true}
	checks.holdShape(uniqueBatchReplaceTargets(items))
	if symbolID == 0 {
		checks.holdShape(localrefusal.Contract(orderv1.ErrorCode_ERROR_CODE_VALIDATION_ERROR, "batch_replace requires a resolved symbol_id", &orderv1.BatchReplaceOrdersRequest{}, "symbol_id", "uint32.gt"))
	}
	resolvedRequestID, err := writeRequestID(requestID, "batch-replace")
	if err := checks.holdValidation(err); err != nil {
		return nil, err
	}
	checks.holdShape(emptyBatch("batch_replace", "items", "repeated.min_items", len(items)))
	proto := &orderv1.BatchReplaceOrdersRequest{
		SymbolId:  symbolID,
		RequestId: resolvedRequestID,
	}
	// The API validates the whole request before its handler judges any
	// item: a mistake its handler finds (a trailing stop's maximum below its
	// activation price or of 0, a value off the pair's grid) answers only
	// once every item's fields pass, the first such item's first. The
	// handler checks every item's shape (a maximum below its activation
	// price) before any item's grid, so the first item's shape mistake
	// answers before an earlier item's value off the grid. A mistake of an
	// item's fields that only ERROR_CODE_VALIDATION_ERROR names is held with
	// the request's.
	for i, item := range items {
		identity := OrderIdentity{SymbolID: &symbolID}
		if len(symbol) > 0 {
			identity.Symbol = symbol[0]
		}
		// A refusal of the whole request names the item's field under its
		// index, as the contract's FieldViolation.field_path does.
		encoded, err := batchReplaceItemToProto(item, quantityScale, identity, fmt.Sprintf("items[%d]", i))
		switch {
		case err == nil:
			proto.Items = append(proto.Items, encoded)
		case checks.keep(err):
		case checks.holdValidation(err) == nil:
		default:
			// A refusal of the SDK's own, or one the API answers after its
			// request validation, answers after one already held, as when
			// every refusal was returned where it was found.
			return nil, checks.answer(err)
		}
	}
	if held := checks.settle(); held != nil {
		return nil, held
	}
	return proto, nil
}

// uniqueBatchReplaceTargets refuses a batch replace two of whose items target
// the same order, as the request's message rule
// batch_replace_orders.unique_targets does: ERROR_CODE_VALIDATION_ERROR,
// naming no field. The rule reads each item's target from the request on the
// wire, "o:" and the order ID when it is above 0, else "c:" and the client
// order ID ("" when the item has neither), and compares them exactly.
func uniqueBatchReplaceTargets(items []models.BatchReplaceItem) error {
	first := make(map[string]int, len(items))
	for i, item := range items {
		target, name, ok := batchReplaceTarget(item.Key)
		if !ok {
			continue
		}
		if j, seen := first[target]; seen {
			msg := fmt.Sprintf("each batch_replace item must target a different order: items[%d] and items[%d] both target %s", j, i, name)
			return schemaError(msg, "", "batch_replace_orders.unique_targets")
		}
		first[target] = i
	}
	return nil
}

// batchReplaceTarget is the target the API's unique_targets rule reads from
// an item with key, as the SDK puts the key on the wire (a client order ID
// as given), and its name for a refusal. An order ID that is no public ID
// can't be put on the wire and has no target (ok is false): its item is
// refused where it is met.
func batchReplaceTarget(key models.OrderKey) (target, name string, ok bool) {
	const none = "no order (no key, or an order_id of 0)"
	if orderID, byID := key.OrderID(); byID {
		id, err := ParseFieldID((*orderv1.CancelOrderRequest)(nil), "order_id", orderID, "order_id")
		switch {
		case stderrors.Is(err, refusalfault.ErrZeroID):
			return "c:", none, true
		case err != nil:
			return "", "", false
		}
		return "o:" + strconv.FormatUint(id, 10), fmt.Sprintf("order_id %q", orderID), true
	}
	clientOrderID, _ := key.ClientOrderID()
	if clientOrderID == "" {
		return "c:", none, true
	}
	return "c:" + clientOrderID, fmt.Sprintf("client_order_id %q", clientOrderID), true
}
