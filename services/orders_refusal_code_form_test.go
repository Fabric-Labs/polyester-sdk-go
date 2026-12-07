package services

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"
	"time"

	"connectrpc.com/connect"
	"github.com/Fabric-Labs/polyester-sdk-go/auth"
	"github.com/Fabric-Labs/polyester-sdk-go/catalogs"
	"github.com/Fabric-Labs/polyester-sdk-go/codecs"
	sdkerrors "github.com/Fabric-Labs/polyester-sdk-go/errors"
	orderv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/orders/v1"
	"github.com/Fabric-Labs/polyester-sdk-go/gen/orders/v1/ordersv1connect"
	triggersv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/triggers/v1"
	"github.com/Fabric-Labs/polyester-sdk-go/gen/triggers/v1/triggersv1connect"
	"github.com/Fabric-Labs/polyester-sdk-go/internal/hardening"
	"github.com/Fabric-Labs/polyester-sdk-go/models"
	"github.com/Fabric-Labs/polyester-sdk-go/transport"
	"google.golang.org/protobuf/types/known/timestamppb"
)

// unknownRefusal is a refusal number this SDK's ErrorCode does not define.
const unknownRefusal = orderv1.ErrorCode(9999)

// refusalHandler refuses the same below-minimum order with code on every
// order path: create, preview, batch create, batch replace and its status,
// batch cancel, and a trigger's cancel and batch cancel.
type refusalHandler struct {
	ordersv1connect.UnimplementedOrdersServiceHandler
	ordersv1connect.UnimplementedOrdersReadServiceHandler
	triggersv1connect.UnimplementedTriggersServiceHandler
	code orderv1.ErrorCode
}

// refuse is the ConnectRPC refusal carrying the handler's error detail.
func (h *refusalHandler) refuse() error {
	refusal := connect.NewError(connect.CodeInvalidArgument, errors.New("refused"))
	detail, err := connect.NewErrorDetail(h.detail())
	if err != nil {
		return err
	}
	refusal.AddDetail(detail)
	return refusal
}

func (h *refusalHandler) CancelTrigger(context.Context, *connect.Request[triggersv1.CancelTriggerRequest]) (*connect.Response[triggersv1.CancelTriggerResponse], error) {
	return nil, h.refuse()
}

func (h *refusalHandler) BatchCancelOrders(context.Context, *connect.Request[orderv1.BatchCancelOrdersRequest]) (*connect.Response[orderv1.BatchCancelOrdersResponse], error) {
	return connect.NewResponse(&orderv1.BatchCancelOrdersResponse{
		Results: []*orderv1.BatchCancelResultItem{
			{Status: orderv1.BatchCancelResultItem_REJECTED, OrderId: 44, Code: h.sentName(), Error: h.detail()},
			// Only the name, with no typed code.
			{Status: orderv1.BatchCancelResultItem_REJECTED, OrderId: 45, Code: "ORDER_UNKNOWN"},
		},
		RejectedCount: 2,
	}), nil
}

func (h *refusalHandler) BatchCancelTriggers(context.Context, *connect.Request[triggersv1.BatchCancelTriggersRequest]) (*connect.Response[triggersv1.BatchCancelTriggersResponse], error) {
	return connect.NewResponse(&triggersv1.BatchCancelTriggersResponse{
		Results: []*triggersv1.BatchCancelTriggersResultItem{
			{Status: triggersv1.BatchCancelTriggersResultItem_REJECTED, TriggerId: 46, Code: h.sentName(), Error: h.detail()},
		},
		RejectedCount: 1,
	}), nil
}

func (h *refusalHandler) detail() *orderv1.ErrorDetail {
	return &orderv1.ErrorDetail{Code: h.code, Violations: qtyViolation()}
}

// sentName is the refusal as a batch replace item's code string carries it:
// its name without the ERROR_CODE_ prefix.
func (h *refusalHandler) sentName() string {
	if name, ok := orderv1.ErrorCode_name[int32(h.code)]; ok {
		return name[len("ERROR_CODE_"):]
	}
	return "FUTURE_REFUSAL"
}

func (h *refusalHandler) CreateOrder(context.Context, *connect.Request[orderv1.CreateOrderRequest]) (*connect.Response[orderv1.CreateOrderResponse], error) {
	return nil, h.refuse()
}

