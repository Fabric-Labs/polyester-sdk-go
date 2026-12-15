package services

import (
	"context"
	stderrors "errors"
	"testing"

	sdkerrors "github.com/Fabric-Labs/polyester-sdk-go/errors"
	"github.com/Fabric-Labs/polyester-sdk-go/models"
	"github.com/Fabric-Labs/polyester-sdk-go/publicid"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
)

func sentLineage(t *testing.T, msg proto.Message) (uint64, bool) {
	t.Helper()
	field := msg.ProtoReflect().Descriptor().Fields().ByName(protoreflect.Name("lineage_id"))
	if field == nil {
		t.Fatalf("%s has no lineage_id", msg.ProtoReflect().Descriptor().FullName())
	}
	if !msg.ProtoReflect().Has(field) {
		return 0, false
	}
	return msg.ProtoReflect().Get(field).Uint(), true
}

// ListOpen and ListHistory send a lineage filter as the contract's
// lineage_id, the logical order's lineage ID; without one they send none.
func TestOrdersListsSendTheLineageFilter(t *testing.T) {
	factory, captures := scopeCaptureFactory(t)
	orders := NewOrdersService(factory, auditCatalog(t), nil, nil, nil, nil, nil)
	ctx := context.Background()
	lineage := publicid.Format(publicid.Order, 1234567890123456789)

	_, _ = orders.ListOpen(ctx, nil, nil, nil, nil, false, false, nil, models.ListOpenOrdersOptions{LineageID: &lineage})
	if id, ok := sentLineage(t, <-captures); !ok || id != 1234567890123456789 {
		t.Fatalf("GetOpenOrders lineage_id = %d, %v", id, ok)
	}
	_, _ = orders.ListHistory(ctx, nil, nil, nil, nil, nil, 100, false, false, nil, models.ListOrderHistoryOptions{LineageID: &lineage})
	if id, ok := sentLineage(t, <-captures); !ok || id != 1234567890123456789 {
		t.Fatalf("GetOrderHistory lineage_id = %d, %v", id, ok)
	}
	_, _ = orders.ListOpen(ctx, nil, nil, nil, nil, false, false, nil)
	if _, ok := sentLineage(t, <-captures); ok {
		t.Fatal("GetOpenOrders sent a lineage_id without a filter")
	}
	_, _ = orders.ListHistory(ctx, nil, nil, nil, nil, nil, 100, false, false, nil)
	if _, ok := sentLineage(t, <-captures); ok {
		t.Fatal("GetOrderHistory sent a lineage_id without a filter")
	}
}

// A lineage ID that is not an order ID, or zero, is refused before sending,
// and so are two option values.
func TestOrdersListsRefuseABadLineageFilter(t *testing.T) {
	factory, captures := scopeCaptureFactory(t)
	orders := NewOrdersService(factory, auditCatalog(t), nil, nil, nil, nil, nil)
	ctx := context.Background()
	for _, id := range []string{"", "0", "not-an-id!"} {
		_, openErr := orders.ListOpen(ctx, nil, nil, nil, nil, false, false, nil, models.ListOpenOrdersOptions{LineageID: &id})
		_, historyErr := orders.ListHistory(ctx, nil, nil, nil, nil, nil, 100, false, false, nil, models.ListOrderHistoryOptions{LineageID: &id})
		for name, err := range map[string]error{"ListOpen": openErr, "ListHistory": historyErr} {
			var validation *sdkerrors.ValidationError
			if !stderrors.As(err, &validation) {
				t.Fatalf("%s lineage %q: err = %T %v, want a validation error", name, id, err, err)
			}
		}
	}
	_, err := orders.ListOpen(ctx, nil, nil, nil, nil, false, false, nil, models.ListOpenOrdersOptions{}, models.ListOpenOrdersOptions{})
	var validation *sdkerrors.ValidationError
	if !stderrors.As(err, &validation) {
		t.Fatalf("two options: err = %T %v", err, err)
	}
	select {
	case msg := <-captures:
		t.Fatalf("sent %v, want nothing", msg)
	default:
	}
}
