package services

import (
	"context"
	"errors"
	"net/http"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"connectrpc.com/connect"
	"github.com/Fabric-Labs/polyester-sdk-go/auth"
	"github.com/Fabric-Labs/polyester-sdk-go/catalogs"
	"github.com/Fabric-Labs/polyester-sdk-go/codecs"
	sdkerrors "github.com/Fabric-Labs/polyester-sdk-go/errors"
	orderv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/orders/v1"
	"github.com/Fabric-Labs/polyester-sdk-go/gen/orders/v1/ordersv1connect"
	"github.com/Fabric-Labs/polyester-sdk-go/internal/hardening"
	"github.com/Fabric-Labs/polyester-sdk-go/models"
	"github.com/Fabric-Labs/polyester-sdk-go/publicid"
	"github.com/Fabric-Labs/polyester-sdk-go/transport"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"
)

// orderListHandler records the order list requests and answers each with its
// scripted reply or error. pages answers ListOrderLists by page token.
type orderListHandler struct {
	ordersv1connect.UnimplementedOrdersServiceHandler
	ordersv1connect.UnimplementedOrdersReadServiceHandler
	mu          sync.Mutex
	creates     []*orderv1.CreateOrderListRequest
	cancels     []*orderv1.CancelOrderListRequest
	gets        []*orderv1.GetOrderListRequest
	lists       []*orderv1.ListOrderListsRequest
	writeErr    error
	getErr      error
	unavailable int
	createResp  *orderv1.CreateOrderListResponse
	cancelResp  *orderv1.CancelOrderListResponse
	list        *orderv1.OrderList
	pages       map[string]*orderv1.ListOrderListsResponse
}

func (h *orderListHandler) CreateOrderList(_ context.Context, req *connect.Request[orderv1.CreateOrderListRequest]) (*connect.Response[orderv1.CreateOrderListResponse], error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.creates = append(h.creates, req.Msg)
	if h.writeErr != nil {
		return nil, h.writeErr
	}
	if h.createResp != nil {
		return connect.NewResponse(h.createResp), nil
	}
	return connect.NewResponse(&orderv1.CreateOrderListResponse{
		OrderListId: 501, ClientListId: req.Msg.GetClientListId(), SymbolId: req.Msg.GetSymbolId(),
		WorkingOrderId: 601, AcceptedAtTsNs: 1_700_000_000_000_000_123,
	}), nil
}

func (h *orderListHandler) CancelOrderList(_ context.Context, req *connect.Request[orderv1.CancelOrderListRequest]) (*connect.Response[orderv1.CancelOrderListResponse], error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.cancels = append(h.cancels, req.Msg)
	if h.writeErr != nil {
		return nil, h.writeErr
	}
	return connect.NewResponse(h.cancelResp), nil
}

func (h *orderListHandler) GetOrderList(_ context.Context, req *connect.Request[orderv1.GetOrderListRequest]) (*connect.Response[orderv1.GetOrderListResponse], error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.gets = append(h.gets, req.Msg)
	if h.unavailable > 0 {
		h.unavailable--
		return nil, catchingUp()
	}
	if h.getErr != nil {
		return nil, h.getErr
	}
	return connect.NewResponse(&orderv1.GetOrderListResponse{OrderList: h.list}), nil
}

func (h *orderListHandler) ListOrderLists(_ context.Context, req *connect.Request[orderv1.ListOrderListsRequest]) (*connect.Response[orderv1.ListOrderListsResponse], error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.lists = append(h.lists, req.Msg)
	page, ok := h.pages[req.Msg.GetPageToken()]
	if !ok {
		return nil, connect.NewError(connect.CodeInvalidArgument, errors.New("unknown page token"))
	}
	return connect.NewResponse(page), nil
}

// newOrderListService serves handler, with BTC-USDT (symbol_id 5, base
// quantity scale 8) in the catalogs.
func newOrderListService(t *testing.T, handler *orderListHandler) *OrdersService {
	t.Helper()
	mux := http.NewServeMux()
	path, h := ordersv1connect.NewOrdersServiceHandler(handler)
	mux.Handle(path, h)
	readPath, readH := ordersv1connect.NewOrdersReadServiceHandler(handler)
	mux.Handle(readPath, readH)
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
		"symbol": "BTC-USDT", "symbol_id": float64(5), "base_quantity_scale": float64(8),
	}}}); err != nil {
		t.Fatal(err)
	}
	return NewOrdersService(transport.NewFactory(cfg, creds, nil), cats, nil, nil, nil, nil, nil)
}

func orderListRefusal(code connect.Code, refusal orderv1.ErrorCode) error {
	err := connect.NewError(code, errors.New("refused"))
	if detail, detailErr := connect.NewErrorDetail(&orderv1.ErrorDetail{Code: refusal}); detailErr == nil {
		err.AddDetail(detail)
	}
	return err
}