func (h *refusalHandler) PreviewOrder(context.Context, *connect.Request[orderv1.PreviewOrderRequest]) (*connect.Response[orderv1.PreviewOrderResponse], error) {
	admissible := false
	return connect.NewResponse(&orderv1.PreviewOrderResponse{
		Admissible: &admissible, Rejection: h.detail(), EvaluatedAt: timestamppb.New(time.Unix(1, 0)),
	}), nil
}

func (h *refusalHandler) BatchCreateOrders(context.Context, *connect.Request[orderv1.BatchCreateOrdersRequest]) (*connect.Response[orderv1.BatchCreateOrdersResponse], error) {
	return connect.NewResponse(&orderv1.BatchCreateOrdersResponse{
		Results: []*orderv1.BatchCreateResultItem{{
			ClientOrderId: "tiny",
			Outcome:       &orderv1.BatchCreateResultItem_Rejected{Rejected: &orderv1.BatchCreateRejected{Error: h.detail()}},
		}},
		RejectedCount: 1,
	}), nil
}

func (h *refusalHandler) BatchReplaceOrders(context.Context, *connect.Request[orderv1.BatchReplaceOrdersRequest]) (*connect.Response[orderv1.BatchReplaceOrdersResponse], error) {
	return connect.NewResponse(&orderv1.BatchReplaceOrdersResponse{
		BatchRequestId: 9,
		Status:         orderv1.BatchReplaceAdmissionStatus_BATCH_REPLACE_ADMISSION_STATUS_REJECTED,
		Results: []*orderv1.BatchReplaceAdmissionItem{{
			ItemIndex:  0,
			Status:     orderv1.BatchReplaceItemAdmissionStatus_BATCH_REPLACE_ITEM_ADMISSION_STATUS_REJECTED,
			OldOrderId: 44,
			Code:       h.sentName(),
			Error:      h.detail(),
		}},
		RejectedCount: 1,
	}), nil
}

func (h *refusalHandler) GetBatchReplaceStatus(context.Context, *connect.Request[orderv1.GetBatchReplaceStatusRequest]) (*connect.Response[orderv1.GetBatchReplaceStatusResponse], error) {
	return connect.NewResponse(&orderv1.GetBatchReplaceStatusResponse{
		BatchRequestId:  9,
		AdmissionStatus: orderv1.BatchReplaceAdmissionStatus_BATCH_REPLACE_ADMISSION_STATUS_ADMITTED,
		Items: []*orderv1.BatchReplaceStatusItem{{
			ItemIndex: 0, Phase: orderv1.BatchReplacePhase_BATCH_REPLACE_PHASE_REJECTED, OldOrderId: 44, Code: h.sentName(), UpdatedTsNs: 1,
		}},
		// Admitted, then refused: it counts as accepted.
		AcceptedCount: 1,
		AcceptedTsNs:  1,
		UpdatedTsNs:   1,
	}), nil
}

func newRefusalService(t *testing.T, h *refusalHandler, wire string) (*OrdersService, *TriggersService) {
	t.Helper()
	mux := http.NewServeMux()
	path, handler := ordersv1connect.NewOrdersServiceHandler(h)
	mux.Handle(path, handler)
	readPath, readHandler := ordersv1connect.NewOrdersReadServiceHandler(h)
	mux.Handle(readPath, readHandler)
	triggersPath, triggersHandler := triggersv1connect.NewTriggersServiceHandler(h)
	mux.Handle(triggersPath, triggersHandler)
	return newServicesFor(t, hardening.NewTestServer(mux), wire)
}

// newServicesFor is an orders and a triggers service of a client using wire
// whose API is srv, with BTC-USDT in its catalogs.
func newServicesFor(t *testing.T, srv *httptest.Server, wire string) (*OrdersService, *TriggersService) {
	t.Helper()
	t.Cleanup(srv.Close)
	creds, err := auth.LoadCredentials("ak_test", auth.GenerateEd25519Keypair().SecretKeyHex.Reveal(), false)
	if err != nil {
		t.Fatal(err)
	}
	cfg := transport.DefaultConfig()
	cfg.APIURL = srv.URL
	cfg.WireFormat = transport.WireFormatFromString(wire)
	cats := catalogs.NewManager()
	if err := cats.HydrateSpotConfig(map[string]any{"pairs": []any{map[string]any{
		"symbol": "BTC-USDT", "symbol_id": float64(1), "base_quantity_scale": float64(8), "quote_quantity_scale": float64(6),
	}}}); err != nil {
		t.Fatal(err)
	}
	factory := transport.NewFactory(cfg, creds, nil)
	return NewOrdersService(factory, cats, nil, nil, nil, nil, nil), NewTriggersService(factory, cats, nil, nil, nil, nil, nil)
}

