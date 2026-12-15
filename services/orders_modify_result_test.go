package services

import (
	"context"
	"errors"
	"net/http"
	"sync"
	"testing"

	"connectrpc.com/connect"
	"github.com/Fabric-Labs/polyester-sdk-go/auth"
	sdkerrors "github.com/Fabric-Labs/polyester-sdk-go/errors"
	orderv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/orders/v1"
	"github.com/Fabric-Labs/polyester-sdk-go/gen/orders/v1/ordersv1connect"
	"github.com/Fabric-Labs/polyester-sdk-go/internal/hardening"
	"github.com/Fabric-Labs/polyester-sdk-go/models"
	"github.com/Fabric-Labs/polyester-sdk-go/publicid"
	"github.com/Fabric-Labs/polyester-sdk-go/transport"
)

// modifyResultHandler answers GetModifyOrderResult with reply, echoing the
// requested request ID unless the reply names one, and records each request.
type modifyResultHandler struct {
	ordersv1connect.UnimplementedOrdersReadServiceHandler
	mu       sync.Mutex
	reply    func() (*orderv1.GetModifyOrderResultResponse, error)
	requests []*orderv1.GetModifyOrderResultRequest
}

func (h *modifyResultHandler) GetModifyOrderResult(_ context.Context, req *connect.Request[orderv1.GetModifyOrderResultRequest]) (*connect.Response[orderv1.GetModifyOrderResultResponse], error) {
	h.mu.Lock()
	h.requests = append(h.requests, req.Msg)
	h.mu.Unlock()
	msg, err := h.reply()
	if err != nil {
		return nil, err
	}
	if msg.RequestId == "" {
		msg.RequestId = req.Msg.GetRequestId()
	}
	return connect.NewResponse(msg), nil
}

func (h *modifyResultHandler) sent() []*orderv1.GetModifyOrderResultRequest {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]*orderv1.GetModifyOrderResultRequest(nil), h.requests...)
}

func newModifyResultService(t *testing.T, reply func() (*orderv1.GetModifyOrderResultResponse, error)) (*OrdersService, *modifyResultHandler) {
	t.Helper()
	handler := &modifyResultHandler{reply: reply}
	mux := http.NewServeMux()
	path, h := ordersv1connect.NewOrdersReadServiceHandler(handler)
	mux.Handle(path, h)
	srv := hardening.NewTestServer(mux)
	t.Cleanup(srv.Close)
	creds, err := auth.LoadCredentials("ak_test", auth.GenerateEd25519Keypair().SecretKeyHex.Reveal(), false)
	if err != nil {
		t.Fatal(err)
	}
	cfg := transport.DefaultConfig()
	cfg.APIURL = srv.URL
	return NewOrdersService(transport.NewFactory(cfg, creds, nil), nil, nil, nil, nil, nil, nil), handler
}

func answered(result *orderv1.ModifyOrderResponse) func() (*orderv1.GetModifyOrderResultResponse, error) {
	return func() (*orderv1.GetModifyOrderResultResponse, error) {
		return &orderv1.GetModifyOrderResultResponse{
			Phase:  orderv1.ModifyOrderResultPhase_MODIFY_ORDER_RESULT_PHASE_ANSWERED,
			Result: result,
		}, nil
	}
}

// GetModifyResult reads a modification's result by its request ID: in flight
// with no result, or answered with the applied or rejected modification.
func TestGetModifyResultPhases(t *testing.T) {
	ctx := context.Background()
	takeProfit := uint64(77)

	svc, handler := newModifyResultService(t, func() (*orderv1.GetModifyOrderResultResponse, error) {
		return &orderv1.GetModifyOrderResultResponse{Phase: orderv1.ModifyOrderResultPhase_MODIFY_ORDER_RESULT_PHASE_IN_FLIGHT}, nil
	})
	sub := publicid.Format(publicid.Account, 42)
	got, err := svc.GetModifyResult(ctx, nil, "mm-quote-7:refresh/42", &sub)
	if err != nil || got.RequestID != "mm-quote-7:refresh/42" || got.Phase != "in_flight" || got.Result != nil {
		t.Fatalf("in flight = %+v, err = %v", got, err)
	}
	sent := handler.sent()
	if len(sent) != 1 || sent[0].GetRequestId() != "mm-quote-7:refresh/42" || sent[0].GetSubaccountId() != 42 {
		t.Fatalf("sent %v", sent)
	}

	svc, _ = newModifyResultService(t, answered(&orderv1.ModifyOrderResponse{
		ActionTaken: orderv1.ModifyActionTaken_REPLACED, OldOrderId: 10, FinalOrderId: 11,
		TakeProfitTriggerId: &takeProfit, TsNs: 1_700_000_000_000_000_001,
	}))
	got, err = svc.GetModifyResult(ctx, nil, "r-1", nil)
	if err != nil || got.Phase != "answered" || got.Result == nil {
		t.Fatalf("applied = %+v, err = %v", got, err)
	}
	if r := got.Result; r.ActionTaken != "replaced" || r.OldOrderID != publicid.Format(publicid.Order, 10) || r.FinalOrderID != publicid.Format(publicid.Order, 11) || r.TakeProfitTriggerID != publicid.Format(publicid.Trigger, 77) || r.Code != "" || r.TsNs != 1_700_000_000_000_000_001 {
		t.Fatalf("applied result = %+v", *r)
	}

	// A rejected modification is an answer too: no action, and its code,
	// named as every order path names a refusal: the full ErrorCode name.
	for sent, want := range map[string]string{
		"MIN_QTY":                    "ERROR_CODE_MIN_QTY",
		"ERROR_CODE_POST_ONLY_CROSS": "ERROR_CODE_POST_ONLY_CROSS",
		"SOME_FUTURE_CODE":           "SOME_FUTURE_CODE",
	} {
		svc, _ = newModifyResultService(t, answered(&orderv1.ModifyOrderResponse{Code: sent, TsNs: 5}))
		got, err = svc.GetModifyResult(ctx, nil, "r-2", nil)
		if err != nil || got.Phase != "answered" || got.Result == nil || got.Result.ActionTaken != "" || got.Result.Code != want || got.Result.OldOrderID != "" {
			t.Fatalf("rejected %q = %+v, err = %v, want code %q", sent, got, err, want)
		}
	}
}

