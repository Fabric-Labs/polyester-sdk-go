package services

import (
	"context"
	"errors"
	"fmt"
	"net/http"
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
	"github.com/Fabric-Labs/polyester-sdk-go/internal/hardening"
	"github.com/Fabric-Labs/polyester-sdk-go/models"
	"github.com/Fabric-Labs/polyester-sdk-go/transport"
	"google.golang.org/protobuf/types/known/timestamppb"
)

// unknownRefusal is a refusal number this SDK's ErrorCode does not define.
const unknownRefusal = orderv1.ErrorCode(9999)

// refusalHandler refuses the same below-minimum order with code on every
// order path: create, preview, batch create, batch replace and its status.
type refusalHandler struct {
	ordersv1connect.UnimplementedOrdersServiceHandler
	ordersv1connect.UnimplementedOrdersReadServiceHandler
	code orderv1.ErrorCode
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
	refusal := connect.NewError(connect.CodeInvalidArgument, errors.New("refused"))
	detail, err := connect.NewErrorDetail(h.detail())
	if err != nil {
		return nil, err
	}
	refusal.AddDetail(detail)
	return nil, refusal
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

func newRefusalService(t *testing.T, h *refusalHandler, wire string) *OrdersService {
	t.Helper()
	mux := http.NewServeMux()
	path, handler := ordersv1connect.NewOrdersServiceHandler(h)
	mux.Handle(path, handler)
	readPath, readHandler := ordersv1connect.NewOrdersReadServiceHandler(h)
	mux.Handle(readPath, readHandler)
	srv := hardening.NewTestServer(mux)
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
	return NewOrdersService(transport.NewFactory(cfg, creds, nil), cats, nil, nil, nil, nil, nil)
}

// refusalCodes is the code each order path reports for the same refusal;
// each path's field violations must reach it unchanged.
func refusalCodes(t *testing.T, service *OrdersService) map[string]string {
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

	// A refusal naming fields raises ValidationError, any other APIError;
	// both carry the code as Code.
	_, err := service.Create(ctx, order, nil)
	var createCode string
	var validationErr *sdkerrors.ValidationError
	var apiErr *sdkerrors.APIError
	switch {
	case errors.As(err, &validationErr):
		createCode = validationErr.Code
	case errors.As(err, &apiErr):
		createCode = apiErr.Code
	default:
		t.Fatalf("create error %T %v, want a refusal with a code", err, err)
	}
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
	return map[string]string{
		"create":               createCode,
		"preview":              preview.Rejection.Code,
		"batch_create":         created.Results[0].Code,
		"batch_replace":        replaced.Results[0].Code,
		"batch_replace_status": status.Items[0].Code,
	}
}

func everyPath(code string) map[string]string {
	return map[string]string{
		"create": code, "preview": code, "batch_create": code, "batch_replace": code, "batch_replace_status": code,
	}
}

func TestOrderRefusalReadsOneCodeOnEveryPath(t *testing.T) {
	for _, wire := range []string{"binary", "json"} {
		t.Run(wire, func(t *testing.T) {
			got := refusalCodes(t, newRefusalService(t, &refusalHandler{code: orderv1.ErrorCode_ERROR_CODE_MIN_QTY}, wire))
			if want := everyPath("ERROR_CODE_MIN_QTY"); !reflect.DeepEqual(got, want) {
				t.Fatalf("codes\n got %v\nwant %v", got, want)
			}
		})
	}
}

func TestOrderRefusalThisSDKDoesNotKnowReadsTheSameOnEveryPath(t *testing.T) {
	for _, wire := range []string{"binary", "json"} {
		t.Run(wire, func(t *testing.T) {
			got := refusalCodes(t, newRefusalService(t, &refusalHandler{code: unknownRefusal}, wire))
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