// refusalCodes is the code each order path reports for the same refusal;
// each path's field violations must reach it unchanged.
func refusalCodes(t *testing.T, service *OrdersService, triggers *TriggersService) map[string]string {
	t.Helper()
	ctx := context.Background()
	symbolID := uint32(1)
	price := models.PriceFromDecimal("600000")
	clientOrderID := "tiny"
	order := models.CreateOrderRequest{
		SymbolID: &symbolID, Side: "buy", OrderType: "limit", Price: &price,
		Qty: models.QtyFromDecimal("0.000009"), ClientOrderID: &clientOrderID,
	}
	wantViolations := []models.OrderFieldViolation{{FieldPath: qtyField, RuleID: "minimum", Message: qtyMessage}}

	_, err := service.Create(ctx, order, nil)
	createCode := refusalCode(t, err)
	preview, err := service.Preview(ctx, order, nil)
	if err != nil {
		t.Fatal(err)
	}
	if preview.Rejection == nil || !reflect.DeepEqual(preview.Rejection.Violations, wantViolations) {
		t.Fatalf("preview rejection %+v", preview.Rejection)
	}
	created, err := service.BatchCreate(ctx, nil, []models.CreateOrderRequest{order}, nil, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(created.Results) != 1 || !reflect.DeepEqual(created.Results[0].Violations, wantViolations) {
		t.Fatalf("batch create %+v", created)
	}
	newQty := models.QtyFromDecimal("0.000009")
	replaced, err := service.BatchReplace(ctx, nil, []models.BatchReplaceItem{
		{Key: models.OrderKeyByID(codecs.FormatID(44)), NewQty: &newQty},
	}, "BTC-USDT", nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(replaced.Results) != 1 || !reflect.DeepEqual(replaced.Results[0].Violations, wantViolations) {
		t.Fatalf("batch replace %+v", replaced)
	}
	status, err := service.GetBatchReplaceStatus(ctx, nil, codecs.FormatID(9), nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(status.Items) != 1 {
		t.Fatalf("batch replace status %+v", status)
	}
	canceled, err := service.BatchCancel(ctx, nil, []models.BatchCancelItem{
		{Key: models.OrderKeyByID(codecs.FormatID(44))}, {Key: models.OrderKeyByID(codecs.FormatID(45))},
	}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(canceled.Results) != 2 || !reflect.DeepEqual(canceled.Results[0].Violations, wantViolations) {
		t.Fatalf("batch cancel %+v", canceled)
	}
	// A refusal sent only by name reads the same form.
	if got := canceled.Results[1].Code; got != "ERROR_CODE_ORDER_UNKNOWN" {
		t.Fatalf("name-only batch cancel item code %q", got)
	}
	triggerBatch, err := triggers.BatchCancel(ctx, nil, []string{codecs.FormatID(46)}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(triggerBatch.Results) != 1 || !reflect.DeepEqual(triggerBatch.Results[0].Violations, wantViolations) {
		t.Fatalf("trigger batch cancel %+v", triggerBatch)
	}
	_, err = triggers.Cancel(ctx, nil, codecs.FormatID(46), nil)
	cancelTrigger := refusalCode(t, err)
	return map[string]string{
		"cancel_trigger":        cancelTrigger,
		"batch_cancel":          canceled.Results[0].Code,
		"batch_cancel_triggers": triggerBatch.Results[0].Code,
		"create":                createCode,
		"preview":               preview.Rejection.Code,
		"batch_create":          created.Results[0].Code,
		"batch_replace":         replaced.Results[0].Code,
		"batch_replace_status":  status.Items[0].Code,
	}
}

// refusalCode is the Code of the refusal err carries: a refusal naming
// fields is a ValidationError, one answered as a server failure a
// ServerError, and any other an APIError.
func refusalCode(t *testing.T, err error) string {
	t.Helper()
	var validationErr *sdkerrors.ValidationError
	var serverErr *sdkerrors.ServerError
	var apiErr *sdkerrors.APIError
	switch {
	case errors.As(err, &validationErr):
		return validationErr.Code
	case errors.As(err, &serverErr):
		return serverErr.Code
	case errors.As(err, &apiErr):
		return apiErr.Code
	default:
		t.Fatalf("error %T %v, want a refusal with a code", err, err)
		return ""
	}
}

func everyPath(code string) map[string]string {
	return map[string]string{
		"create": code, "cancel_trigger": code, "preview": code, "batch_create": code, "batch_replace": code,
		"batch_replace_status": code, "batch_cancel": code, "batch_cancel_triggers": code,
	}
}

func TestOrderRefusalReadsOneCodeOnEveryPath(t *testing.T) {
	for _, wire := range []string{"binary", "json"} {
		t.Run(wire, func(t *testing.T) {
			orders, triggers := newRefusalService(t, &refusalHandler{code: orderv1.ErrorCode_ERROR_CODE_MIN_QTY}, wire)
			got := refusalCodes(t, orders, triggers)
			if want := everyPath("ERROR_CODE_MIN_QTY"); !reflect.DeepEqual(got, want) {
				t.Fatalf("codes\n got %v\nwant %v", got, want)
			}
		})
	}
}

func TestOrderRefusalThisSDKDoesNotKnowReadsTheSameOnEveryPath(t *testing.T) {
	for _, wire := range []string{"binary", "json"} {
		t.Run(wire, func(t *testing.T) {
			orders, triggers := newRefusalService(t, &refusalHandler{code: unknownRefusal}, wire)
			got := refusalCodes(t, orders, triggers)
			want := everyPath(fmt.Sprintf("UNKNOWN_ERROR_CODE(%d)", unknownRefusal))
			// A status item carries only the refusal's name, which this SDK
			// cannot number: it keeps the name as sent.
			want["batch_replace_status"] = "FUTURE_REFUSAL"
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("codes\n got %v\nwant %v", got, want)
			}
		})
	}
}

// failingCreate answers CreateOrder as a server failure carrying an order
// detail this SDK cannot name.
type failingCreate struct {
	ordersv1connect.UnimplementedOrdersServiceHandler
	status connect.Code
}

func (h *failingCreate) CreateOrder(context.Context, *connect.Request[orderv1.CreateOrderRequest]) (*connect.Response[orderv1.CreateOrderResponse], error) {
	refusal := connect.NewError(h.status, errors.New("failed"))
	detail, err := connect.NewErrorDetail(&orderv1.ErrorDetail{Code: unknownRefusal})
	if err != nil {
		return nil, err
	}
	refusal.AddDetail(detail)
	return nil, refusal
}

func belowMinimum() models.CreateOrderRequest {
	symbolID := uint32(1)
	price := models.PriceFromDecimal("600000")
	return models.CreateOrderRequest{
		SymbolID: &symbolID, Side: "buy", OrderType: "limit", Price: &price, Qty: models.QtyFromDecimal("0.000009"),
	}
}

// A server failure carrying an order code this SDK cannot name reads it as
// every order path does. Under internal it may be a newer unknown outcome;
// answered unavailable, it is a typed code that changed nothing.
func TestCreateFailureWithAnUnknownOrderCodeNamesItAsEveryPathDoes(t *testing.T) {
	for _, status := range []connect.Code{connect.CodeUnavailable, connect.CodeInternal} {
		t.Run(status.String(), func(t *testing.T) {
			mux := http.NewServeMux()
			path, handler := ordersv1connect.NewOrdersServiceHandler(&failingCreate{status: status})
			mux.Handle(path, handler)
			orders, _ := newServicesFor(t, hardening.NewTestServer(mux), "binary")
			_, err := orders.Create(context.Background(), belowMinimum(), nil)
			var serverErr *sdkerrors.ServerError
			if !errors.As(err, &serverErr) {
				t.Fatalf("error %T %v, want *errors.ServerError", err, err)
			}
			if want := fmt.Sprintf("UNKNOWN_ERROR_CODE(%d)", unknownRefusal); serverErr.Code != want {
				t.Fatalf("Code = %q, want %q", serverErr.Code, want)
			}
			// Under internal, a failed create may have applied: read it
			// back, never resend. Answered unavailable, it was refused.
			unavailable := status == connect.CodeUnavailable
			if sdkerrors.IsRetryable(err) != unavailable || sdkerrors.MutationOutcomeUnknown(err) == unavailable {
				t.Fatalf("retryable=%v outcomeUnknown=%v", sdkerrors.IsRetryable(err), sdkerrors.MutationOutcomeUnknown(err))
			}
		})
	}
}

// A refusal answered as a REST problem with field violations names its code
// as the ConnectRPC detail does, and stays a non-retryable ValidationError.
func TestCreateRESTProblemWithViolationsNamesItsCodeAsEveryPathDoes(t *testing.T) {
	srv := hardening.NewTestServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/problem+json")
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"code":"MIN_QTY","status":400,"detail":"Quantity is below the minimum.",` +
			`"violations":[{"fieldPath":"order.baseQtyScaled","ruleId":"minimum","message":"Quantity is below the minimum."}]}`))
	}))
	orders, _ := newServicesFor(t, srv, "binary")
	_, err := orders.Create(context.Background(), belowMinimum(), nil)
	var validationErr *sdkerrors.ValidationError
	if !errors.As(err, &validationErr) {
		t.Fatalf("error %T %v, want *errors.ValidationError", err, err)
	}
	if validationErr.Code != "ERROR_CODE_MIN_QTY" || len(validationErr.Violations) != 1 {
		t.Fatalf("Code = %q, violations = %+v", validationErr.Code, validationErr.Violations)
	}
	if sdkerrors.IsRetryable(err) || sdkerrors.MutationOutcomeUnknown(err) {
		t.Fatalf("retryable=%v outcomeUnknown=%v, want false and false", sdkerrors.IsRetryable(err), sdkerrors.MutationOutcomeUnknown(err))
	}
}

// A REST 5xx problem naming an order code reads it as its ConnectRPC detail
// does (Connect unavailable gives ERROR_CODE_POLICY_UNAVAILABLE), and keeps
// its ServerError type, status, message and classification: a 503 admission
// refusal changed nothing and is retryable; a 502 or 500 may have applied.
func TestCreateREST5xxProblemNamesItsOrderCodeAsEveryPathDoes(t *testing.T) {
	for _, tc := range []struct {
		status         int
		retryable      bool
		outcomeUnknown bool
	}{
		{http.StatusServiceUnavailable, true, false},
		{http.StatusBadGateway, false, true},
		{http.StatusInternalServerError, false, true},
	} {
		t.Run(http.StatusText(tc.status), func(t *testing.T) {
			srv := hardening.NewTestServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "application/problem+json")
				w.WriteHeader(tc.status)
				_, _ = fmt.Fprintf(w, `{"code":"POLICY_UNAVAILABLE","status":%d,"detail":"The policy service is unavailable."}`, tc.status)
			}))
			orders, _ := newServicesFor(t, srv, "binary")
			_, err := orders.Create(context.Background(), belowMinimum(), nil)
			var serverErr *sdkerrors.ServerError
			if !errors.As(err, &serverErr) {
				t.Fatalf("error %T %v, want *errors.ServerError", err, err)
			}
			if serverErr.Status != tc.status || serverErr.Msg != "The policy service is unavailable." {
				t.Fatalf("status = %d, msg = %q", serverErr.Status, serverErr.Msg)
			}
			if got := sdkerrors.IsRetryable(err); got != tc.retryable {
				t.Fatalf("retryable = %v, want %v", got, tc.retryable)
			}
			if got := sdkerrors.MutationOutcomeUnknown(err); got != tc.outcomeUnknown {
				t.Fatalf("outcomeUnknown = %v, want %v", got, tc.outcomeUnknown)
			}
			if serverErr.Code != "ERROR_CODE_POLICY_UNAVAILABLE" {
				t.Fatalf("Code = %q, want ERROR_CODE_POLICY_UNAVAILABLE", serverErr.Code)
			}
		})
	}
}
