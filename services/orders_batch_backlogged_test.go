package services

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"testing"

	"github.com/Fabric-Labs/polyester-sdk-go/auth"
	"github.com/Fabric-Labs/polyester-sdk-go/catalogs"
	sdkerrors "github.com/Fabric-Labs/polyester-sdk-go/errors"
	orderv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/orders/v1"
	"github.com/Fabric-Labs/polyester-sdk-go/internal/hardening"
	"github.com/Fabric-Labs/polyester-sdk-go/models"
	"github.com/Fabric-Labs/polyester-sdk-go/publicid"
	"github.com/Fabric-Labs/polyester-sdk-go/transport"
	"google.golang.org/protobuf/proto"
)

// refusedOrderCalls returns the order writes against a server that answers
// every request 503 with body and Retry-After 3.
func refusedOrderCalls(t *testing.T, contentType, body string) map[string]func() error {
	t.Helper()
	return orderCallsAnswered(t, http.StatusServiceUnavailable, contentType, body)
}

// orderCallsAnswered returns the order writes against a server that answers
// every request status with body and Retry-After 3.
func orderCallsAnswered(t *testing.T, status int, contentType, body string) map[string]func() error {
	t.Helper()
	srv := hardening.NewTestServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", contentType)
		w.Header().Set("Retry-After", "3")
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)
	creds, err := auth.LoadCredentials("ak_test", auth.GenerateEd25519Keypair().SecretKeyHex.Reveal(), false)
	if err != nil {
		t.Fatal(err)
	}
	cfg := transport.DefaultConfig()
	cfg.APIURL = srv.URL
	cats := catalogs.NewManager()
	if err := cats.HydrateSpotConfig(map[string]any{"pairs": []any{map[string]any{
		"symbol": "BTC-USDT", "symbol_id": float64(1), "base_quantity_scale": float64(8),
	}}}); err != nil {
		t.Fatal(err)
	}
	service := NewOrdersService(transport.NewFactory(cfg, creds, nil), cats, nil, nil, nil, nil, nil)
	ctx := context.Background()
	symbolID, symbol := uint32(1), "BTC-USDT"
	price := models.PriceFromDecimal("100")
	order := models.CreateOrderRequest{SymbolID: &symbolID, Side: "buy", OrderType: "limit", Price: &price, Qty: models.QtyFromDecimal("0.01")}
	key := models.OrderKeyByID(publicid.Format(publicid.Order, 42))
	return map[string]func() error{
		"BatchCreate": func() error {
			_, err := service.BatchCreate(ctx, nil, []models.CreateOrderRequest{order, order}, nil, nil, nil)
			return err
		},
		"BatchCancel": func() error {
			_, err := service.BatchCancel(ctx, nil, []models.BatchCancelItem{{Key: key}}, nil, nil)
			return err
		},
		"Create": func() error {
			_, err := service.Create(ctx, order, nil)
			return err
		},
		"Cancel": func() error {
			_, err := service.Cancel(ctx, nil, key, &symbol, nil, nil)
			return err
		},
	}
}

// orderRefusalBodies are the forms in which a 503 answer names an order code.
func orderRefusalBodies(t *testing.T, code orderv1.ErrorCode) map[string][2]string {
	t.Helper()
	return map[string][2]string{
		"typed":   {"application/json", connectUnavailableBody(t, "orders.v1.ErrorDetail", &orderv1.ErrorDetail{Code: code})},
		"message": {"application/json", `{"code":"unavailable","message":"` + code.String() + `"}`},
		"problem": {"application/problem+json", `{"code":"` + code.String()[len("ERROR_CODE_"):] + `","status":503,"detail":"try again"}`},
	}
}

