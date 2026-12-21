package services

import (
	"context"
	"testing"

	"github.com/Fabric-Labs/polyester-sdk-go/codecs"
	orderv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/orders/v1"
	"github.com/Fabric-Labs/polyester-sdk-go/models"
	"github.com/Fabric-Labs/polyester-sdk-go/publicid"
)

// A sub-account of 0 is refused where the API checks it, after the request's
// schema, and nothing is sent; alone, its refusal is unchanged.
func TestServiceSubAccountZeroIsRefusedWhereTheAPIChecksIt(t *testing.T) {
	orders, triggers, sent := newUnreachableServices(t)
	ctx := context.Background()
	zeroSub := publicid.Format(publicid.Account, 0)
	byID := models.OrderKeyByID(publicid.Format(publicid.Order, 7))
	one := uint32(1)
	str := func(v string) *string { return &v }
	price := func(v string) *models.PriceInput {
		p := models.PriceFromDecimal(v)
		return &p
	}
	const (
		zeroSubMsg   = "sub_account_id must be a non-zero \"acc_\" public ID"
		badRequestID = "request_id contains invalid characters; allowed: A-Z a-z 0-9 . _ : / -"
		validation   = orderv1.ErrorCode_ERROR_CODE_VALIDATION_ERROR
	)
	requireServiceRefusals(t, sent, []serviceRefusal{
		{name: "orders.modify sub-account 0 alone", call: func() error {
			_, err := orders.ModifyWith(ctx, nil, ModifyParams{Symbol: "BTC-USDT", Key: byID, SubAccountID: &zeroSub, NewPrice: price("1")})
			return err
		}, msg: zeroSubMsg},
		{name: "orders.modify sub-account 0 and new_price 0", call: func() error {
			_, err := orders.ModifyWith(ctx, nil, ModifyParams{Symbol: "BTC-USDT", Key: byID, SubAccountID: &zeroSub, NewPrice: price("0")})
			return err
		}, code: orderv1.ErrorCode_ERROR_CODE_BAD_PRICE, msg: "new_price must be positive", path: "new_price_ticks", rule: "int64.gt"},
		{name: "orders.create sub-account 0 and qty 0", call: func() error {
			_, err := orders.Create(ctx, models.CreateOrderRequest{SymbolID: &one, Side: "buy", OrderType: "market", Qty: models.QtyFromDecimal("0"), SubAccountID: &zeroSub}, nil)
			return err
		}, msg: zeroSubMsg},
		{name: "orders.preview sub-account 0 and qty 0", call: func() error {
			_, err := orders.Preview(ctx, models.CreateOrderRequest{SymbolID: &one, Side: "buy", OrderType: "market", Qty: models.QtyFromDecimal("0"), SubAccountID: &zeroSub}, nil)
			return err
		}, msg: zeroSubMsg},
		{name: "orders.batch_create sub-account 0 and request_id", call: func() error {
			_, err := orders.BatchCreate(ctx, nil, []models.CreateOrderRequest{{SymbolID: &one, Side: "buy", OrderType: "market", Qty: models.QtyFromDecimal("0.001")}}, &zeroSub, nil, str("a b"))
			return err
		}, code: validation, msg: badRequestID, path: "request_id", rule: "format"},
		{name: "orders.batch_cancel sub-account 0 and request_id", call: func() error {
			_, err := orders.BatchCancel(ctx, nil, []models.BatchCancelItem{{Key: byID}}, &zeroSub, str("a b"))
			return err
		}, code: validation, msg: badRequestID, path: "request_id", rule: "string.pattern"},
		{name: "orders.batch_replace sub-account 0 and item without a patch", call: func() error {
			_, err := orders.BatchReplace(ctx, nil, []models.BatchReplaceItem{{Key: byID}}, "BTC-USDT", &zeroSub, nil)
			return err
		}, code: validation, msg: "each batch item requires new_price, new_qty, new_attached_risk, and/or clear_attached_risk", path: "items[0]", rule: "batch_replace_item.patch_required"},
		{name: "orders.cancel_all sub-account 0 and request_id", call: func() error {
			_, err := orders.CancelAllWith(ctx, nil, CancelAllParams{SubAccountID: &zeroSub, RequestID: str(" r1")})
			return err
		}, code: validation, msg: "request_id must not have surrounding spaces", path: "request_id", rule: "string.pattern"},
		{name: "orders.cancel_all sub-account 0 alone, with a market", call: func() error {
			_, err := orders.CancelAllWith(ctx, nil, CancelAllParams{SubAccountID: &zeroSub, Symbol: str("BTC-USDT")})
			return err
		}, msg: zeroSubMsg},
		{name: "orders.cancel_all_after sub-account 0 and request_id", call: func() error {
			_, err := orders.CancelAllAfterWith(ctx, nil, CancelAllAfterParams{TimeoutSec: 30, SubAccountID: &zeroSub, RequestID: str("a b")})
			return err
		}, code: validation, msg: badRequestID, path: "request_id", rule: "string.pattern"},
		{name: "triggers.cancel_all sub-account 0 and request_id", call: func() error {
			_, err := triggers.CancelAll(ctx, nil, CancelAllTriggersParams{SubAccountID: &zeroSub, RequestID: str("")})
			return err
		}, code: validation, msg: "request_id must be 1 to 64 characters", path: "request_id", rule: "string.min_len"},
		{name: "triggers.create sub-account 0 and qty 0", call: func() error {
			_, err := triggers.Create(ctx, nil, "BTC-USDT", "stop_loss", price("60000"), "sell", models.QtyFromDecimal("0"), "market", nil, "", "", &zeroSub, nil, false, codecs.CreateTriggerOptions{})
			return err
		}, code: orderv1.ErrorCode_ERROR_CODE_TRIGGER_QTY_INVALID, msg: "qty must be positive"},
		{name: "triggers.create_oco sub-account 0 and qty 0", call: func() error {
			_, err := triggers.CreateOco(ctx, nil, models.CreateOcoInput{
				Symbol: "BTC-USDT", Side: "sell", Qty: models.QtyFromDecimal("0"),
				TakeProfit: models.RiskLegInput{TriggerPrice: models.PriceFromDecimal("70000")},
				StopLoss:   models.RiskLegInput{TriggerPrice: models.PriceFromDecimal("50000")},
			}, &zeroSub)
			return err
		}, code: orderv1.ErrorCode_ERROR_CODE_TRIGGER_QTY_INVALID, msg: "qty must be positive", path: "oco.qty_scaled", rule: "int64.gt"},
		{name: "triggers.modify sub-account 0 and trigger price 0", call: func() error {
			_, err := triggers.Modify(ctx, nil, publicid.Format(publicid.Trigger, 2), &zeroSub, nil, nil, codecs.ModifyTriggerOptions{TriggerPrice: price("0")})
			return err
		}, code: orderv1.ErrorCode_ERROR_CODE_TRIGGER_PRICE_INVALID, msg: "trigger_price must be positive", path: "trigger_price_ticks", rule: "int64.gt"},
		{name: "triggers.modify sub-account 0 and nothing to change", call: func() error {
			_, err := triggers.Modify(ctx, nil, publicid.Format(publicid.Trigger, 2), &zeroSub, nil, nil, codecs.ModifyTriggerOptions{})
			return err
		}, msg: zeroSubMsg},
		{name: "triggers.cancel sub-account 0 and trigger_id 0", call: func() error {
			_, err := triggers.Cancel(ctx, nil, publicid.Format(publicid.Trigger, 0), &zeroSub)
			return err
		}, code: validation, msg: "trigger_id must be a non-zero \"trg_\" public ID", path: "trigger_id", rule: "fixed64.gt"},
	})
}