func strPtr(v string) *string { return &v }

// qtyText formats a quantity read at its pair's scale.
func qtyText(t *testing.T, q models.QtyScaled) string {
	t.Helper()
	text, err := q.Format()
	if err != nil {
		t.Fatalf("format %v: %v", q, err)
	}
	return text
}

// otoList is a buy working order at 60000 and a sell pending order at 65000.
func otoList(clientListID *string) models.CreateOrderListInput {
	return models.CreateOrderListInput{
		Symbol:       strPtr("BTC-USDT"),
		ClientListID: clientListID,
		Working: models.OrderListLimitInput{
			Side: "buy", Qty: models.QtyFromDecimal("0.25"), Price: models.PriceFromDecimal("60000"),
			PostOnly: true, FeeAsset: strPtr("base"),
		},
		PendingOrder: &models.OrderListLimitInput{
			Side: "sell", Qty: models.QtyFromDecimal("0.25"), Price: models.PriceFromDecimal("65000"),
		},
		SelfTradePreventionMode: strPtr("expire_both"),
	}
}

// otocoList is a buy working order and a sell OCO protecting what it buys.
func otocoList() models.CreateOrderListInput {
	limit := models.PriceFromDecimal("70500")
	symbolID := uint32(5)
	return models.CreateOrderListInput{
		SymbolID:     &symbolID,
		ClientListID: strPtr("otoco-1"),
		Working: models.OrderListLimitInput{
			Side: "buy", Qty: models.QtyFromDecimal("0.5"), Price: models.PriceFromDecimal("60000"),
		},
		PendingOco: &models.OrderListOcoInput{
			Side: "sell",
			Qty:  models.QtyFromDecimal("0.4"),
			TakeProfit: models.RiskLegInput{
				TriggerPrice: models.PriceFromDecimal("71000"), LimitPrice: &limit,
			},
			StopLoss: models.RiskLegInput{
				TriggerPrice: models.PriceFromDecimal("55000"), TriggerPriceSource: "index",
			},
		},
	}
}

func TestCreateOrderListSendsAnOTOAndReadsTheReceipt(t *testing.T) {
	handler := &orderListHandler{}
	service := newOrderListService(t, handler)
	sub := publicid.Format(publicid.Account, 42)

	got, err := service.CreateOrderList(context.Background(), nil, otoList(strPtr("oto-1")), &sub)
	if err != nil {
		t.Fatalf("create order list: %v", err)
	}
	want := models.CreateOrderListResult{
		OrderListID:    publicid.Format(publicid.OrderList, 501),
		ClientListID:   "oto-1",
		SymbolID:       5,
		WorkingOrderID: publicid.Format(publicid.Order, 601),
		AcceptedTsNs:   1_700_000_000_000_000_123,
	}
	if got != want {
		t.Fatalf("result = %+v, want %+v", got, want)
	}
	subID := uint64(42)
	wantReq := &orderv1.CreateOrderListRequest{
		SubaccountId: &subID,
		SymbolId:     5,
		ClientListId: "oto-1",
		Working: &orderv1.OrderListLimit{
			Side: orderv1.Side_BUY, BaseQtyScaled: 25_000_000, PriceTicks: 60_000_000_000_000,
			PostOnly: true, FeeAsset: orderv1.FeeAsset_BASE,
		},
		Pending: &orderv1.CreateOrderListRequest_PendingOrder{PendingOrder: &orderv1.OrderListLimit{
			Side: orderv1.Side_SELL, BaseQtyScaled: 25_000_000, PriceTicks: 65_000_000_000_000,
		}},
		StpMode: orderv1.SelfTradePreventionMode_EXPIRE_BOTH,
	}
	if len(handler.creates) != 1 || !proto.Equal(handler.creates[0], wantReq) {
		t.Fatalf("requests = %v, want %v", handler.creates, wantReq)
	}
}

