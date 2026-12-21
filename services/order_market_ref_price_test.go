package services

import (
	"context"
	stderrors "errors"
	"strings"
	"testing"
	"time"

	"google.golang.org/protobuf/proto"

	sdkerrors "github.com/Fabric-Labs/polyester-sdk-go/errors"
	orderv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/orders/v1"
	"github.com/Fabric-Labs/polyester-sdk-go/models"
)

// marketRefPriceOrder is a BTC-USDT order with market_client_ref_price set.
func marketRefPriceOrder(side, orderType, tif string) models.CreateOrderRequest {
	ref := models.PriceFromDecimal("100")
	req := models.CreateOrderRequest{
		Symbol:               new("BTC-USDT"),
		Side:                 side,
		OrderType:            orderType,
		Qty:                  models.QtyFromDecimal("0.01"),
		MarketClientRefPrice: &ref,
	}
	if orderType == "limit" {
		price := models.PriceFromDecimal("100")
		req.Price = &price
		req.TIF = &tif
		if tif == "gtd" {
			req.ExpiresAt = new(time.Now().Add(time.Hour).UTC().Format(time.RFC3339))
		}
	}
	return req
}

// The public contract carries client_ref_price_ticks on MarketIoc only, so
// a limit order with market_client_ref_price is refused before sending
// instead of having the reference price silently dropped.
func TestLimitOrderRefusesMarketClientRefPriceBeforeSending(t *testing.T) {
	for _, tif := range []string{"gtc", "gtd", "ioc", "fok"} {
		for _, side := range []string{"buy", "sell"} {
			for _, method := range []string{"Create", "Preview", "BatchCreate"} {
				t.Run(tif+"/"+side+"/"+method, func(t *testing.T) {
					factory, captures := scopeCaptureFactory(t)
					orders := NewOrdersService(factory, auditCatalog(t), nil, nil, nil, nil, nil)
					req := marketRefPriceOrder(side, "limit", tif)
					var err error
					switch method {
					case "Create":
						_, err = orders.Create(context.Background(), req, nil)
					case "Preview":
						_, err = orders.Preview(context.Background(), req, nil)
					case "BatchCreate":
						_, err = orders.BatchCreate(context.Background(), nil, []models.CreateOrderRequest{req}, nil, nil, nil)
					}
					requireRefusedBeforeTransport(t, err, captures)
					if !strings.Contains(err.Error(), "market_client_ref_price is only valid for market orders") {
						t.Fatalf("err = %v, want the market_client_ref_price refusal", err)
					}
				})
			}
		}
	}
}

func TestMarketOrderSendsMarketClientRefPrice(t *testing.T) {
	for _, side := range []string{"buy", "sell"} {
		t.Run(side, func(t *testing.T) {
			factory, captures := scopeCaptureFactory(t)
			orders := NewOrdersService(factory, auditCatalog(t), nil, nil, nil, nil, nil)
			_, _ = orders.Create(context.Background(), marketRefPriceOrder(side, "market", ""), nil)
			if len(captures) != 1 {
				t.Fatal("market order with market_client_ref_price never reached transport")
			}
			got := capturedField(<-captures, "order", "market_ioc", "client_ref_price_ticks").Int()
			if got != 100_000_000_000 {
				t.Fatalf("client_ref_price_ticks = %d, want 100000000000", got)
			}
		})
	}
}

// sendMarketOrders sends items as method does: Create and Preview send the
// one item, BatchCreate sends them all.
func sendMarketOrders(t *testing.T, method string, items ...models.CreateOrderRequest) (chan proto.Message, error) {
	t.Helper()
	factory, captures := scopeCaptureFactory(t)
	orders := NewOrdersService(factory, auditCatalog(t), nil, nil, nil, nil, nil)
	var err error
	switch method {
	case "Create":
		_, err = orders.Create(context.Background(), items[0], nil)
	case "Preview":
		_, err = orders.Preview(context.Background(), items[0], nil)
	case "BatchCreate":
		_, err = orders.BatchCreate(context.Background(), nil, items, nil, nil, nil)
	}
	return captures, err
}

