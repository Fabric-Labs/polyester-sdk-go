package services

import (
	"context"
	"net/http"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"connectrpc.com/connect"
	"github.com/Fabric-Labs/polyester-sdk-go/auth"
	"github.com/Fabric-Labs/polyester-sdk-go/catalogs"
	sdkerrors "github.com/Fabric-Labs/polyester-sdk-go/errors"
	orderv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/orders/v1"
	"github.com/Fabric-Labs/polyester-sdk-go/gen/orders/v1/ordersv1connect"
	"github.com/Fabric-Labs/polyester-sdk-go/internal/hardening"
	"github.com/Fabric-Labs/polyester-sdk-go/models"
	"github.com/Fabric-Labs/polyester-sdk-go/publicid"
	"github.com/Fabric-Labs/polyester-sdk-go/transport"
)

// perItemHandler records the batch requests it receives and answers the
// first item admitted and the second rejected with refusal, as the API
// answers an item's own mistake.
type perItemHandler struct {
	ordersv1connect.UnimplementedOrdersServiceHandler
	mu      sync.Mutex
	refusal *orderv1.ErrorDetail
	create  []*orderv1.BatchCreateOrdersRequest
	replace []*orderv1.BatchReplaceOrdersRequest
}

func (h *perItemHandler) BatchCreateOrders(_ context.Context, r *connect.Request[orderv1.BatchCreateOrdersRequest]) (*connect.Response[orderv1.BatchCreateOrdersResponse], error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.create = append(h.create, r.Msg)
	results := make([]*orderv1.BatchCreateResultItem, len(r.Msg.GetItems()))
	for i, item := range r.Msg.GetItems() {
		results[i] = &orderv1.BatchCreateResultItem{ClientOrderId: item.GetClientOrderId(), Outcome: &orderv1.BatchCreateResultItem_Accepted{Accepted: &orderv1.BatchCreateAccepted{OrderId: uint64(41 + i)}}}
	}
	results[1].Outcome = &orderv1.BatchCreateResultItem_Rejected{Rejected: &orderv1.BatchCreateRejected{Error: h.refusal}}
	return connect.NewResponse(&orderv1.BatchCreateOrdersResponse{Results: results, AcceptedCount: uint32(len(results) - 1), RejectedCount: 1}), nil
}

func (h *perItemHandler) BatchReplaceOrders(_ context.Context, r *connect.Request[orderv1.BatchReplaceOrdersRequest]) (*connect.Response[orderv1.BatchReplaceOrdersResponse], error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.replace = append(h.replace, r.Msg)
	return connect.NewResponse(&orderv1.BatchReplaceOrdersResponse{
		BatchRequestId: 9,
		Status:         orderv1.BatchReplaceAdmissionStatus_BATCH_REPLACE_ADMISSION_STATUS_PARTIALLY_ADMITTED,
		Results: []*orderv1.BatchReplaceAdmissionItem{
			{ItemIndex: 0, Status: orderv1.BatchReplaceItemAdmissionStatus_BATCH_REPLACE_ITEM_ADMISSION_STATUS_ADMITTED, OldOrderId: 42, ReplacementOrderId: 43, ActionTaken: orderv1.ModifyActionTaken_REPLACED},
			{ItemIndex: 1, Status: orderv1.BatchReplaceItemAdmissionStatus_BATCH_REPLACE_ITEM_ADMISSION_STATUS_REJECTED, OldOrderId: 44, Code: strings.TrimPrefix(h.refusal.GetCode().String(), "ERROR_CODE_"), Error: h.refusal},
		},
		AcceptedCount: 1,
		RejectedCount: 1,
	}), nil
}

