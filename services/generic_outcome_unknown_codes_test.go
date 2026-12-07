package services

import (
	"context"
	"errors"
	"net/http"
	"testing"

	"connectrpc.com/connect"
	sdkerrors "github.com/Fabric-Labs/polyester-sdk-go/errors"
	orderv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/orders/v1"
	"github.com/Fabric-Labs/polyester-sdk-go/gen/orders/v1/ordersv1connect"
	"github.com/Fabric-Labs/polyester-sdk-go/internal/hardening"
)

type genericCreateFailure struct {
	ordersv1connect.UnimplementedOrdersServiceHandler
	code orderv1.ErrorCode
}

func (h *genericCreateFailure) CreateOrder(context.Context, *connect.Request[orderv1.CreateOrderRequest]) (*connect.Response[orderv1.CreateOrderResponse], error) {
	refusal := connect.NewError(connect.CodeUnavailable, errors.New("failed"))
	detail, err := connect.NewErrorDetail(&orderv1.ErrorDetail{Code: h.code})
	if err != nil {
		return nil, err
	}
	refusal.AddDetail(detail)
	return nil, refusal
}

// Orders ERROR_CODE_UNAVAILABLE and ERROR_CODE_UPSTREAM_ERROR are generic
// codes the orders service also answers after it forwarded a write: a create
// answered with either may have been placed, so it is never reported
// retryable. Read it back, or send it again with the same client order ID.
func TestCreateAnsweredWithAGenericOrdersCodeHasAnUnknownOutcome(t *testing.T) {
	for _, code := range []orderv1.ErrorCode{orderv1.ErrorCode_ERROR_CODE_UNAVAILABLE, orderv1.ErrorCode_ERROR_CODE_UPSTREAM_ERROR} {
		t.Run(code.String(), func(t *testing.T) {
			mux := http.NewServeMux()
			path, handler := ordersv1connect.NewOrdersServiceHandler(&genericCreateFailure{code: code})
			mux.Handle(path, handler)
			orders, _ := newServicesFor(t, hardening.NewTestServer(mux), "binary")
			_, err := orders.Create(context.Background(), belowMinimum(), nil)
			var serverErr *sdkerrors.ServerError
			if !errors.As(err, &serverErr) || serverErr.Code != code.String() {
				t.Fatalf("error %T %+v", err, err)
			}
			if sdkerrors.IsRetryable(err) || !sdkerrors.MutationOutcomeUnknown(err) {
				t.Fatalf("retryable=%v outcomeUnknown=%v, want false and true", sdkerrors.IsRetryable(err), sdkerrors.MutationOutcomeUnknown(err))
			}
		})
	}
}
