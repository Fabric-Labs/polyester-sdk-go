package services

import (
	"context"
	stderrors "errors"
	"strings"
	"testing"

	sdkerrors "github.com/Fabric-Labs/polyester-sdk-go/errors"
	orderv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/orders/v1"
	triggersv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/triggers/v1"
	"github.com/Fabric-Labs/polyester-sdk-go/models"
)

// A client list ID refused before sending carries the violation the API's
// request validation reports for it at the caller's own field: the order
// list read and create take one pattern, ^[A-Za-z0-9._:/-]{1,36}$; a trigger
// list's filter takes a minimum and maximum length and a pattern.
func TestClientListIDRefusalsCarryTheirRequestsViolation(t *testing.T) {
	service := newOrderListService(t, &orderListHandler{list: otocoFixture()})
	ctx := context.Background()
	code := orderv1.ErrorCode_ERROR_CODE_CLIENT_LIST_ID_INVALID.String()
	check := func(name string, err error, rule, text string) {
		t.Helper()
		var validation *sdkerrors.ValidationError
		if !stderrors.As(err, &validation) || validation.Code != code {
			t.Fatalf("%s: got %v, want %s", name, err, code)
		}
		want := sdkerrors.FieldViolation{FieldPath: "client_list_id", RuleID: rule, Message: text}
		if len(validation.Violations) != 1 || validation.Violations[0] != want {
			t.Fatalf("%s: violations %+v, want [%+v]", name, validation.Violations, want)
		}
	}
	orderListPattern := "does not match regex pattern `^[A-Za-z0-9._:/-]{1,36}$`"
	for _, id := range []string{"", "bad id", strings.Repeat("a", 37)} {
		_, err := service.GetOrderList(ctx, nil, nil, &id, nil)
		check("GetOrderList "+id, err, "string.pattern", orderListPattern)
		_, err = service.CreateOrderList(ctx, nil, otoList(&id), nil)
		check("CreateOrderList "+id, err, "string.pattern", orderListPattern)
	}
	for id, want := range map[string][2]string{
		"":                      {"string.min_len", "must be at least 1 characters"},
		strings.Repeat("a", 37): {"string.max_len", "must be at most 36 characters"},
		"bad id":                {"string.pattern", "does not match regex pattern `^[A-Za-z0-9._:/-]+$`"},
	} {
		err := applyListTriggersOptions(&triggersv1.ListTriggersRequest{}, models.ListTriggersOptions{ClientListID: &id})
		check("ListTriggers "+id, err, want[0], want[1])
	}
}