// An OTOCO's legs are the attached take-profit and stop-loss an order's
// attached risk sends, encoded by the same builder.
func TestCreateOrderListSendsAnOTOCOWithTheAttachedRiskLegs(t *testing.T) {
	handler := &orderListHandler{}
	service := newOrderListService(t, handler)
	in := otocoList()

	if _, err := service.CreateOrderList(context.Background(), nil, in, nil); err != nil {
		t.Fatalf("create order list: %v", err)
	}
	attached, err := codecs.RiskPolicyToProto(&models.AttachedRiskInput{
		TakeProfit: &in.PendingOco.TakeProfit, StopLoss: &in.PendingOco.StopLoss,
	}, "attached_risk", "BTC-USDT")
	if err != nil {
		t.Fatal(err)
	}
	wantReq := &orderv1.CreateOrderListRequest{
		SymbolId:     5,
		ClientListId: "otoco-1",
		Working:      &orderv1.OrderListLimit{Side: orderv1.Side_BUY, BaseQtyScaled: 50_000_000, PriceTicks: 60_000_000_000_000},
		Pending: &orderv1.CreateOrderListRequest_PendingOco{PendingOco: &orderv1.OrderListOco{
			Side: orderv1.Side_SELL, BaseQtyScaled: 40_000_000,
			TakeProfit: attached.GetTakeProfit(), StopLoss: attached.GetStopLoss(),
		}},
	}
	if len(handler.creates) != 1 || !proto.Equal(handler.creates[0], wantReq) {
		t.Fatalf("requests = %v, want %v", handler.creates, wantReq)
	}
	oco := handler.creates[0].GetPendingOco()
	if oco.GetTakeProfit().GetChild().GetLimitGtc().GetPriceTicks() != 70_500_000_000_000 ||
		oco.GetStopLoss().GetChild().GetMarketIoc() == nil ||
		oco.GetStopLoss().GetTriggerPriceSource() != orderv1.TriggerPriceSource_INDEX_PRICE {
		t.Fatalf("legs = %v", oco)
	}
}

func TestCreateOrderListGeneratesAClientListIDAndRefusesABadOne(t *testing.T) {
	handler := &orderListHandler{}
	service := newOrderListService(t, handler)
	for range 2 {
		got, err := service.CreateOrderList(context.Background(), nil, otoList(nil), nil)
		if err != nil {
			t.Fatalf("create order list: %v", err)
		}
		if got.ClientListID == "" || got.ClientListID != handler.creates[len(handler.creates)-1].GetClientListId() {
			t.Fatalf("client list ID = %q, want the generated one sent", got.ClientListID)
		}
	}
	if handler.creates[0].GetClientListId() == handler.creates[1].GetClientListId() {
		t.Fatal("two creates without a client list ID sent the same generated ID")
	}
	// A key is sent as given, never trimmed: one that breaks the pattern is
	// refused with the code CreateOco's key answers, and nothing is sent.
	for _, key := range []string{"", " oto-1", "oto 1", "a234567890123456789012345678901234567"} {
		_, err := service.CreateOrderList(context.Background(), nil, otoList(&key), nil)
		var validation *sdkerrors.ValidationError
		if !errors.As(err, &validation) || validation.Code != "ERROR_CODE_CLIENT_LIST_ID_INVALID" {
			t.Fatalf("key %q: err = %T %v, want CLIENT_LIST_ID_INVALID", key, err, err)
		}
	}
	if len(handler.creates) != 2 {
		t.Fatalf("creates = %d, want 2: a refused key must not be sent", len(handler.creates))
	}
}