func newPerItemService(t *testing.T, h *perItemHandler) *OrdersService {
	t.Helper()
	mux := http.NewServeMux()
	path, handler := ordersv1connect.NewOrdersServiceHandler(h)
	mux.Handle(path, handler)
	srv := hardening.NewTestServer(mux)
	t.Cleanup(srv.Close)
	creds, err := auth.LoadCredentials("ak_test", auth.GenerateEd25519Keypair().SecretKeyHex.Reveal(), false)
	if err != nil {
		t.Fatal(err)
	}
	cfg := transport.DefaultConfig()
	cfg.APIURL = srv.URL
	cats := catalogs.NewManager()
	if err := cats.HydrateSpotConfig(map[string]any{"pairs": []any{map[string]any{
		"symbol": "BTC-USDT", "symbol_id": float64(1), "base_quantity_scale": float64(8), "quote_quantity_scale": float64(6),
	}}}); err != nil {
		t.Fatal(err)
	}
	return NewOrdersService(transport.NewFactory(cfg, creds, nil), cats, nil, nil, nil, nil, nil)
}

// itemRefusal is the API's answer to an item's own mistake: its code and,
// when the API names a field, the violation at order.<field>. A refusal the
// account cell makes (a sell's 10000 bps cap, a duplicate client order ID)
// names none: path is empty for it.
func itemRefusal(code orderv1.ErrorCode, path, rule string) *orderv1.ErrorDetail {
	detail := &orderv1.ErrorDetail{Code: code}
	if path != "" {
		detail.Violations = []*orderv1.FieldViolation{{FieldPath: path, RuleId: rule, Message: "refused by the API"}}
	}
	return detail
}

func validItem() models.CreateOrderRequest {
	symbolID := uint32(1)
	price := models.PriceFromDecimal("100")
	return models.CreateOrderRequest{SymbolID: &symbolID, Side: "buy", OrderType: "limit", Price: &price, Qty: models.QtyFromDecimal("0.001")}
}

