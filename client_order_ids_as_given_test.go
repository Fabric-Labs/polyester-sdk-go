package polyester

import (
	"context"
	stderrors "errors"
	"strings"
	"testing"

	sdkerrors "github.com/Fabric-Labs/polyester-sdk-go/errors"
	orderv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/orders/v1"
	"github.com/Fabric-Labs/polyester-sdk-go/models"
)

// A client order ID is sent exactly as given, never trimmed. An empty one is
// Go's "not set": the order is sent without one. A non-empty, whitespace-only
// one is refused before sending, where it was sent as no ID and the order
// placed without its caller's lookup key: on create, batch create items, a
// modify's and a batch replace's new ID. A padded one keeps its spaces, so it
// breaks the contract's rule and is refused with
// ERROR_CODE_INVALID_CLIENT_ORDER_ID, or, on a batch create item, sent for
// the API to refuse that item alone.

func newClientOrderIDCaptureClient(t *testing.T) (*Client, *limitCapture) {
	t.Helper()
	client, capture := newLimitCaptureClient(t)
	if err := client.Catalogs.HydrateSpotConfig(map[string]any{"pairs": []any{
		map[string]any{"symbol": "BTC-USDT", "symbol_id": float64(1), "base_quantity_scale": float64(8), "quote_quantity_scale": float64(6)},
	}}); err != nil {
		t.Fatal(err)
	}
	return client, capture
}

func limitOrderNamed(clientOrderID *string) models.CreateOrderRequest {
	symbol, tif := "BTC-USDT", "gtc"
	price := models.PriceFromDecimal("60000")
	return models.CreateOrderRequest{
		Symbol: &symbol, Side: "buy", OrderType: "limit", TIF: &tif,
		Price: &price, Qty: models.QtyFromDecimal("0.01"), ClientOrderID: clientOrderID,
	}
}

func clientOrderIDCalls(client *Client, id string) map[string]func() error {
	ctx := context.Background()
	price := models.PriceFromDecimal("60000")
	fine := "fine-1"
	return map[string]func() error{
		"Create": func() error {
			_, err := client.Orders.Create(ctx, limitOrderNamed(&id), nil)
			return err
		},
		"BatchCreate": func() error {
			_, err := client.Orders.BatchCreate(ctx, nil, []models.CreateOrderRequest{limitOrderNamed(&fine), limitOrderNamed(&id)}, nil, nil, nil)
			return err
		},
		"Modify": func() error {
			_, err := client.Orders.Modify(ctx, nil, "BTC-USDT", models.OrderKeyByID("ord_9"), nil, nil, &price, nil, nil, &id)
			return err
		},
		"BatchReplace": func() error {
			_, err := client.Orders.BatchReplace(ctx, nil, []models.BatchReplaceItem{{Key: models.OrderKeyByID("ord_9"), NewPrice: &price, NewClientOrderID: &id}}, "BTC-USDT", nil, nil)
			return err
		},
	}
}

func TestABlankClientOrderIDIsRefusedBeforeSending(t *testing.T) {
	client, capture := newClientOrderIDCaptureClient(t)
	for _, id := range []string{" ", "   ", "\t\n"} {
		for name, call := range clientOrderIDCalls(client, id) {
			err := call()
			var validation *sdkerrors.ValidationError
			if !stderrors.As(err, &validation) || !strings.Contains(validation.Msg, "must not be blank") {
				t.Errorf("%s(%q): err = %T %v, want a blank ValidationError", name, id, err, err)
			}
			if sent := capture.take(); len(sent) != 0 {
				t.Errorf("%s(%q): sent %v", name, id, sent[0].msg)
			}
		}
	}
}

func TestAnEmptyClientOrderIDSendsNone(t *testing.T) {
	client, capture := newClientOrderIDCaptureClient(t)
	empty := ""
	_, _ = client.Orders.Create(context.Background(), limitOrderNamed(&empty), nil)
	sent := capture.take()
	if len(sent) != 1 {
		t.Fatalf("sent %d requests, want 1", len(sent))
	}
	if got := sent[0].msg.(*orderv1.CreateOrderRequest).GetOrder().GetClientOrderId(); got != "" {
		t.Fatalf("client_order_id = %q, want none", got)
	}
}

func TestAPaddedClientOrderIDIsNeverTrimmed(t *testing.T) {
	client, capture := newClientOrderIDCaptureClient(t)
	ctx := context.Background()
	padded := " cid-1 "
	symbol := "BTC-USDT"
	calls := clientOrderIDCalls(client, padded)
	calls["Get"] = func() error {
		_, err := client.Orders.Get(ctx, nil, models.OrderKeyByClientID(padded), nil, false, false)
		return err
	}
	calls["Cancel"] = func() error {
		_, err := client.Orders.Cancel(ctx, nil, models.OrderKeyByClientID(padded), &symbol, nil, nil)
		return err
	}
	batchCreate := calls["BatchCreate"]
	delete(calls, "BatchCreate")
	for name, call := range calls {
		err := call()
		var validation *sdkerrors.ValidationError
		if !stderrors.As(err, &validation) || validation.Code != orderv1.ErrorCode_ERROR_CODE_INVALID_CLIENT_ORDER_ID.String() {
			t.Errorf("%s(%q): err = %T %v, want ERROR_CODE_INVALID_CLIENT_ORDER_ID", name, padded, err, err)
		}
		if sent := capture.take(); len(sent) != 0 {
			t.Errorf("%s(%q): sent %v", name, padded, sent[0].msg)
		}
	}
	// A batch create item is sent as given, for the API to refuse alone.
	_ = batchCreate()
	sent := capture.take()
	if len(sent) != 1 {
		t.Fatalf("BatchCreate: sent %d requests, want 1", len(sent))
	}
	items := sent[0].msg.(*orderv1.BatchCreateOrdersRequest).GetItems()
	if len(items) != 2 || items[1].GetClientOrderId() != padded {
		t.Fatalf("BatchCreate: items %v, want items[1].client_order_id %q", items, padded)
	}
}

func TestAClientOrderIDKeepingTheRuleIsSentAsGiven(t *testing.T) {
	client, capture := newClientOrderIDCaptureClient(t)
	id := "cid-1"
	_, _ = client.Orders.Create(context.Background(), limitOrderNamed(&id), nil)
	sent := capture.take()
	if len(sent) != 1 || sent[0].msg.(*orderv1.CreateOrderRequest).GetOrder().GetClientOrderId() != id {
		t.Fatalf("sent %v, want client_order_id %q", sent, id)
	}
}