// The API authorizes the sub-account before it looks up the pair: a
// sub-account of 0 is refused before a symbol name the catalogs don't list,
// or a pair whose scale is unknown, and nothing is sent.
func TestServiceSubAccountZeroIsRefusedBeforeTheSymbol(t *testing.T) {
	orders, triggers, sent := newUnreachableServices(t)
	ctx := context.Background()
	zeroSub := publicid.Format(publicid.Account, 0)
	doge := "DOGE-USDT"
	byID := models.OrderKeyByID(publicid.Format(publicid.Order, 7))
	price := func(v string) *models.PriceInput {
		p := models.PriceFromDecimal(v)
		return &p
	}
	legs := func(in models.CreateOcoInput) models.CreateOcoInput {
		in.TakeProfit = models.RiskLegInput{TriggerPrice: models.PriceFromDecimal("70000")}
		in.StopLoss = models.RiskLegInput{TriggerPrice: models.PriceFromDecimal("50000")}
		return in
	}
	const zeroSubMsg = "sub_account_id must be a non-zero \"acc_\" public ID"
	requireServiceRefusals(t, sent, []serviceRefusal{
		{name: "orders.preview sub-account 0 and unknown symbol", call: func() error {
			_, err := orders.Preview(ctx, models.CreateOrderRequest{Symbol: &doge, Side: "buy", OrderType: "market", Qty: models.QtyFromDecimal("0.001"), SubAccountID: &zeroSub}, nil)
			return err
		}, msg: zeroSubMsg},
		{name: "orders.modify sub-account 0 and unknown symbol", call: func() error {
			_, err := orders.ModifyWith(ctx, nil, ModifyParams{Symbol: doge, Key: byID, SubAccountID: &zeroSub, NewPrice: price("1")})
			return err
		}, msg: zeroSubMsg},
		{name: "orders.batch_create sub-account 0 and item unknown symbol", call: func() error {
			_, err := orders.BatchCreate(ctx, nil, []models.CreateOrderRequest{{Symbol: &doge, Side: "buy", OrderType: "market", Qty: models.QtyFromDecimal("0.001")}}, &zeroSub, nil, nil)
			return err
		}, msg: zeroSubMsg},
		{name: "orders.batch_replace sub-account 0 and unknown symbol", call: func() error {
			_, err := orders.BatchReplace(ctx, nil, []models.BatchReplaceItem{{Key: byID, NewPrice: price("1")}}, doge, &zeroSub, nil)
			return err
		}, msg: zeroSubMsg},
		{name: "triggers.create sub-account 0 and unknown symbol", call: func() error {
			_, err := triggers.Create(ctx, nil, doge, "stop_loss", price("60000"), "sell", models.QtyFromDecimal("0.001"), "market", nil, "", "", &zeroSub, nil, false, codecs.CreateTriggerOptions{})
			return err
		}, msg: zeroSubMsg},
		{name: "triggers.create_oco sub-account 0 and unknown symbol", call: func() error {
			_, err := triggers.CreateOco(ctx, nil, legs(models.CreateOcoInput{Symbol: doge, Side: "sell", Qty: models.QtyFromDecimal("0.001")}), &zeroSub)
			return err
		}, msg: zeroSubMsg},
		{name: "triggers.modify sub-account 0 and unknown symbol", call: func() error {
			_, err := triggers.Modify(ctx, nil, publicid.Format(publicid.Trigger, 2), &zeroSub, &doge, nil, codecs.ModifyTriggerOptions{TriggerPrice: price("1")})
			return err
		}, msg: zeroSubMsg},
	})
}