// A batch create item whose own mistake the API answers on the item is sent
// with the valid one: Results carries the API's rejection as it came, and the
// valid item is placed.
func TestBatchCreateSendsAnItemsOwnMistakeForTheAPIToAnswer(t *testing.T) {
	trailing := func(item *models.CreateOrderRequest) {
		item.Side = "sell"
		item.AttachedRisk = &models.AttachedRiskInput{TrailingStop: &models.TrailingStopInput{DistanceBps: ptr(int32(100))}}
	}
	for _, tc := range []struct {
		name    string
		mistake func(*models.CreateOrderRequest)
		refusal *orderv1.ErrorDetail
		sent    func(*orderv1.OrderIntent) bool
	}{
		{"symbol_id 0", func(i *models.CreateOrderRequest) {
			i.SymbolID = ptr(uint32(0))
			i.Qty = models.QtyFromScaledInt(100000)
		},
			itemRefusal(orderv1.ErrorCode_ERROR_CODE_VALIDATION_ERROR, "order.symbol_id", "required"),
			func(o *orderv1.OrderIntent) bool { return o.GetSymbolId() == 0 && o.GetBaseQtyScaled() == 100000 }},
		{"no side", func(i *models.CreateOrderRequest) { i.Side = "" },
			itemRefusal(orderv1.ErrorCode_ERROR_CODE_VALIDATION_ERROR, "order.side", "defined"),
			func(o *orderv1.OrderIntent) bool { return o.GetSide() == orderv1.Side_SIDE_UNSPECIFIED }},
		{"no sizing", func(i *models.CreateOrderRequest) { i.Qty = models.QtyInput{} },
			itemRefusal(orderv1.ErrorCode_ERROR_CODE_VALIDATION_ERROR, "order.sizing", "required"),
			func(o *orderv1.OrderIntent) bool { return o.GetSizing() == nil }},
		{"no order type", func(i *models.CreateOrderRequest) { i.OrderType = ""; i.Price = nil },
			itemRefusal(orderv1.ErrorCode_ERROR_CODE_VALIDATION_ERROR, "order.execution", "required"),
			func(o *orderv1.OrderIntent) bool { return o.GetExecution() == nil }},
		{"qty 0", func(i *models.CreateOrderRequest) { i.Qty = models.QtyFromDecimal("0") },
			itemRefusal(orderv1.ErrorCode_ERROR_CODE_BAD_QTY, "order.base_qty_scaled", "positive"),
			func(o *orderv1.OrderIntent) bool {
				_, ok := o.GetSizing().(*orderv1.OrderIntent_BaseQtyScaled)
				return ok && o.GetBaseQtyScaled() == 0
			}},
		{"price 0", func(i *models.CreateOrderRequest) { i.Price = ptr(models.PriceFromDecimal("0")) },
			itemRefusal(orderv1.ErrorCode_ERROR_CODE_BAD_PRICE, "order.limit_gtc.price_ticks", "positive"),
			func(o *orderv1.OrderIntent) bool {
				return o.GetLimitGtc() != nil && o.GetLimitGtc().GetPriceTicks() == 0
			}},
		{"limit without price", func(i *models.CreateOrderRequest) { i.Price = nil },
			itemRefusal(orderv1.ErrorCode_ERROR_CODE_BAD_PRICE, "order.limit_gtc.price_ticks", "positive"),
			func(o *orderv1.OrderIntent) bool {
				return o.GetLimitGtc() != nil && o.GetLimitGtc().GetPriceTicks() == 0
			}},
		{"quote budget on a sell", func(i *models.CreateOrderRequest) {
			i.Side, i.OrderType, i.Price, i.Qty = "sell", "market", nil, models.QtyInput{}
			i.MaxQuoteDebitScaled = models.QtyFromQuoteScaled(16000, 6)
		}, itemRefusal(orderv1.ErrorCode_ERROR_CODE_VALIDATION_ERROR, "order.max_quote_debit_scaled", "buy_only"),
			func(o *orderv1.OrderIntent) bool {
				return o.GetSide() == orderv1.Side_SELL && o.GetMaxQuoteDebitScaled() == 16000
			}},
		{"quote proceeds on a buy", func(i *models.CreateOrderRequest) {
			i.OrderType, i.Price, i.Qty = "market", nil, models.QtyInput{}
			i.QuoteProceedsScaled = models.QtyFromQuoteScaled(16000, 6)
		}, itemRefusal(orderv1.ErrorCode_ERROR_CODE_VALIDATION_ERROR, "order.quote_proceeds_scaled", "sell_only"),
			func(o *orderv1.OrderIntent) bool {
				return o.GetSide() == orderv1.Side_BUY && o.GetQuoteProceedsScaled() == 16000
			}},
		{"quote budget on a resting limit", func(i *models.CreateOrderRequest) {
			i.Qty = models.QtyInput{}
			i.MaxQuoteDebitScaled = models.QtyFromQuoteScaled(16000, 6)
		}, itemRefusal(orderv1.ErrorCode_ERROR_CODE_VALIDATION_ERROR, "order.max_quote_debit_scaled", "ioc_only"),
			func(o *orderv1.OrderIntent) bool {
				return o.GetLimitGtc() != nil && o.GetMaxQuoteDebitScaled() == 16000
			}},
		{"base fee on a sell", func(i *models.CreateOrderRequest) { i.Side = "sell"; i.FeeAsset = ptr("base") },
			itemRefusal(orderv1.ErrorCode_ERROR_CODE_FEE_ASSET_NOT_ALLOWED, "order.fee_asset", "sell_quote_only"),
			func(o *orderv1.OrderIntent) bool { return o.GetFeeAsset() == orderv1.FeeAsset_BASE }},
		{"GTD without expiry", func(i *models.CreateOrderRequest) { i.TIF = ptr("gtd") },
			itemRefusal(orderv1.ErrorCode_ERROR_CODE_VALIDATION_ERROR, "order.limit_gtd.expire_at", "timestamp"),
			func(o *orderv1.OrderIntent) bool {
				return o.GetLimitGtd() != nil && o.GetLimitGtd().GetExpireAt() == nil
			}},
		{"GTD beyond 30 days", func(i *models.CreateOrderRequest) {
			i.TIF = ptr("gtd")
			i.ExpiresAt = ptr(time.Now().Add(60 * 24 * time.Hour).UTC().Format(time.RFC3339))
		}, itemRefusal(orderv1.ErrorCode_ERROR_CODE_VALIDATION_ERROR, "order.limit_gtd.expire_at", "range"),
			func(o *orderv1.OrderIntent) bool {
				return o.GetLimitGtd().GetExpireAt().AsTime().After(time.Now().Add(59 * 24 * time.Hour))
			}},
		{"peg on a market order", func(i *models.CreateOrderRequest) {
			i.OrderType, i.Price = "market", nil
			i.Peg = &models.OrderPeg{Reference: "best_bid"}
		}, itemRefusal(orderv1.ErrorCode_ERROR_CODE_INVALID_PEG, "order.peg", "combination"),
			func(o *orderv1.OrderIntent) bool {
				return o.GetMarketIoc() != nil && o.GetPeg().GetReference() == orderv1.PegReference_BEST_BID
			}},
		{"market slippage of 0 ticks", func(i *models.CreateOrderRequest) {
			i.OrderType, i.Price = "market", nil
			i.MaxSlippageTicks = ptr(int64(0))
		}, itemRefusal(orderv1.ErrorCode_ERROR_CODE_MAX_SLIPPAGE_INVALID, "order.market_ioc.max_slippage_ticks", "positive"),
			func(o *orderv1.OrderIntent) bool {
				_, ok := o.GetMarketIoc().GetMaxSlippage().(*orderv1.MarketIoc_MaxSlippageTicks)
				return ok
			}},
		{"a sell's market slippage of 10000 bps", func(i *models.CreateOrderRequest) {
			i.Side, i.OrderType, i.Price = "sell", "market", nil
			i.MaxSlippageBps = ptr(int32(10000))
		}, itemRefusal(orderv1.ErrorCode_ERROR_CODE_MAX_SLIPPAGE_INVALID, "", ""),
			func(o *orderv1.OrderIntent) bool { return o.GetMarketIoc().GetMaxSlippageBps() == 10000 }},
		{"take-profit trigger price 0", func(i *models.CreateOrderRequest) {
			i.AttachedRisk = &models.AttachedRiskInput{TakeProfit: &models.RiskLegInput{TriggerPrice: models.PriceFromDecimal("0")}}
		}, itemRefusal(orderv1.ErrorCode_ERROR_CODE_TRIGGER_PRICE_INVALID, "order.attached_risk.take_profit.trigger_price_ticks", "positive"),
			func(o *orderv1.OrderIntent) bool { return o.GetAttachedRisk().GetTakeProfit() != nil }},
		{"oco without a stop", func(i *models.CreateOrderRequest) {
			i.AttachedRisk = &models.AttachedRiskInput{OCO: true, TakeProfit: &models.RiskLegInput{TriggerPrice: models.PriceFromDecimal("120")}}
		}, itemRefusal(orderv1.ErrorCode_ERROR_CODE_VALIDATION_ERROR, "order.attached_risk.oco", "oco_legs"),
			func(o *orderv1.OrderIntent) bool { return o.GetAttachedRisk().GetOco() }},
		{"trailing stop with no distance", func(i *models.CreateOrderRequest) {
			i.AttachedRisk = &models.AttachedRiskInput{TrailingStop: &models.TrailingStopInput{}}
		}, itemRefusal(orderv1.ErrorCode_ERROR_CODE_TRAILING_DISTANCE_INVALID, "order.attached_risk.trailing_stop.trailing_distance", "required"),
			func(o *orderv1.OrderIntent) bool {
				return o.GetAttachedRisk().GetTrailingStop() != nil && o.GetAttachedRisk().GetTrailingStop().GetTrailingDistance() == nil
			}},
		{"a sell's trailing stop without a maximum", trailing,
			itemRefusal(orderv1.ErrorCode_ERROR_CODE_TRIGGER_BUY_REQUIRES_LIMIT, "order.attached_risk.trailing_stop.limit_price_ticks", "buy_required"),
			func(o *orderv1.OrderIntent) bool {
				return o.GetAttachedRisk().GetTrailingStop().GetLimitPriceTicks() == 0
			}},
		{"client order ID with a space", func(i *models.CreateOrderRequest) { i.ClientOrderID = ptr("bad id") },
			itemRefusal(orderv1.ErrorCode_ERROR_CODE_VALIDATION_ERROR, "order.client_order_id", "format"),
			func(o *orderv1.OrderIntent) bool { return o.GetClientOrderId() == "bad id" }},
		{"client order ID over 36 characters", func(i *models.CreateOrderRequest) { i.ClientOrderID = ptr(strings.Repeat("a", 37)) },
			itemRefusal(orderv1.ErrorCode_ERROR_CODE_VALIDATION_ERROR, "order.client_order_id", "format"),
			func(o *orderv1.OrderIntent) bool { return o.GetClientOrderId() == strings.Repeat("a", 37) }},
		{"client order ID with the trigger prefix", func(i *models.CreateOrderRequest) { i.ClientOrderID = ptr("trg:mine") },
			itemRefusal(orderv1.ErrorCode_ERROR_CODE_INVALID_CLIENT_ORDER_ID, "order.client_order_id", "reserved_prefix"),
			func(o *orderv1.OrderIntent) bool { return o.GetClientOrderId() == "trg:mine" }},
		{"client order ID with the liquidation prefix", func(i *models.CreateOrderRequest) { i.ClientOrderID = ptr("liq:mine") },
			itemRefusal(orderv1.ErrorCode_ERROR_CODE_INVALID_CLIENT_ORDER_ID, "order.client_order_id", "reserved_prefix"),
			func(o *orderv1.OrderIntent) bool { return o.GetClientOrderId() == "liq:mine" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := &perItemHandler{refusal: tc.refusal}
			service := newPerItemService(t, h)
			bad := validItem()
			tc.mistake(&bad)
			result, err := service.BatchCreate(context.Background(), nil, []models.CreateOrderRequest{validItem(), bad}, nil, nil, nil)
			if err != nil {
				t.Fatalf("the batch was refused before sending: %v", err)
			}
			if len(h.create) != 1 || len(h.create[0].GetItems()) != 2 {
				t.Fatalf("requests %v, want one with both items", h.create)
			}
			if sent := h.create[0].GetItems()[1]; !tc.sent(sent) {
				t.Fatalf("the item went out as %v", sent)
			}
			if result.AcceptedCount != 1 || result.RejectedCount != 1 || result.Results[0].Status != "accepted" {
				t.Fatalf("result %+v, want the valid item accepted", result)
			}
			rejected := result.Results[1]
			if rejected.Status != "rejected" || rejected.Code != tc.refusal.GetCode().String() {
				t.Fatalf("item 1 = %+v, want rejected with %s", rejected, tc.refusal.GetCode())
			}
			if want := apiViolations(tc.refusal); !sameViolations(rejected.Violations, want) {
				t.Fatalf("violations %+v, want the API's %+v", rejected.Violations, want)
			}
		})
	}
}