// A backlog refusal of a whole batch create or cancel does not prove that
// nothing applied, since other items may be in effect: its outcome is unknown
// and it is not retryable. The same answer to a single-order call is a
// retryable refusal that changed nothing.
func TestABacklogLeavesOnlyABatchOutcomeUnknown(t *testing.T) {
	for _, code := range []orderv1.ErrorCode{
		orderv1.ErrorCode_ERROR_CODE_PAIR_BACKLOGGED,
		orderv1.ErrorCode_ERROR_CODE_CELL_BACKLOGGED,
		orderv1.ErrorCode_ERROR_CODE_SHARD_BACKLOGGED,
	} {
		for form, body := range orderRefusalBodies(t, code) {
			for name, call := range refusedOrderCalls(t, body[0], body[1]) {
				t.Run(code.String()+"/"+form+"/"+name, func(t *testing.T) {
					err := call()
					unknown := name == "BatchCreate" || name == "BatchCancel"
					if sdkerrors.MutationOutcomeUnknown(err) != unknown || sdkerrors.IsRetryable(err) == unknown {
						t.Fatalf("%T %v: MutationOutcomeUnknown = %t, IsRetryable = %t; want %t, %t", err, err,
							sdkerrors.MutationOutcomeUnknown(err), sdkerrors.IsRetryable(err), unknown, !unknown)
					}
					var server *sdkerrors.ServerError
					if !errors.As(err, &server) || server.AdmissionRefused == unknown || server.OutcomeUnknown != unknown {
						t.Fatalf("%T %+v, want a ServerError with OutcomeUnknown %t", err, err, unknown)
					}
					delay := sdkerrors.RetryAfter(err)
					if server.Code != code.String() || server.Msg == "" || sdkerrors.AnswerStatus(err) != http.StatusServiceUnavailable || delay == nil || *delay != 3 {
						t.Fatalf("%+v, retry after %v: want the answer's code, message, status and Retry-After", server, delay)
					}
				})
			}
		}
	}
}

// The status changes nothing: a backlog code refusing a whole batch leaves the
// outcome unknown at each, 501 included, where the code comes in an
// *errors.NotImplementedError, and the error keeps it.
func TestABacklogLeavesABatchUnknownAtEveryStatus(t *testing.T) {
	for _, code := range []orderv1.ErrorCode{
		orderv1.ErrorCode_ERROR_CODE_PAIR_BACKLOGGED,
		orderv1.ErrorCode_ERROR_CODE_CELL_BACKLOGGED,
		orderv1.ErrorCode_ERROR_CODE_SHARD_BACKLOGGED,
	} {
		for status, connectCode := range map[int]string{
			400: "failed_precondition", 401: "unauthenticated", 403: "permission_denied", 404: "not_found", 409: "aborted", 412: "failed_precondition",
			422: "invalid_argument", 429: "resource_exhausted", 500: "internal", 501: "unimplemented", 502: "unavailable", 503: "unavailable", 504: "unavailable",
		} {
			typed := strings.Replace(connectUnavailableBody(t, "orders.v1.ErrorDetail", &orderv1.ErrorDetail{Code: code}), `"unavailable"`, strconv.Quote(connectCode), 1)
			for form, body := range map[string][2]string{
				"typed":   {"application/json", typed},
				"problem": {"application/problem+json", fmt.Sprintf(`{"code":%q,"status":%d,"detail":"try again"}`, strings.TrimPrefix(code.String(), "ERROR_CODE_"), status)},
			} {
				if form == "typed" && !strings.Contains(typed, connectCode) {
					t.Fatalf("the body names no %s: %s", connectCode, typed)
				}
				calls := orderCallsAnswered(t, status, body[0], body[1])
				for _, name := range []string{"BatchCreate", "BatchCancel"} {
					err := calls[name]()
					var server *sdkerrors.ServerError
					if !sdkerrors.MutationOutcomeUnknown(err) || sdkerrors.IsRetryable(err) || !errors.As(err, &server) ||
						(status != 504 && server.Code != code.String()) || sdkerrors.AnswerStatus(err) != status {
						t.Errorf("%s %s %s at %d: %T %+v, want an unknown outcome that keeps the code", name, form, code, status, err, err)
					}
				}
			}
		}
	}
}

