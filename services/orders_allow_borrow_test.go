package services

import (
	"context"
	"errors"
	"testing"

	sdkerrors "github.com/Fabric-Labs/polyester-sdk-go/errors"
	orders "github.com/Fabric-Labs/polyester-sdk-go/gen/orders/v1"
	"github.com/Fabric-Labs/polyester-sdk-go/models"
)

// AllowBorrow is sent on a create, a preview and each batch create item that
// sets it, and on no other.
func TestAllowBorrowIsSentOnlyWhereItIsSet(t *testing.T) {
	id, price := uint32(1), models.PriceFromDecimal("100")
	cash := models.CreateOrderRequest{SymbolID: &id, Side: "buy", OrderType: "limit", Price: &price, Qty: models.QtyFromDecimal("0.01")}
	borrow := cash
	borrow.AllowBorrow = true
	ctx := context.Background()
	for _, wire := range []string{"binary", "json"} {
		h := &readPreservationHandler{}
		factory, cats := newReadPreservationServices(t, h, wire)
		service := NewOrdersService(factory, cats, nil, nil, nil, nil, nil)
		for _, order := range []models.CreateOrderRequest{cash, borrow} {
			if _, err := service.Create(ctx, order, nil); err != nil {
				t.Fatal(err)
			}
			if _, err := service.Preview(ctx, order, nil); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := service.BatchCreate(ctx, nil, []models.CreateOrderRequest{borrow, cash}, nil, nil, nil); err != nil {
			t.Fatal(err)
		}
		var got []bool
		for _, call := range h.calls {
			switch req := call.(type) {
			case *orders.CreateOrderRequest:
				got = append(got, req.GetOrder().GetAllowBorrow())
			case *orders.PreviewOrderRequest:
				got = append(got, req.GetOrder().GetAllowBorrow())
			case *orders.BatchCreateOrdersRequest:
				for _, item := range req.GetItems() {
					got = append(got, item.GetAllowBorrow())
				}
			}
		}
		want := []bool{false, false, true, true, true, false}
		if len(got) != len(want) {
			t.Fatalf("%s: sent allow_borrow %v, want %v", wire, got, want)
		}
		for i := range want {
			if got[i] != want[i] {
				t.Fatalf("%s: sent allow_borrow %v, want %v", wire, got, want)
			}
		}
	}
}

// With attached risk, a create and a preview are refused before sending. A
// batch create item is sent as given, for the API to refuse alone.
func TestAllowBorrowWithAttachedRisk(t *testing.T) {
	id, price := uint32(1), models.PriceFromDecimal("100")
	order := models.CreateOrderRequest{
		SymbolID: &id, Side: "buy", OrderType: "limit", Price: &price, Qty: models.QtyFromDecimal("0.01"), AllowBorrow: true,
		AttachedRisk: &models.AttachedRiskInput{StopLoss: &models.RiskLegInput{TriggerPrice: models.PriceFromDecimal("90")}},
	}
	h := &readPreservationHandler{}
	factory, cats := newReadPreservationServices(t, h, "binary")
	service := NewOrdersService(factory, cats, nil, nil, nil, nil, nil)
	ctx := context.Background()
	_, createErr := service.Create(ctx, order, nil)
	_, previewErr := service.Preview(ctx, order, nil)
	for name, err := range map[string]error{"create": createErr, "preview": previewErr} {
		var refused *sdkerrors.ValidationError
		if !errors.As(err, &refused) || refused.Code != "ERROR_CODE_VALIDATION_ERROR" || len(refused.Violations) != 1 ||
			refused.Violations[0].FieldPath != "order.allow_borrow" || refused.Violations[0].RuleID != "no_attached_risk" {
			t.Errorf("%s: err = %T %+v, want ERROR_CODE_VALIDATION_ERROR at order.allow_borrow", name, err, err)
		}
	}
	if len(h.calls) != 0 {
		t.Fatalf("sent %d requests, want none", len(h.calls))
	}
	if _, err := service.BatchCreate(ctx, nil, []models.CreateOrderRequest{order}, nil, nil, nil); err != nil {
		t.Fatal(err)
	}
	item := h.calls[0].(*orders.BatchCreateOrdersRequest).GetItems()[0]
	if !item.GetAllowBorrow() || item.GetAttachedRisk().GetStopLoss() == nil {
		t.Fatalf("item %v, want it sent with allow_borrow and its stop-loss", item)
	}
}