// apiViolations is the public form of the violations the API answered.
func apiViolations(detail *orderv1.ErrorDetail) []sdkerrors.FieldViolation {
	var out []sdkerrors.FieldViolation
	for _, v := range detail.GetViolations() {
		out = append(out, sdkerrors.FieldViolation{FieldPath: v.GetFieldPath(), RuleID: v.GetRuleId(), Message: v.GetMessage()})
	}
	return out
}

// sameViolations compares violations, reading nil and empty alike.
func sameViolations(got, want []sdkerrors.FieldViolation) bool {
	if len(got) == 0 && len(want) == 0 {
		return true
	}
	return reflect.DeepEqual(got, want)
}

// Two items with one client order ID are both sent: the API rejects the
// later one alone, and the first is placed.
func TestBatchCreateSendsADuplicateClientOrderIDForTheAPIToAnswer(t *testing.T) {
	h := &perItemHandler{refusal: itemRefusal(orderv1.ErrorCode_ERROR_CODE_CONFLICT_DUPLICATE_CLIENT_ORDER_ID, "", "")}
	service := newPerItemService(t, h)
	first, second := validItem(), validItem()
	first.ClientOrderID, second.ClientOrderID = ptr("twice"), ptr("twice")
	result, err := service.BatchCreate(context.Background(), nil, []models.CreateOrderRequest{first, second}, nil, nil, nil)
	if err != nil {
		t.Fatalf("the batch was refused before sending: %v", err)
	}
	if len(h.create) != 1 || len(h.create[0].GetItems()) != 2 {
		t.Fatalf("requests %v, want one with both items", h.create)
	}
	for i, item := range h.create[0].GetItems() {
		if item.GetClientOrderId() != "twice" {
			t.Fatalf("item %d went out as %v", i, item)
		}
	}
	if result.Results[0].Status != "accepted" || result.Results[0].OrderID != publicid.Format(publicid.Order, 41) {
		t.Fatalf("item 0 = %+v, want accepted", result.Results[0])
	}
	if got := result.Results[1]; got.Status != "rejected" || got.Code != "ERROR_CODE_CONFLICT_DUPLICATE_CLIENT_ORDER_ID" || len(got.Violations) != 0 {
		t.Fatalf("item 1 = %+v, want rejected as a duplicate", got)
	}
}