// A request ID that ModifyOrder would refuse is refused before sending.
func TestGetModifyResultRefusesABadRequestIDBeforeSending(t *testing.T) {
	svc, handler := newModifyResultService(t, answered(&orderv1.ModifyOrderResponse{Code: "MIN_QTY"}))
	long := make([]byte, 65)
	for i := range long {
		long[i] = 'a'
	}
	for _, id := range []string{"", " r-1", "r-1 ", "r 1", "r#1", string(long)} {
		_, err := svc.GetModifyResult(context.Background(), nil, id, nil)
		var validation *sdkerrors.ValidationError
		if !errors.As(err, &validation) {
			t.Fatalf("request ID %q: err = %v, want a ValidationError", id, err)
		}
	}
	if n := len(handler.sent()); n != 0 {
		t.Fatalf("sent %d requests", n)
	}
}

// NOT_FOUND stays a not-found answer, never read as a rejection; UNAVAILABLE,
// a generic code that can follow a forwarded write, reads as an unknown
// outcome on any call (on this read nothing was written). A reply that breaks the contract is a ResponseContractError.
func TestGetModifyResultErrorsAndContract(t *testing.T) {
	ctx := context.Background()
	svc, _ := newModifyResultService(t, func() (*orderv1.GetModifyOrderResultResponse, error) {
		return nil, connect.NewError(connect.CodeNotFound, errors.New("no modify result under this request ID"))
	})
	_, err := svc.GetModifyResult(ctx, nil, "r-1", nil)
	var apiErr *sdkerrors.APIError
	if !errors.As(err, &apiErr) || apiErr.Code != connect.CodeNotFound.String() || sdkerrors.IsRetryable(err) {
		t.Fatalf("NOT_FOUND = %T %v", err, err)
	}

	svc, _ = newModifyResultService(t, func() (*orderv1.GetModifyOrderResultResponse, error) {
		err := connect.NewError(connect.CodeUnavailable, errors.New("The result cannot be established yet; retry the request."))
		detail, detailErr := connect.NewErrorDetail(&orderv1.ErrorDetail{Code: orderv1.ErrorCode_ERROR_CODE_UNAVAILABLE})
		if detailErr != nil {
			return nil, detailErr
		}
		err.AddDetail(detail)
		return nil, err
	})
	if _, err = svc.GetModifyResult(ctx, nil, "r-1", nil); sdkerrors.IsRetryable(err) || !sdkerrors.MutationOutcomeUnknown(err) {
		t.Fatalf("UNAVAILABLE = %T %v, want an unknown outcome", err, err)
	}

	for name, reply := range map[string]func() (*orderv1.GetModifyOrderResultResponse, error){
		"another request ID": func() (*orderv1.GetModifyOrderResultResponse, error) {
			return &orderv1.GetModifyOrderResultResponse{RequestId: "r-other", Phase: orderv1.ModifyOrderResultPhase_MODIFY_ORDER_RESULT_PHASE_IN_FLIGHT}, nil
		},
		"answered without a result": answered(nil),
		"no phase": func() (*orderv1.GetModifyOrderResultResponse, error) {
			return &orderv1.GetModifyOrderResultResponse{}, nil
		},
		"applied without its order IDs": answered(&orderv1.ModifyOrderResponse{ActionTaken: orderv1.ModifyActionTaken_AMENDED}),
		"neither applied nor rejected":  answered(&orderv1.ModifyOrderResponse{}),
	} {
		svc, _ = newModifyResultService(t, reply)
		_, err = svc.GetModifyResult(ctx, nil, "r-1", nil)
		var contract *sdkerrors.ResponseContractError
		if !errors.As(err, &contract) {
			t.Fatalf("%s: err = %T %v, want a ResponseContractError", name, err, err)
		}
	}
}

// The decoded read is the exported model.
var _ = func(r models.ModifyOrderResultRead) *models.ModifyOrderResult { return r.Result }
