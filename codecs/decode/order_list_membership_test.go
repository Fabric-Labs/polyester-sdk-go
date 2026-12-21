package decode_test

import (
	"testing"

	orderv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/orders/v1"
	"github.com/Fabric-Labs/polyester-sdk-go/models"
	"github.com/Fabric-Labs/polyester-sdk-go/publicid"
)

// An order an order list placed names its list and its role in it on every
// order read; an order no list placed has no membership.
func TestOrderReadsNameTheirOrderList(t *testing.T) {
	const listID = ^uint64(0) - 4
	for _, tc := range []struct {
		role orderv1.OrderListRole
		want string
	}{
		{orderv1.OrderListRole_LIST_WORKING, "working"},
		{orderv1.OrderListRole_LIST_PENDING, "pending"},
		// A role newer than this SDK.
		{orderv1.OrderListRole(7), "unknown(7)"},
	} {
		msg := &orderv1.Order{
			OrderId:   11,
			SymbolId:  1,
			Status:    orderv1.OrderStatus_CANCELED,
			OrderList: &orderv1.OrderListMembership{OrderListId: listID, Role: tc.role},
		}
		want := models.OrderListMembership{OrderListID: publicid.Format(publicid.OrderList, listID), Role: tc.want}
		for path, order := range orderReadPaths(msg) {
			if order.OrderList == nil || *order.OrderList != want {
				t.Errorf("%s: OrderList = %+v; want %+v", path, order.OrderList, want)
			}
		}
	}

	plain := &orderv1.Order{OrderId: 12, SymbolId: 1, Status: orderv1.OrderStatus_PENDING}
	for path, order := range orderReadPaths(plain) {
		if order.OrderList != nil {
			t.Errorf("%s: OrderList = %+v; want nil", path, order.OrderList)
		}
		if _, ok := orderJSON(t, order)["order_list"]; ok {
			t.Errorf("%s: JSON carries order_list for an order no list placed", path)
		}
	}
}