func TestCreateOrderListRefusesContractMistakesBeforeSending(t *testing.T) {
	handler := &orderListHandler{}
	service := newOrderListService(t, handler)
	both := otocoList()
	both.PendingOrder = otoList(nil).PendingOrder
	neither := otoList(nil)
	neither.PendingOrder = nil
	decrement := otoList(nil)
	decrement.SelfTradePreventionMode = strPtr("decrement")
	unknownSTP := otoList(nil)
	unknownSTP.SelfTradePreventionMode = strPtr("cancel_both")
	zeroQty := otoList(nil)
	zeroQty.Working.Qty = models.QtyFromDecimal("0")
	zeroPrice := otoList(nil)
	zeroPrice.Working.Price = models.PriceFromDecimal("0")
	zeroPendingQty := otoList(nil)
	zeroPendingQty.PendingOrder.Qty = models.QtyFromDecimal("0")
	negativeQty := otoList(nil)
	negativeQty.PendingOrder.Qty = models.QtyFromDecimal("-1")
	zeroPendingPrice := otoList(nil)
	zeroPendingPrice.PendingOrder.Price = models.PriceFromDecimal("0")
	zeroOcoQty := otocoList()
	zeroOcoQty.PendingOco.Qty = models.QtyFromDecimal("0")
	negativePrice := otoList(nil)
	negativePrice.PendingOrder.Price = models.PriceFromDecimal("-1")
	finerQty := otoList(nil)
	finerQty.Working.Qty = models.QtyFromDecimal("0.000000001")
	badSide := otoList(nil)
	badSide.Working.Side = "long"
	badLeg := otocoList()
	badLeg.PendingOco.StopLoss.TriggerPrice = models.PriceFromDecimal("0")

	for _, c := range []struct {
		name       string
		in         models.CreateOrderListInput
		code       string
		path, rule string
	}{
		{name: "both pending members", in: both},
		{name: "no pending member", in: neither, code: "ERROR_CODE_VALIDATION_ERROR", path: "pending", rule: "required"},
		// As the API answers: a mode the contract names but an order list does
		// not allow, apart from one it does not name.
		{name: "decrement", in: decrement, code: "ERROR_CODE_STP_MODE_NOT_ALLOWED"},
		{name: "unknown STP mode", in: unknownSTP, code: "ERROR_CODE_INVALID_STP_MODE"},
		// A member's amount that is not positive answers the orders code of
		// that amount, as an order's does.
		{name: "zero working quantity", in: zeroQty, code: "ERROR_CODE_BAD_QTY", path: "working.base_qty_scaled", rule: "int64.gt"},
		{name: "zero working price", in: zeroPrice, code: "ERROR_CODE_BAD_PRICE", path: "working.price_ticks", rule: "int64.gt"},
		{name: "zero pending quantity", in: zeroPendingQty, code: "ERROR_CODE_BAD_QTY", path: "pending_order.base_qty_scaled", rule: "int64.gt"},
		{name: "negative pending quantity", in: negativeQty, code: "ERROR_CODE_BAD_QTY", path: "pending_order.base_qty_scaled", rule: "int64.gt"},
		{name: "zero pending price", in: zeroPendingPrice, code: "ERROR_CODE_BAD_PRICE", path: "pending_order.price_ticks", rule: "int64.gt"},
		{name: "negative pending price", in: negativePrice, code: "ERROR_CODE_BAD_PRICE", path: "pending_order.price_ticks", rule: "int64.gt"},
		{name: "zero OCO quantity", in: zeroOcoQty, code: "ERROR_CODE_BAD_QTY", path: "pending_oco.base_qty_scaled", rule: "int64.gt"},
		{name: "quantity finer than the pair", in: finerQty, code: "ERROR_CODE_QTY_STEP_SIZE", path: "working.base_qty_scaled", rule: "step_size"},
		{name: "unknown side", in: badSide, code: "ERROR_CODE_INVALID_SIDE"},
		{name: "OCO leg at 0", in: badLeg, code: "ERROR_CODE_TRIGGER_PRICE_INVALID", path: "pending_oco.stop_loss.trigger_price_ticks", rule: "int64.gt"},
	} {
		_, err := service.CreateOrderList(context.Background(), nil, c.in, nil)
		var validation *sdkerrors.ValidationError
		if !errors.As(err, &validation) || validation.Code != c.code {
			t.Errorf("%s: err = %T %v, want a validation error with code %q", c.name, err, err, c.code)
			continue
		}
		if c.path != "" && (len(validation.Violations) != 1 || validation.Violations[0].FieldPath != c.path || validation.Violations[0].RuleID != c.rule) {
			t.Errorf("%s: violations = %+v, want %s %s", c.name, validation.Violations, c.path, c.rule)
		}
	}
	if len(handler.creates) != 0 {
		t.Fatalf("creates = %d, want nothing sent", len(handler.creates))
	}
}

func TestCancelOrderListSendsTheIDAndReadsTheState(t *testing.T) {
	handler := &orderListHandler{cancelResp: &orderv1.CancelOrderListResponse{
		OrderListId: 501, Revision: 3, Phase: orderv1.OrderListPhase_LIST_CANCELED, Drained: true,
		WorkingOrderId: 601, SymbolId: 5, UpdatedAtTsNs: 1_700_000_000_000_000_456, ClientListId: "oto-1",
	}}
	service := newOrderListService(t, handler)
	sub := publicid.Format(publicid.Account, 42)

	got, err := service.CancelOrderList(context.Background(), nil, publicid.Format(publicid.OrderList, 501), &sub)
	if err != nil {
		t.Fatalf("cancel order list: %v", err)
	}
	want := models.CancelOrderListResult{
		OrderListID: publicid.Format(publicid.OrderList, 501), Revision: 3, Phase: "canceled", Drained: true,
		WorkingOrderID: publicid.Format(publicid.Order, 601), SymbolID: 5, UpdatedTsNs: 1_700_000_000_000_000_456,
		ClientListID: "oto-1",
	}
	if got != want {
		t.Fatalf("result = %+v, want %+v", got, want)
	}
	subID := uint64(42)
	if wantReq := (&orderv1.CancelOrderListRequest{SubaccountId: &subID, OrderListId: 501}); len(handler.cancels) != 1 || !proto.Equal(handler.cancels[0], wantReq) {
		t.Fatalf("requests = %v, want %v", handler.cancels, wantReq)
	}

	// An ID that is no order list public ID, or names 0, is refused before
	// sending.
	for _, id := range []string{"", "501", publicid.Format(publicid.Order, 501), publicid.Format(publicid.Trigger, 501), "ol_1"} {
		_, err := service.CancelOrderList(context.Background(), nil, id, nil)
		var validation *sdkerrors.ValidationError
		if !errors.As(err, &validation) {
			t.Errorf("id %q: err = %T %v, want a validation error", id, err, err)
		}
	}
	if len(handler.cancels) != 1 {
		t.Fatalf("cancels = %d, want only the first sent", len(handler.cancels))
	}
}

