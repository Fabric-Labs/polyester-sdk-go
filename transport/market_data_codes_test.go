package transport

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"testing"

	"buf.build/gen/go/bufbuild/protovalidate/protocolbuffers/go/buf/validate"
	sdkerrors "github.com/Fabric-Labs/polyester-sdk-go/errors"
	marketdatav1 "github.com/Fabric-Labs/polyester-sdk-go/gen/marketdata/v1"
	orderbookv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/orderbook/v1"
	"google.golang.org/protobuf/proto"
)

const (
	marketDataRead = "/marketdata.v1.MarketDataService/GetCandles"
	heatmapRead    = "/marketdata.v1.HeatmapService/GetOrderbookHeatmap"
	orderBookRead  = "/orderbook.v1.OrderbookService/GetOrderBook"
)

// A market data, heatmap or order book read answered unavailable with one of
// its own 503 codes may be read again, over ConnectRPC and REST alike: the
// price band and auction codes from the reads that answer them. The same UNAVAILABLE from the orders service stays an unknown outcome.
func TestMarketReadUnavailableIsRetryable(t *testing.T) {
	for _, tc := range []struct {
		procedure string
		detail    proto.Message
		code      string
	}{
		{marketDataRead, &marketdatav1.ErrorDetail{Code: marketdatav1.ErrorCode_UNAVAILABLE}, "UNAVAILABLE"},
		{"/marketdata.v1.MarketDataService/GetPriceBand", &marketdatav1.ErrorDetail{Code: marketdatav1.ErrorCode_PRICE_BAND_STALE}, "PRICE_BAND_STALE"},
		{"/marketdata.v1.MarketDataService/GetPriceBand", &marketdatav1.ErrorDetail{Code: marketdatav1.ErrorCode_PRICE_BAND_UNKNOWN}, "PRICE_BAND_UNKNOWN"},
		{"/marketdata.v1.MarketDataService/GetAuction", &marketdatav1.ErrorDetail{Code: marketdatav1.ErrorCode_AUCTION_STALE}, "AUCTION_STALE"},
		{"/marketdata.v1.MarketDataService/GetAuction", &marketdatav1.ErrorDetail{Code: marketdatav1.ErrorCode_AUCTION_UNKNOWN}, "AUCTION_UNKNOWN"},
		{heatmapRead, &marketdatav1.ErrorDetail{Code: marketdatav1.ErrorCode_UNAVAILABLE}, "UNAVAILABLE"},
		{orderBookRead, &orderbookv1.ErrorDetail{Code: orderbookv1.ErrorCode_UNAVAILABLE}, "UNAVAILABLE"},
	} {
		t.Run(tc.procedure+"/"+tc.code, func(t *testing.T) {
			err := callProcedureAgainst(t, tc.procedure, 503, "application/json", connectBody(t, "unavailable", "try again", tc.detail))
			var server *sdkerrors.ServerError
			if !errors.As(err, &server) || server.Code != tc.code || classifiedAs(t, err) != restRetryLater {
				t.Fatalf("connect: %T %+v", err, err)
			}
			if err := problemAt(t, tc.procedure, 503, tc.code); classifiedAs(t, err) != restRetryLater {
				t.Fatalf("rest: %T %+v", err, err)
			}
		})
	}
	if err := problemAt(t, ordersWrite, 503, "UNAVAILABLE"); classifiedAs(t, err) != restUnknown {
		t.Fatalf("orders: %T %+v", err, err)
	}
}

