package codecs

import (
	"testing"

	orderv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/orders/v1"
	"github.com/Fabric-Labs/polyester-sdk-go/models"
)

// A negative size or limit price is a number that is not positive: a create,
// a preview and a batch create item refuse it before sending as they refuse
// 0, with ERROR_CODE_BAD_QTY or ERROR_CODE_BAD_PRICE, "<field> must be
// positive" and the field's positive violation (under items[i] in a batch).
// Text that is no number, "- 1" included, keeps its uncoded refusal.
func TestNegativeOrderAmountsAreRefusedAsNotPositive(t *testing.T) {
	one := uint32(1)
	limitBuy := models.CreateOrderRequest{Symbol: refStr("BTC-USDT"), SymbolID: &one, Side: "buy", OrderType: "limit", Price: refPrice("60000"), Qty: models.QtyFromDecimal("0.001")}
	marketBuy := with(limitBuy, func(r *models.CreateOrderRequest) { r.OrderType, r.Price = "market", nil })
	marketSell := with(marketBuy, func(r *models.CreateOrderRequest) { r.Side = "sell" })
	cases := []struct {
		name      string
		req       models.CreateOrderRequest
		code      orderv1.ErrorCode
		msg       string
		path      string // under order.; "" for an uncoded refusal
		malformed bool
	}{
		{name: "qty -1", req: with(limitBuy, func(r *models.CreateOrderRequest) { r.Qty = models.QtyFromDecimal("-1") }),
			code: badQty, msg: "qty must be positive", path: "base_qty_scaled"},
		{name: "qty -0.5", req: with(limitBuy, func(r *models.CreateOrderRequest) { r.Qty = models.QtyFromDecimal("-0.5") }),
			code: badQty, msg: "qty must be positive", path: "base_qty_scaled"},
		{name: "price -1", req: with(limitBuy, func(r *models.CreateOrderRequest) { r.Price = refPrice("-1") }),
			code: badPrice, msg: "price must be positive", path: "limit_gtc.price_ticks"},
		{name: "price -0.5", req: with(limitBuy, func(r *models.CreateOrderRequest) { r.Price = refPrice("-0.5") }),
			code: badPrice, msg: "price must be positive", path: "limit_gtc.price_ticks"},
		{name: "IOC price -1", req: with(limitBuy, func(r *models.CreateOrderRequest) { r.Price, r.TIF = refPrice("-1"), refStr("ioc") }),
			code: badPrice, msg: "price must be positive", path: "limit_ioc.price_ticks"},
		{name: "max quote debit -5", req: with(marketBuy, func(r *models.CreateOrderRequest) {
			r.Qty, r.MaxQuoteDebitScaled = models.QtyInput{}, models.QtyFromQuoteDecimal("-5")
		}), code: badQty, msg: "max_quote_debit_scaled must be positive", path: "max_quote_debit_scaled"},
		{name: "quote proceeds -5", req: with(marketSell, func(r *models.CreateOrderRequest) {
			r.Qty, r.QuoteProceedsScaled = models.QtyInput{}, models.QtyFromQuoteDecimal("-5")
		}), code: badQty, msg: "quote_proceeds_scaled must be positive", path: "quote_proceeds_scaled"},
		{name: "qty abc", req: with(limitBuy, func(r *models.CreateOrderRequest) { r.Qty = models.QtyFromDecimal("abc") }),
			msg: "qty must be a valid decimal string", malformed: true},
		{name: "qty - 1", req: with(limitBuy, func(r *models.CreateOrderRequest) { r.Qty = models.QtyFromDecimal("- 1") }),
			msg: "qty must be a valid decimal string", malformed: true},
		{name: "price - 1", req: with(limitBuy, func(r *models.CreateOrderRequest) { r.Price = refPrice("- 1") }),
			msg: "price must be a valid decimal string", malformed: true},
		{name: "price -.5", req: with(limitBuy, func(r *models.CreateOrderRequest) { r.Price = refPrice("-.5") }),
			msg: "price must be a valid decimal string", malformed: true},
	}
	for _, tc := range cases {
		rule, orderPath, itemPath, itemMsg := "", "", "", tc.msg
		if tc.malformed {
			itemMsg = "items[1]: " + tc.msg
		} else {
			rule, orderPath, itemPath = "positive", "order."+tc.path, "items[1]."+tc.path
		}
		_, err := CreateOrderToProto(tc.req, 8, 8)
		requireLocalRefusal(t, localRefusal{name: "create " + tc.name, err: err, code: tc.code, msg: tc.msg, path: orderPath, rule: rule})
		_, err = PreviewOrderToProto(tc.req, 8, 8)
		requireLocalRefusal(t, localRefusal{name: "preview " + tc.name, err: err, code: tc.code, msg: tc.msg, path: orderPath, rule: rule})
		_, err = BatchCreateOrdersToProto([]models.CreateOrderRequest{limitBuy, tc.req}, nil, nil, 8, 8)
		requireLocalRefusal(t, localRefusal{name: "batch create " + tc.name, err: err, code: tc.code, msg: itemMsg, path: itemPath, rule: rule})
	}
}