// ORDER_LIST_NOT_SUPPORTED, which create and cancel answer until the
// feature opens, is a plain API error carrying its code.
func TestOrderListWritesSurfaceOrderListNotSupported(t *testing.T) {
	handler := &orderListHandler{writeErr: orderListRefusal(connect.CodeFailedPrecondition, orderv1.ErrorCode_ERROR_CODE_ORDER_LIST_NOT_SUPPORTED)}
	service := newOrderListService(t, handler)

	_, createErr := service.CreateOrderList(context.Background(), nil, otoList(nil), nil)
	_, cancelErr := service.CancelOrderList(context.Background(), nil, publicid.Format(publicid.OrderList, 501), nil)
	for name, err := range map[string]error{"create": createErr, "cancel": cancelErr} {
		var apiErr *sdkerrors.APIError
		if !errors.As(err, &apiErr) || apiErr.Code != "ERROR_CODE_ORDER_LIST_NOT_SUPPORTED" {
			t.Errorf("%s: err = %T %+v, want an APIError with ERROR_CODE_ORDER_LIST_NOT_SUPPORTED", name, err, err)
		}
	}
	if len(handler.creates) != 1 || len(handler.cancels) != 1 {
		t.Fatalf("creates = %d, cancels = %d, want one each", len(handler.creates), len(handler.cancels))
	}
}

// otocoFixture is a submitted OTOCO list that failed on its pending OCO.
func otocoFixture() *orderv1.OrderList {
	failure := orderv1.ErrorCode_ERROR_CODE_TRIGGER_WOULD_TRIGGER_IMMEDIATELY
	stage := orderv1.OrderListFailureStage_LIST_PENDING_REFUSED
	tp, sl := uint64(78), uint64(79)
	return &orderv1.OrderList{
		OrderListId: 501, ClientListId: "otoco-1", SymbolId: 5,
		CreatedAtTsNs: 1_700_000_000_000_000_001, UpdatedAtTsNs: 1_700_000_000_000_000_999,
		Revision: 4, Phase: orderv1.OrderListPhase_LIST_FAILED, Drained: true,
		Working: &orderv1.OrderListLimit{Side: orderv1.Side_BUY, BaseQtyScaled: 50_000_000, PriceTicks: 60_000_000_000_000, FeeAsset: orderv1.FeeAsset_QUOTE},
		Pending: &orderv1.OrderList_PendingOco{PendingOco: &orderv1.OrderListOco{
			Side: orderv1.Side_SELL, BaseQtyScaled: 40_000_000,
			TakeProfit: &orderv1.TakeProfitPolicy{
				TriggerPriceTicks: 71_000_000_000_000,
				Child:             &orderv1.RiskExecution{Execution: &orderv1.RiskExecution_LimitGtc{LimitGtc: &orderv1.RiskLimitGtc{PriceTicks: 70_500_000_000_000}}},
			},
			StopLoss: &orderv1.StopLossPolicy{
				TriggerPriceTicks:  55_000_000_000_000,
				Child:              &orderv1.RiskExecution{Execution: &orderv1.RiskExecution_MarketIoc{MarketIoc: &orderv1.RiskMarketIoc{}}},
				TriggerPriceSource: orderv1.TriggerPriceSource_INDEX_PRICE,
			},
		}},
		WorkingOrderId: 601, TakeProfitTriggerId: &tp, StopLossTriggerId: &sl,
		StpMode: orderv1.SelfTradePreventionMode_EXPIRE_MAKER, Failure: &failure,
		CanceledByCancelAll: true, FundingPolicy: orderv1.OrderListFundingPolicy_ON_ACTIVATION, FailureStage: &stage,
	}
}