// An explicit zero or negative reference price is refused before sending,
// with ERROR_CODE_BAD_PRICE, as the API refuses it.
func TestMarketOrderRefusesANonPositiveClientRefPriceBeforeSending(t *testing.T) {
	inputs := map[string]models.PriceInput{
		"decimal 0":     models.PriceFromDecimal("0"),
		"decimal 0.00":  models.PriceFromDecimal("0.00"),
		"decimal -0":    models.PriceFromDecimal("-0"),
		"ticks 0":       models.PriceFromTicksInt(0),
		"decimal -1":    models.PriceFromDecimal("-1"),
		"decimal -1e-9": models.PriceFromDecimal("-0.000000001"),
		// Finer than a tick and beyond int64: still a negative number.
		"decimal -1e-10": models.PriceFromDecimal("-0.0000000001"),
		"decimal -1e20":  models.PriceFromDecimal("-99999999999999999999"),
		"decimal ' -1 '": models.PriceFromDecimal(" -1 "),
	}
	for name, ref := range inputs {
		for _, side := range []string{"buy", "sell"} {
			for _, method := range []string{"Create", "Preview", "BatchCreate"} {
				t.Run(name+"/"+side+"/"+method, func(t *testing.T) {
					req := marketRefPriceOrder(side, "market", "")
					req.MarketClientRefPrice = &ref
					items := []models.CreateOrderRequest{req}
					if method == "BatchCreate" {
						items = []models.CreateOrderRequest{marketRefPriceOrder(side, "market", ""), req}
					}
					captures, err := sendMarketOrders(t, method, items...)
					requireRefusedBeforeTransport(t, err, captures)
					var validation *sdkerrors.ValidationError
					_ = stderrors.As(err, &validation)
					if validation.Code != orderv1.ErrorCode_ERROR_CODE_BAD_PRICE.String() {
						t.Fatalf("code = %q (%v), want ERROR_CODE_BAD_PRICE", validation.Code, err)
					}
					// It names its field, the item's under its index, so it
					// keeps its message.
					path := "order.market_ioc.client_ref_price_ticks"
					if method == "BatchCreate" {
						path = "items[1].market_ioc.client_ref_price_ticks"
					}
					if validation.Msg != "market_client_ref_price must be positive" {
						t.Fatalf("msg = %q, want the market_client_ref_price refusal", validation.Msg)
					}
					if len(validation.Violations) != 1 || validation.Violations[0].FieldPath != path || validation.Violations[0].RuleID != "positive" {
						t.Fatalf("violations = %+v, want %s / positive", validation.Violations, path)
					}
				})
			}
		}
	}
}

// A market order without a reference price is sent without one, for the
// server to price.
func TestMarketOrderWithoutClientRefPriceSendsNone(t *testing.T) {
	for _, method := range []string{"Create", "Preview", "BatchCreate"} {
		t.Run(method, func(t *testing.T) {
			req := marketRefPriceOrder("buy", "market", "")
			req.MarketClientRefPrice = nil
			captures, err := sendMarketOrders(t, method, req)
			if len(captures) != 1 {
				t.Fatalf("market order without market_client_ref_price never reached transport: %v", err)
			}
			wire, err := proto.Marshal(<-captures)
			if err != nil {
				t.Fatal(err)
			}
			var intent *orderv1.OrderIntent
			switch method {
			case "Create":
				var sent orderv1.CreateOrderRequest
				err, intent = proto.Unmarshal(wire, &sent), sent.GetOrder()
			case "Preview":
				var sent orderv1.PreviewOrderRequest
				err, intent = proto.Unmarshal(wire, &sent), sent.GetOrder()
			case "BatchCreate":
				var sent orderv1.BatchCreateOrdersRequest
				err = proto.Unmarshal(wire, &sent)
				if len(sent.GetItems()) == 1 {
					intent = sent.GetItems()[0]
				}
			}
			if err != nil {
				t.Fatal(err)
			}
			if intent.GetMarketIoc() == nil || intent.GetMarketIoc().ClientRefPriceTicks != nil {
				t.Fatalf("sent %v, want a market IOC without client_ref_price_ticks", intent)
			}
		})
	}
}
