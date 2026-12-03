package codecs

import (
	"testing"

	orderv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/orders/v1"
	"github.com/Fabric-Labs/polyester-sdk-go/models"
)

// The API reserves the client order ID prefix "trg:" for the orders a
// trigger places, and refuses a new order, a modify or a replacement that
// names one with ERROR_CODE_INVALID_CLIENT_ORDER_ID. The SDK refuses it
// before sending, with the same code.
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
	_, err = BatchCreateOrdersToProto([]models.CreateOrderRequest{order("mine-1"), order("trg:40:2")}, nil, refStr("batch-1"), 8, 6)
	requireCode(t, "batch create", err, code)

	newID := "trg:40:3"
	newQty := models.QtyFromDecimal("0.002")
	_, err = ModifyOrderToProto(symbol, symbolID, models.OrderKeyByID(FormatUint64ID(100)), nil, nil, nil, &newQty, nil, false, nil, &newID, 8)
	requireCode(t, "modify", err, code)
	_, err = BatchReplaceItemToProto(models.BatchReplaceItem{Key: models.OrderKeyByID(FormatUint64ID(100)), NewQty: &newQty, NewClientOrderID: &newID}, 8)
	requireCode(t, "batch replace", err, code)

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
}