func TestGetOrderListReadsEveryFieldByIDAndByClientKey(t *testing.T) {
	handler := &orderListHandler{list: otocoFixture()}
	service := newOrderListService(t, handler)
	sub := publicid.Format(publicid.Account, 42)
	byID := publicid.Format(publicid.OrderList, 501)

	got, err := service.GetOrderList(context.Background(), nil, &byID, nil, &sub)
	if err != nil {
		t.Fatalf("get by ID: %v", err)
	}
	byKey, err := service.GetOrderList(context.Background(), nil, nil, strPtr("otoco-1"), nil)
	if err != nil {
		t.Fatalf("get by client key: %v", err)
	}
	subID := uint64(42)
	wantReqs := []*orderv1.GetOrderListRequest{
		{SubaccountId: &subID, Selector: &orderv1.GetOrderListRequest_OrderListId{OrderListId: 501}},
		{Selector: &orderv1.GetOrderListRequest_ClientListId{ClientListId: "otoco-1"}},
	}
	if len(handler.gets) != 2 || !proto.Equal(handler.gets[0], wantReqs[0]) || !proto.Equal(handler.gets[1], wantReqs[1]) {
		t.Fatalf("requests = %v, want %v", handler.gets, wantReqs)
	}
	if !reflect.DeepEqual(got, byKey) {
		t.Fatalf("by ID %+v and by key %+v differ", got, byKey)
	}

	qty := func(scaled int64) models.QtyScaled {
		q, err := models.NewQtyScaled(scaled)
		if err != nil {
			t.Fatal(err)
		}
		return q.WithSymbolID(5).WithScale(8)
	}
	price := func(ticks int64) models.PriceTicks { return codecs.DecodePriceTicks(ticks, "") }
	want := models.OrderList{
		OrderListID: byID, ClientListID: "otoco-1", SymbolID: 5,
		CreatedTsNs: 1_700_000_000_000_000_001, UpdatedTsNs: 1_700_000_000_000_000_999,
		Revision: 4, Phase: "failed", Drained: true,
		Working: models.OrderListLimit{Side: "buy", Qty: qty(50_000_000), Price: price(60_000_000_000_000), FeeAsset: "quote"},
		PendingOco: &models.OrderListOco{
			Side: "sell", Qty: qty(40_000_000),
			TakeProfit: &models.RiskLeg{TriggerPrice: price(71_000_000_000_000), OrderType: "limit", LimitPrice: price(70_500_000_000_000)},
			StopLoss:   &models.RiskLeg{TriggerPrice: price(55_000_000_000_000), OrderType: "market", TriggerPriceSource: "index"},
		},
		WorkingOrderID:          publicid.Format(publicid.Order, 601),
		TakeProfitTriggerID:     publicid.Format(publicid.Trigger, 78),
		StopLossTriggerID:       publicid.Format(publicid.Trigger, 79),
		SelfTradePreventionMode: "expire_maker",
		Failure:                 "ERROR_CODE_TRIGGER_WOULD_TRIGGER_IMMEDIATELY",
		CanceledByCancelAll:     true,
		FundingPolicy:           "on_activation",
		FailureStage:            "pending_refused",
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("order list =\n%+v\nwant\n%+v", got, want)
	}
	if qtyText(t, got.Working.Qty) != "0.5" || qtyText(t, got.PendingOco.Qty) != "0.4" {
		t.Fatalf("quantities = %v, %v, want 0.5 and 0.4 at the pair's scale", got.Working.Qty, got.PendingOco.Qty)
	}
	if id, err := publicid.Parse(publicid.Trigger, got.TakeProfitTriggerID); err != nil || id != 78 || !strings.HasPrefix(got.TakeProfitTriggerID, "trg_") {
		t.Fatalf("take-profit trigger ID %q is no trigger public ID", got.TakeProfitTriggerID)
	}
}

// An OTO list waiting on its working order has a pending limit, and none of
// the optional fields: no pending order or trigger IDs, failure or stage.
func TestGetOrderListLeavesAbsentOptionalFieldsEmpty(t *testing.T) {
	handler := &orderListHandler{list: &orderv1.OrderList{
		OrderListId: 502, ClientListId: "oto-1", SymbolId: 5, Revision: 1,
		Phase:   orderv1.OrderListPhase_WAITING_WORKING,
		Working: &orderv1.OrderListLimit{Side: orderv1.Side_BUY, BaseQtyScaled: 1, PriceTicks: 1},
		Pending: &orderv1.OrderList_PendingOrder{PendingOrder: &orderv1.OrderListLimit{
			Side: orderv1.Side_SELL, BaseQtyScaled: 25_000_000, PriceTicks: 65_000_000_000_000, PostOnly: true, FeeAsset: orderv1.FeeAsset_BASE,
		}},
		WorkingOrderId: 602,
	}}
	service := newOrderListService(t, handler)
	id := publicid.Format(publicid.OrderList, 502)

	got, err := service.GetOrderList(context.Background(), nil, &id, nil, nil)
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	if got.Phase != "waiting_working" || got.PendingOco != nil || got.PendingOrder == nil {
		t.Fatalf("order list = %+v", got)
	}
	if p := got.PendingOrder; p.Side != "sell" || qtyText(t, p.Qty) != "0.25" || p.Price.Ticks() != 65_000_000_000_000 || !p.PostOnly || p.FeeAsset != "base" {
		t.Fatalf("pending order = %+v", p)
	}
	if got.PendingOrderID != "" || got.TakeProfitTriggerID != "" || got.StopLossTriggerID != "" ||
		got.Failure != "" || got.FailureStage != "" || got.FundingPolicy != "" || got.SelfTradePreventionMode != "" {
		t.Fatalf("absent optional fields read %+v", got)
	}

	// A submitted pending limit carries its order ID.
	pendingID := uint64(603)
	handler.list.PendingOrderId = &pendingID
	handler.list.Phase = orderv1.OrderListPhase(99)
	got, err = service.GetOrderList(context.Background(), nil, &id, nil, nil)
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	if got.PendingOrderID != publicid.Format(publicid.Order, 603) || got.Phase != "unknown(99)" {
		t.Fatalf("pending order ID %q, phase %q", got.PendingOrderID, got.Phase)
	}
}