// What can't be put on the wire as the caller wrote it is still refused
// before sending, for the whole batch, under the item's index.
func TestBatchCreateStillRefusesWhatCannotBeSent(t *testing.T) {
	for _, tc := range []struct {
		name    string
		mistake func(*models.CreateOrderRequest)
		want    string
	}{
		{"an unknown side", func(i *models.CreateOrderRequest) { i.Side = "long" }, "side must be"},
		{"an unknown order type", func(i *models.CreateOrderRequest) { i.OrderType = "stop" }, "order_type must be"},
		{"an unknown time in force", func(i *models.CreateOrderRequest) { i.TIF = ptr("day") }, "tif must be"},
		{"two sizings", func(i *models.CreateOrderRequest) {
			i.OrderType, i.Price = "market", nil
			i.MaxQuoteDebitScaled = models.QtyFromQuoteScaled(16000, 6)
		}, "exactly one of qty"},
		{"a malformed quantity", func(i *models.CreateOrderRequest) { i.Qty = models.QtyFromDecimal("1e3") }, "qty"},
		{"a quantity finer than its scale", func(i *models.CreateOrderRequest) { i.Qty = models.QtyFromDecimal("0.000000001") }, "qty"},
		{"a price on a market order", func(i *models.CreateOrderRequest) { i.OrderType = "market" }, "price is not valid for market orders"},
		{"an execution field without an order type", func(i *models.CreateOrderRequest) { i.OrderType = "" }, "requires order_type"},
		{"a malformed expiry", func(i *models.CreateOrderRequest) { i.TIF = ptr("gtd"); i.ExpiresAt = ptr("tomorrow") }, "RFC3339"},
		{"both stop legs", func(i *models.CreateOrderRequest) {
			i.AttachedRisk = &models.AttachedRiskInput{
				StopLoss:     &models.RiskLegInput{TriggerPrice: models.PriceFromDecimal("90")},
				TrailingStop: &models.TrailingStopInput{DistanceBps: ptr(int32(100))},
			}
		}, "at most one of stop_loss or trailing_stop"},
		// The wire would read these as no risk and no activation price.
		{"an attached risk with no leg", func(i *models.CreateOrderRequest) { i.AttachedRisk = &models.AttachedRiskInput{} }, "requires take_profit and/or a stop leg"},
		{"an activation price of 0", func(i *models.CreateOrderRequest) {
			i.Side = "sell"
			i.AttachedRisk = &models.AttachedRiskInput{TrailingStop: &models.TrailingStopInput{
				DistanceBps: ptr(int32(100)), ActivationPrice: ptr(models.PriceFromDecimal("0")), LimitPrice: ptr(models.PriceFromDecimal("120")),
			}}
		}, "activation_price must be positive"},
		{"a client order ID that is no UTF-8", func(i *models.CreateOrderRequest) { i.ClientOrderID = ptr("bad\xff") }, "client_order_id"},
		{"an item sub-account", func(i *models.CreateOrderRequest) { i.SubAccountID = ptr("x") }, "sub_account_id is unsupported"},
		{"an unknown symbol", func(i *models.CreateOrderRequest) { i.SymbolID = nil; i.Symbol = ptr("DOGE-XYZ") }, "Unknown symbol"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := &perItemHandler{refusal: itemRefusal(orderv1.ErrorCode_ERROR_CODE_VALIDATION_ERROR, "order", "required")}
			service := newPerItemService(t, h)
			bad := validItem()
			tc.mistake(&bad)
			_, err := service.BatchCreate(context.Background(), nil, []models.CreateOrderRequest{validItem(), bad}, nil, nil, nil)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error %v, want a refusal naming %q", err, tc.want)
			}
			if len(h.create) != 0 {
				t.Fatalf("sent %v, want nothing", h.create)
			}
		})
	}
}