// Named by the answer to any call but the read that answers it, a market data
// or order book code proves nothing, in a typed detail as in a REST problem: a
// write keeps an unknown outcome and is never retryable. The code is kept.
func TestMarketDataCodeProvesNothingOfAnotherCall(t *testing.T) {
	const cancel = "/orders.v1.OrdersService/CancelOrder"
	const batch = "/orders.v1.OrdersService/BatchCreateOrders"
	bandStale := &marketdatav1.ErrorDetail{Code: marketdatav1.ErrorCode_PRICE_BAND_STALE}
	bandUnknown := &marketdatav1.ErrorDetail{Code: marketdatav1.ErrorCode_PRICE_BAND_UNKNOWN}
	auctionStale := &marketdatav1.ErrorDetail{Code: marketdatav1.ErrorCode_AUCTION_STALE}
	auctionUnknown := &marketdatav1.ErrorDetail{Code: marketdatav1.ErrorCode_AUCTION_UNKNOWN}
	calls := map[string][]proto.Message{}
	for _, write := range []string{ordersWrite, cancel, batch, triggersWrite, withdrawWrite, transferWrite} {
		calls[write] = []proto.Message{
			bandStale, bandUnknown, auctionStale, auctionUnknown,
			&marketdatav1.ErrorDetail{Code: marketdatav1.ErrorCode_UNAVAILABLE},
			&orderbookv1.ErrorDetail{Code: orderbookv1.ErrorCode_UNAVAILABLE},
		}
	}
	calls[marketDataRead] = []proto.Message{bandStale, bandUnknown, auctionStale, auctionUnknown}
	calls[heatmapRead] = calls[marketDataRead]
	calls["/marketdata.v1.MarketDataService/GetPriceBand"] = []proto.Message{auctionStale, auctionUnknown}
	for procedure, details := range calls {
		for _, detail := range details {
			field := detail.ProtoReflect().Descriptor().Fields().ByName("code")
			code := string(field.Enum().Values().ByNumber(detail.ProtoReflect().Get(field).Enum()).Name())
			t.Run(procedure+"/"+code, func(t *testing.T) {
				for shape, err := range map[string]error{
					"connect": callProcedureAgainst(t, procedure, 503, "application/json", connectBody(t, "unavailable", code, detail)),
					"rest":    problemAt(t, procedure, 503, code),
				} {
					if got := classifiedAs(t, err); got != restUnknown {
						t.Errorf("%s: %T %+v reads %v", shape, err, err, got)
					}
				}
			})
		}
	}
}

// Any other code reads by its ConnectRPC status, and the error names it. The
// request validation detail that comes first keeps its field violations.
func TestMarketReadRefusalNamesItsCode(t *testing.T) {
	err := callProcedureAgainst(t, orderBookRead, 404, "application/json", connectBody(t, "not_found", "no such pair", &orderbookv1.ErrorDetail{Code: orderbookv1.ErrorCode_UNKNOWN_SYMBOL}))
	var api *sdkerrors.APIError
	if !errors.As(err, &api) || api.Code != "UNKNOWN_SYMBOL" || classifiedAs(t, err) != restDefinite {
		t.Fatalf("got %T %+v", err, err)
	}

	err = callProcedureAgainst(t, heatmapRead, 500, "application/json", connectBody(t, "internal", "failed", &marketdatav1.ErrorDetail{Code: marketdatav1.ErrorCode_INTERNAL_ERROR}))
	var server *sdkerrors.ServerError
	if !errors.As(err, &server) || server.Code != "INTERNAL_ERROR" || sdkerrors.IsRetryable(err) {
		t.Fatalf("got %T %+v", err, err)
	}

	details := []map[string]string{}
	field, rule := "depth", "enum.not_in"
	for _, detail := range []proto.Message{
		&validate.Violations{Violations: []*validate.Violation{{
			Field: &validate.FieldPath{Elements: []*validate.FieldPathElement{{FieldName: &field}}}, RuleId: &rule,
		}}},
		&marketdatav1.ErrorDetail{Code: marketdatav1.ErrorCode_INVALID_DEPTH},
	} {
		value, marshalErr := proto.Marshal(detail)
		if marshalErr != nil {
			t.Fatal(marshalErr)
		}
		details = append(details, map[string]string{
			"type": string(detail.ProtoReflect().Descriptor().FullName()), "value": base64.StdEncoding.EncodeToString(value),
		})
	}
	body, marshalErr := json.Marshal(map[string]any{"code": "invalid_argument", "message": "depth", "details": details})
	if marshalErr != nil {
		t.Fatal(marshalErr)
	}
	err = callProcedureAgainst(t, heatmapRead, 400, "application/json", string(body))
	var validation *sdkerrors.ValidationError
	if !errors.As(err, &validation) || validation.Code != "INVALID_DEPTH" || len(validation.Violations) != 1 || validation.Violations[0].FieldPath != "depth" {
		t.Fatalf("got %T %+v", err, err)
	}
}
