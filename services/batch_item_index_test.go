package services

import (
	"context"
	"testing"

	orderv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/orders/v1"
	"github.com/Fabric-Labs/polyester-sdk-go/models"
	"github.com/Fabric-Labs/polyester-sdk-go/publicid"
)

// Orders.BatchCreate and Orders.BatchCancel name the item a refusal made
// before sending refuses, also when the service refuses the item's symbol,
// and send nothing.
func TestBatchItemRefusalsNameTheItemIndex(t *testing.T) {
	orders, _, sent := newUnreachableServices(t)
	ctx := context.Background()
	btc, doge := "BTC-USDT", "DOGE-USDT"
	item := func(symbol *string, price string) models.CreateOrderRequest {
		p := models.PriceFromDecimal(price)
		return models.CreateOrderRequest{Symbol: symbol, Side: "buy", OrderType: "limit", Qty: models.QtyFromDecimal("0.001"), Price: &p}
	}
	const unknownMsg = "Unknown symbol 'DOGE-USDT'; leave Config.SkipCatalogHydration unset and call Client.WaitForCatalogs(ctx), or pass a symbol_id where the call takes one"
	requireServiceRefusals(t, sent, []serviceRefusal{
		{name: "orders.batch_create item unknown symbol", call: func() error {
			_, err := orders.BatchCreate(ctx, nil, []models.CreateOrderRequest{item(&btc, "1"), item(&doge, "1")}, nil, nil, nil)
			return err
		}, code: orderv1.ErrorCode_ERROR_CODE_UNKNOWN_SYMBOL, msg: "items[1]: " + unknownMsg},
		{name: "orders.batch_create item price malformed", call: func() error {
			_, err := orders.BatchCreate(ctx, nil, []models.CreateOrderRequest{item(&btc, "1"), item(&btc, "abc")}, nil, nil, nil)
			return err
		}, msg: "items[1]: price must be a valid decimal string"},
		{name: "orders.batch_cancel item order ID 0", call: func() error {
			_, err := orders.BatchCancel(ctx, nil, []models.BatchCancelItem{{Key: models.OrderKeyByID(publicid.Format(publicid.Order, 7))}, {Key: models.OrderKeyByID(publicid.Format(publicid.Order, 0))}}, nil, nil)
			return err
			// An order ID of 0 is no key: the item's key rule names the item.
		}, code: orderv1.ErrorCode_ERROR_CODE_VALIDATION_ERROR, msg: "order_id must be a non-zero \"ord_\" public ID", path: "items[1]", rule: "batch_cancel_item.key_required"},
	})
}
