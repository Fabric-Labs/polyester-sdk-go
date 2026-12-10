package transport

import (
	"encoding/base64"
	"errors"
	"net/http"
	"testing"

	"connectrpc.com/connect"
	sdkerrors "github.com/Fabric-Labs/polyester-sdk-go/errors"
	marketdatav1 "github.com/Fabric-Labs/polyester-sdk-go/gen/marketdata/v1"
	"google.golang.org/protobuf/proto"
)

const marketDataReason = "page_token does not match request"

// A market data refusal the caller can correct carries a
// marketdata.v1.ErrorDetail: its reason is the server's text, for display;
// the error's message stays the stable code to branch on, and its type the
// one its ConnectRPC code maps to.
func TestMarketDataRefusalExposesItsReason(t *testing.T) {
	for _, tc := range []struct {
		code   connect.Code
		stable string
	}{
		{connect.CodeInvalidArgument, "PAGE_TOKEN_INVALID"},
		{connect.CodeInvalidArgument, "INVALID_ARGUMENT"},
		{connect.CodeInvalidArgument, "BAD_REQUEST"},
		{connect.CodeNotFound, "UNKNOWN_SYMBOL"},
		{connect.CodeNotFound, "NOT_FOUND"},
	} {
		err := connect.NewError(tc.code, errors.New(tc.stable))
		detail, detailErr := connect.NewErrorDetail(&marketdatav1.ErrorDetail{Reason: marketDataReason})
		if detailErr != nil {
			t.Fatal(detailErr)
		}
		err.AddDetail(detail)
		mapped := MapError(err)
		if got := sdkerrors.Reason(mapped); got != marketDataReason {
			t.Fatalf("%s: Reason = %q (%T %+v)", tc.stable, got, mapped, mapped)
		}
		if mapped.Error() != tc.stable {
			t.Fatalf("%s: message %q", tc.stable, mapped.Error())
		}
	}
	if got := sdkerrors.Reason(MapError(connect.NewError(connect.CodeInvalidArgument, errors.New("PAGE_TOKEN_INVALID")))); got != "" {
		t.Fatalf("without the detail: Reason = %q", got)
	}
}

// The reason reaches the error over the wire: a ConnectRPC answer as the
// market data service writes it, the stable code as its message and the
// reason in its typed detail.
func TestMarketDataReasonOverTheWire(t *testing.T) {
	value, err := proto.Marshal(&marketdatav1.ErrorDetail{Reason: marketDataReason})
	if err != nil {
		t.Fatal(err)
	}
	mapped := callProcedureAgainst(t, "/marketdata.v1.MarketDataService/GetTrades", http.StatusBadRequest, "application/json",
		`{"code":"invalid_argument","message":"PAGE_TOKEN_INVALID","details":[{"type":"marketdata.v1.ErrorDetail","value":"`+
			base64.RawStdEncoding.EncodeToString(value)+`"}]}`)
	var validation *sdkerrors.ValidationError
	if !errors.As(mapped, &validation) || validation.Reason != marketDataReason || mapped.Error() != "PAGE_TOKEN_INVALID" {
		t.Fatalf("%T %+v", mapped, mapped)
	}
}
