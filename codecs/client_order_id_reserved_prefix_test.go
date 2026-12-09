package codecs

import (
	"testing"

	orderv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/orders/v1"
	"github.com/Fabric-Labs/polyester-sdk-go/models"
)

// The API reserves the client order ID prefix "trg:" for the orders a
// trigger places, and refuses a new order that names one with
// ERROR_CODE_INVALID_CLIENT_ORDER_ID. The SDK refuses it before sending a
// create or a preview, with the same code. A batch create sends it: the API
// rejects that item alone.
func TestNewClientOrderIDsRefuseTheReservedTriggerPrefix(t *testing.T) {
	code := orderv1.ErrorCode_ERROR_CODE_INVALID_CLIENT_ORDER_ID
	_, err := ValidateClientOrderID("trg:40:1")
	requireCode(t, "ValidateClientOrderID", err, code)

	symbol, symbolID, price := "BTC-USDT", uint32(1), models.PriceFromDecimal("65000")
	order := func(clientOrderID string) models.CreateOrderRequest {
		return models.CreateOrderRequest{
			Symbol: &symbol, SymbolID: &symbolID, Side: "buy", OrderType: "limit",
			Qty: models.QtyFromDecimal("0.001"), Price: &price, ClientOrderID: &clientOrderID,
		}
	}
	_, err = CreateOrderToProto(order("trg:40:1"), 8, 6)
	requireCode(t, "create", err, code)
	_, err = PreviewOrderToProto(order("trg:40:1"), 8, 6)
	requireCode(t, "preview", err, code)
	batch, err := BatchCreateOrdersToProto([]models.CreateOrderRequest{order("mine-1"), order("trg:40:2")}, nil, refStr("batch-1"), 8, 6)
	if err != nil || batch.GetItems()[1].GetClientOrderId() != "trg:40:2" {
		t.Fatalf("batch create = %v, %v; want the item sent", batch, err)
	}

	// Only the exact lowercase prefix is reserved.
	for _, id := range []string{"TRG:40:1", "xtrg:1", "trg", "trg-1", "my:trg:1"} {
		if _, err := ValidateClientOrderID(id); err != nil {
			t.Fatalf("ValidateClientOrderID(%q): %v", id, err)
		}
		if _, err := CreateOrderToProto(order(id), 8, 6); err != nil {
			t.Fatalf("create with %q: %v", id, err)
		}
	}
}

// A trigger's child keeps its "trg:" name, and reads, cancels, modifies and
// replacements of that order by its client order ID still send it.
// A modify or replacement may keep the order's own "trg:" name as its new
// client order ID: only the API knows whether it is the order's own, so
// the SDK sends it and leaves the answer to the API.
func TestTriggerChildrenAreStillAddressedByTheirClientOrderID(t *testing.T) {
	key := models.OrderKeyByClientID("trg:40:1")
	if err := ApplyOrderKeyToGet(&orderv1.GetOrderRequest{}, key); err != nil {
		t.Fatalf("get: %v", err)
	}
	if err := ApplyOrderKeyToCancel(&orderv1.CancelOrderRequest{}, key); err != nil {
		t.Fatalf("cancel: %v", err)
	}
	newQty := models.QtyFromDecimal("0.002")
	modify, err := ModifyOrderToProto("BTC-USDT", 1, key, nil, nil, nil, &newQty, nil, false, nil, nil, 8)
	if err != nil || modify.GetClientOrderId() != "trg:40:1" {
		t.Fatalf("modify = %v, %v", modify, err)
	}
	if _, err := BatchCancelItemToProto(models.BatchCancelItem{Key: key}); err != nil {
		t.Fatalf("batch cancel: %v", err)
	}
	replace, err := BatchReplaceItemToProto(models.BatchReplaceItem{Key: key, NewQty: &newQty}, 8)
	if err != nil || replace.GetClientOrderId() != "trg:40:1" {
		t.Fatalf("batch replace = %v, %v", replace, err)
	}

	ownName := "trg:40:1"
	keep, err := ModifyOrderToProto("BTC-USDT", 1, key, nil, nil, nil, &newQty, nil, false, nil, &ownName, 8)
	if err != nil || keep.GetNewClientOrderId() != ownName {
		t.Fatalf("modify keeping its name = %v, %v", keep, err)
	}
	keepReplace, err := BatchReplaceItemToProto(models.BatchReplaceItem{Key: key, NewQty: &newQty, NewClientOrderID: &ownName}, 8)
	if err != nil || keepReplace.GetNewClientOrderId() != ownName {
		t.Fatalf("batch replace keeping its name = %v, %v", keepReplace, err)
	}
	batch, err := BatchReplaceOrdersToProto([]models.BatchReplaceItem{{Key: key, NewQty: &newQty, NewClientOrderID: &ownName}}, 1, nil, refStr("replace-1"), 8)
	if err != nil || batch.GetItems()[0].GetNewClientOrderId() != ownName {
		t.Fatalf("batch replace request = %v, %v", batch, err)
	}
}