// A backlog code refusing a whole batch leaves the outcome unknown whatever
// other orders detail comes with it, retryable or final, in either order.
func TestABacklogBesideAnotherDetailLeavesABatchUnknown(t *testing.T) {
	for _, code := range []orderv1.ErrorCode{
		orderv1.ErrorCode_ERROR_CODE_PAIR_BACKLOGGED,
		orderv1.ErrorCode_ERROR_CODE_CELL_BACKLOGGED,
		orderv1.ErrorCode_ERROR_CODE_SHARD_BACKLOGGED,
	} {
		for _, other := range []orderv1.ErrorCode{
			orderv1.ErrorCode_ERROR_CODE_POLICY_UNAVAILABLE, orderv1.ErrorCode_ERROR_CODE_ORDER_SEQUENCE_EXHAUSTED,
			orderv1.ErrorCode_ERROR_CODE_INSUFFICIENT_FUNDS,
		} {
			for status, connectCode := range map[int]string{400: "failed_precondition", 429: "resource_exhausted", 503: "unavailable", 504: "deadline_exceeded"} {
				for _, codes := range [][]orderv1.ErrorCode{{code, other}, {other, code}} {
					details := make([]map[string]string, 0, len(codes))
					for _, each := range codes {
						value, err := proto.Marshal(&orderv1.ErrorDetail{Code: each})
						if err != nil {
							t.Fatal(err)
						}
						details = append(details, map[string]string{"type": "orders.v1.ErrorDetail", "value": base64.RawStdEncoding.EncodeToString(value)})
					}
					body, err := json.Marshal(map[string]any{"code": connectCode, "message": "try again", "details": details})
					if err != nil {
						t.Fatal(err)
					}
					calls := orderCallsAnswered(t, status, "application/json", string(body))
					for _, name := range []string{"BatchCreate", "BatchCancel"} {
						err := calls[name]()
						var server *sdkerrors.ServerError
						if !sdkerrors.MutationOutcomeUnknown(err) || sdkerrors.IsRetryable(err) || !errors.As(err, &server) ||
							server.Code != code.String() || sdkerrors.AnswerStatus(err) != status {
							t.Errorf("%s with %v at %d: %T %+v, want an unknown outcome with %s", name, codes, status, err, err, code)
						}
					}
					// A single order is still refused.
					if err := calls["Create"](); status == 503 && other == orderv1.ErrorCode_ERROR_CODE_POLICY_UNAVAILABLE && !sdkerrors.IsRetryable(err) {
						t.Errorf("Create with %v: %T %+v, want a retryable refusal", codes, err, err)
					}
				}
			}
		}
	}
}

// Any other refusal of a whole batch keeps its reading.
func TestABatchRefusedForAnotherReasonIsStillRefused(t *testing.T) {
	for form, body := range orderRefusalBodies(t, orderv1.ErrorCode_ERROR_CODE_POLICY_UNAVAILABLE) {
		calls := refusedOrderCalls(t, body[0], body[1])
		for _, name := range []string{"BatchCreate", "BatchCancel"} {
			if err := calls[name](); !sdkerrors.IsRetryable(err) || sdkerrors.MutationOutcomeUnknown(err) {
				t.Errorf("%s %s: %T %v, want a retryable refusal", form, name, err, err)
			}
		}
	}
}

// Only the price band read answers PRICE_BAND_STALE and PRICE_BAND_UNKNOWN as
// a refusal to retry. Named by the answer to an order write they prove
// nothing, since the write may have applied: an unknown outcome, never
// retryable.
func TestAPriceBandCodeNeverMakesAnOrderWriteRetryable(t *testing.T) {
	for _, code := range []string{"PRICE_BAND_STALE", "PRICE_BAND_UNKNOWN"} {
		for form, body := range map[string][2]string{
			"message": {"application/json", `{"code":"unavailable","message":"` + code + `"}`},
			"problem": {"application/problem+json", `{"code":"` + code + `","status":503,"detail":"try again"}`},
		} {
			for name, call := range refusedOrderCalls(t, body[0], body[1]) {
				t.Run(code+"/"+form+"/"+name, func(t *testing.T) {
					err := call()
					if !sdkerrors.MutationOutcomeUnknown(err) || sdkerrors.IsRetryable(err) {
						t.Fatalf("%T %+v: MutationOutcomeUnknown = %t, IsRetryable = %t; want an unknown outcome that is not retryable", err, err,
							sdkerrors.MutationOutcomeUnknown(err), sdkerrors.IsRetryable(err))
					}
					var server *sdkerrors.ServerError
					if !errors.As(err, &server) || server.AdmissionRefused || (form == "message" && server.Code != "") {
						t.Fatalf("%T %+v, want a *errors.ServerError that is no refusal", err, err)
					}
				})
			}
		}
	}
}