// A batch replace item's trailing stop with no distance, or with a 10000 bps
// slippage cap, is sent: the API, which knows the order's side, answers it on
// the item.
func TestBatchReplaceSendsATrailingStopTheAPIAnswersPerItem(t *testing.T) {
	for _, tc := range []struct {
		name     string
		trailing models.TrailingStopInput
		refusal  *orderv1.ErrorDetail
		sent     func(*orderv1.TrailingStopPolicy) bool
	}{
		// A batch replace item's violation names the item's own field.
		{"no distance", models.TrailingStopInput{},
			itemRefusal(orderv1.ErrorCode_ERROR_CODE_TRAILING_DISTANCE_INVALID, "new_attached_risk.trailing_stop.trailing_distance", "required"),
			func(p *orderv1.TrailingStopPolicy) bool { return p.GetTrailingDistance() == nil }},
		{"a 10000 bps slippage cap", models.TrailingStopInput{DistanceBps: ptr(int32(100)), MaxSlippageBps: ptr(int32(10000))},
			itemRefusal(orderv1.ErrorCode_ERROR_CODE_MAX_SLIPPAGE_INVALID, "", ""),
			func(p *orderv1.TrailingStopPolicy) bool { return p.GetMaxSlippageBps() == 10000 }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := &perItemHandler{refusal: tc.refusal}
			service := newPerItemService(t, h)
			price := models.PriceFromDecimal("101")
			trailing := tc.trailing
			result, err := service.BatchReplace(context.Background(), nil, []models.BatchReplaceItem{
				{Key: models.OrderKeyByID(publicid.Format(publicid.Order, 42)), NewPrice: &price},
				{Key: models.OrderKeyByID(publicid.Format(publicid.Order, 44)), NewAttachedRisk: &models.AttachedRiskInput{TrailingStop: &trailing}},
			}, "BTC-USDT", nil, nil)
			if err != nil {
				t.Fatalf("the batch was refused before sending: %v", err)
			}
			if len(h.replace) != 1 || len(h.replace[0].GetItems()) != 2 {
				t.Fatalf("requests %v, want one with both items", h.replace)
			}
			if sent := h.replace[0].GetItems()[1].GetNewAttachedRisk().GetTrailingStop(); sent == nil || !tc.sent(sent) {
				t.Fatalf("the trailing stop went out as %v", sent)
			}
			rejected := result.Results[1]
			if rejected.Status != "rejected" || rejected.Code != tc.refusal.GetCode().String() || !sameViolations(rejected.Violations, apiViolations(tc.refusal)) {
				t.Fatalf("item 1 = %+v, want the API's rejection", rejected)
			}
		})
	}
}
