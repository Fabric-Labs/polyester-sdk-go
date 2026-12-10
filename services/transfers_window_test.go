package services

import (
	"context"
	stderrors "errors"
	"testing"

	sdkerrors "github.com/Fabric-Labs/polyester-sdk-go/errors"
)

// One call reads at most 31 days of transfers: a Since and an Until further
// apart, by one microsecond or more, are refused before sending with the
// ledger's ERROR_CODE_TIME_RANGE_TOO_LONG. Exactly 31 days, a Since alone
// however far back (the server ends its window at its own clock) and an
// Until of 0 (the empty page) are sent.
func TestTransfersListWithRefusesARangeOver31Days(t *testing.T) {
	const days31 = int64(31 * 24 * 60 * 60 * 1_000_000)
	until := int64(1_700_000_000_000_000)
	h := &readPreservationHandler{}
	factory, _ := newReadPreservationServices(t, h, "binary")
	service := NewTransfersService(factory, nil, nil, nil)
	for _, since := range []int64{until - days31 - 1, 1} {
		_, err := service.ListWith(context.Background(), ListTransfersParams{Since: &since, Until: &until})
		var validation *sdkerrors.ValidationError
		if !stderrors.As(err, &validation) || validation.Code != "ERROR_CODE_TIME_RANGE_TOO_LONG" || sdkerrors.IsRetryable(err) {
			t.Fatalf("%d: %T %+v", since, err, err)
		}
	}
	if len(h.calls) != 0 {
		t.Fatalf("a refused range was sent: %d calls", len(h.calls))
	}
	exact, far, zero := until-days31, int64(1), int64(0)
	for _, params := range []ListTransfersParams{{Since: &exact, Until: &until}, {Since: &far}, {Since: &far, Until: &zero}} {
		if _, err := service.ListWith(context.Background(), params); err != nil {
			t.Fatal(err)
		}
	}
	if len(h.calls) != 3 {
		t.Fatalf("calls = %d, want 3", len(h.calls))
	}
}