func TestGetOrderListRefusesABadSelectorBeforeSending(t *testing.T) {
	handler := &orderListHandler{list: otocoFixture()}
	service := newOrderListService(t, handler)
	id := publicid.Format(publicid.OrderList, 501)
	wrongKind := publicid.Format(publicid.Order, 501)
	zero := "ol_1"
	blank := ""

	for _, c := range []struct {
		name       string
		id, key    *string
		code, path string
	}{
		{name: "neither", code: "ERROR_CODE_VALIDATION_ERROR", path: "selector"},
		{name: "both", id: &id, key: strPtr("otoco-1")},
		{name: "order ID", id: &wrongKind},
		{name: "zero ID", id: &zero, code: "ERROR_CODE_VALIDATION_ERROR", path: "order_list_id"},
		{name: "empty key", key: &blank, code: "ERROR_CODE_CLIENT_LIST_ID_INVALID"},
	} {
		_, err := service.GetOrderList(context.Background(), nil, c.id, c.key, nil)
		var validation *sdkerrors.ValidationError
		if !errors.As(err, &validation) || validation.Code != c.code {
			t.Errorf("%s: err = %T %v, want a validation error with code %q", c.name, err, err, c.code)
			continue
		}
		if c.path != "" && (len(validation.Violations) != 1 || validation.Violations[0].FieldPath != c.path) {
			t.Errorf("%s: violations = %+v, want %s", c.name, validation.Violations, c.path)
		}
	}
	if len(handler.gets) != 0 {
		t.Fatalf("gets = %d, want nothing sent", len(handler.gets))
	}
}

// A read retries UNAVAILABLE with the same request while the list history
// catches up, and a list the account does not have is the API's error.
func TestGetOrderListRetriesCatchingUpAndSurfacesNotFound(t *testing.T) {
	clock := useFakeClock(t)
	handler := &orderListHandler{list: otocoFixture(), unavailable: 2}
	service := newOrderListService(t, handler)
	id := publicid.Format(publicid.OrderList, 501)

	if _, err := service.GetOrderList(context.Background(), nil, &id, nil, nil); err != nil {
		t.Fatalf("get: %v", err)
	}
	if len(handler.gets) != 3 || !proto.Equal(handler.gets[1], handler.gets[0]) || !proto.Equal(handler.gets[2], handler.gets[0]) {
		t.Fatalf("gets = %v, want the same request three times", handler.gets)
	}
	if waits := clock.Waits(); !reflect.DeepEqual(waits, []time.Duration{25 * time.Millisecond, 50 * time.Millisecond}) {
		t.Fatalf("waits = %v", waits)
	}

	handler.getErr = orderListRefusal(connect.CodeNotFound, orderv1.ErrorCode_ERROR_CODE_NOT_FOUND)
	_, err := service.GetOrderList(context.Background(), nil, &id, nil, nil)
	var apiErr *sdkerrors.APIError
	if !errors.As(err, &apiErr) || apiErr.Code != "ERROR_CODE_NOT_FOUND" {
		t.Fatalf("err = %T %+v, want an APIError with ERROR_CODE_NOT_FOUND", err, err)
	}
}

func TestOrderListRepliesWithoutTheListIDBreakTheContract(t *testing.T) {
	handler := &orderListHandler{
		createResp: &orderv1.CreateOrderListResponse{ClientListId: "oto-1", WorkingOrderId: 601},
		cancelResp: &orderv1.CancelOrderListResponse{WorkingOrderId: 601},
		list:       &orderv1.OrderList{ClientListId: "otoco-1"},
	}
	service := newOrderListService(t, handler)
	_, createErr := service.CreateOrderList(context.Background(), nil, otoList(nil), nil)
	_, cancelErr := service.CancelOrderList(context.Background(), nil, publicid.Format(publicid.OrderList, 501), nil)
	_, getErr := service.GetOrderList(context.Background(), nil, nil, strPtr("otoco-1"), nil)
	for name, err := range map[string]error{"create": createErr, "cancel": cancelErr, "get": getErr} {
		var contract *sdkerrors.ResponseContractError
		if !errors.As(err, &contract) {
			t.Errorf("%s: err = %T %v, want a response contract error", name, err, err)
		}
	}
}

