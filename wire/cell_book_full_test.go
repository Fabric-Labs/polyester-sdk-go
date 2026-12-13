package wire

import (
	"errors"
	"testing"

	"connectrpc.com/connect"
	sdkerrors "github.com/Fabric-Labs/polyester-sdk-go/errors"
	orderv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/orders/v1"
	"github.com/Fabric-Labs/polyester-sdk-go/internal/ordercode"
)

// ERROR_CODE_CELL_BOOK_FULL (338), which the generated orders/v1 does not
// name yet, answered unavailable is a refusal that changed nothing, to retry
// with backoff, as PAIR_BACKLOGGED is: never an unknown outcome or a future
// code. Under another status it keeps its name.
func TestCellBookFullIsARetryableRefusal(t *testing.T) {
	detail := &orderv1.ErrorDetail{Code: orderv1.ErrorCode(338)}
	if label := futureCodeLabel(detail); label != "" {
		t.Fatalf("read as a future code: %q", label)
	}
	mapped := func(code connect.Code) error {
		err := connect.NewError(code, errors.New("book full"))
		encoded, detailErr := connect.NewErrorDetail(detail)
		if detailErr != nil {
			t.Fatal(detailErr)
		}
		err.AddDetail(encoded)
		return MapConnectError(err)
	}
	unavailable := mapped(connect.CodeUnavailable)
	var server *sdkerrors.ServerError
	if !errors.As(unavailable, &server) || server.Code != ordercode.CellBookFull {
		t.Fatalf("%T %+v", unavailable, unavailable)
	}
	if !sdkerrors.IsRetryable(unavailable) || sdkerrors.MutationOutcomeUnknown(unavailable) {
		t.Fatalf("retryable=%v unknown=%v", sdkerrors.IsRetryable(unavailable), sdkerrors.MutationOutcomeUnknown(unavailable))
	}
	precondition := mapped(connect.CodeFailedPrecondition)
	var api *sdkerrors.APIError
	if !errors.As(precondition, &api) || api.Code != ordercode.CellBookFull {
		t.Fatalf("%T %+v", precondition, precondition)
	}
}