func TestListOrderListsSendsItsFiltersAndRefusesABadLimit(t *testing.T) {
	handler := &orderListHandler{pages: map[string]*orderv1.ListOrderListsResponse{
		"": {OrderLists: []*orderv1.OrderList{otocoFixture()}, NextPageToken: "next"},
	}}
	service := newOrderListService(t, handler)
	sub := publicid.Format(publicid.Account, 42)
	start := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	end := time.Date(2026, 12, 18, 0, 0, 0, 0, time.UTC)

	page, err := service.ListOrderLists(context.Background(), ListOrderListsParams{
		SubAccountID: &sub, Symbol: strPtr("BTC-USDT"), Phase: "pending_submitted", OpenOnly: true,
		StartTime: start, EndTime: end, Limit: 500,
	})
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if len(page.OrderLists) != 1 || page.OrderLists[0].OrderListID != publicid.Format(publicid.OrderList, 501) ||
		qtyText(t, page.OrderLists[0].Working.Qty) != "0.5" || page.NextPageToken != "next" {
		t.Fatalf("page = %+v", page)
	}
	subID := uint64(42)
	wantReq := &orderv1.ListOrderListsRequest{
		SubaccountId: &subID, SymbolId: 5, Phase: orderv1.OrderListPhase_PENDING_SUBMITTED,
		StartTime: timestamppb.New(start), EndTime: timestamppb.New(end), Limit: 500, OpenOnly: true,
	}
	if len(handler.lists) != 1 || !proto.Equal(handler.lists[0], wantReq) {
		t.Fatalf("requests = %v, want %v", handler.lists, wantReq)
	}

	// No filter sends none: every pair, phase and time, the server's page size.
	if _, err := service.ListOrderLists(context.Background(), ListOrderListsParams{}); err != nil {
		t.Fatalf("list: %v", err)
	}
	if len(handler.lists) != 2 || !proto.Equal(handler.lists[1], &orderv1.ListOrderListsRequest{}) {
		t.Fatalf("unfiltered request = %v", handler.lists[1])
	}

	for name, params := range map[string]ListOrderListsParams{
		"limit above 500": {Limit: 501},
		"negative limit":  {Limit: -1},
		"unknown phase":   {Phase: "open"},
		"blank symbol":    {Symbol: strPtr(" ")},
	} {
		_, err := service.ListOrderLists(context.Background(), params)
		var validation *sdkerrors.ValidationError
		if !errors.As(err, &validation) {
			t.Errorf("%s: err = %T %v, want a validation error", name, err, err)
		}
	}
	if len(handler.lists) != 2 {
		t.Fatalf("lists = %d, want the refused calls unsent", len(handler.lists))
	}
}

// The iterator follows next_page_token until it is empty, sending every page
// with the same filters.
func TestOrderListsIteratesEveryPageWithTheSameFilters(t *testing.T) {
	second := otocoFixture()
	second.OrderListId = 502
	third := otocoFixture()
	third.OrderListId = 503
	handler := &orderListHandler{pages: map[string]*orderv1.ListOrderListsResponse{
		"":   {OrderLists: []*orderv1.OrderList{otocoFixture()}, NextPageToken: "p2"},
		"p2": {OrderLists: []*orderv1.OrderList{second, third}, NextPageToken: "p3"},
		"p3": {},
	}}
	service := newOrderListService(t, handler)
	symbolID := uint32(5)

	var ids []string
	for list, err := range service.OrderLists(context.Background(), ListOrderListsParams{SymbolID: &symbolID, Phase: "failed", Limit: 2}) {
		if err != nil {
			t.Fatalf("iterate: %v", err)
		}
		ids = append(ids, list.OrderListID)
	}
	want := []string{publicid.Format(publicid.OrderList, 501), publicid.Format(publicid.OrderList, 502), publicid.Format(publicid.OrderList, 503)}
	if !reflect.DeepEqual(ids, want) {
		t.Fatalf("ids = %v, want %v", ids, want)
	}
	if len(handler.lists) != 3 {
		t.Fatalf("pages read = %d, want 3", len(handler.lists))
	}
	for i, token := range []string{"", "p2", "p3"} {
		wantReq := &orderv1.ListOrderListsRequest{SymbolId: 5, Phase: orderv1.OrderListPhase_LIST_FAILED, Limit: 2, PageToken: token}
		if !proto.Equal(handler.lists[i], wantReq) {
			t.Fatalf("page %d request = %v, want %v", i, handler.lists[i], wantReq)
		}
	}
}
