package services

import (
	"context"
	"errors"
	"net/http"
	"reflect"
	"testing"

	"connectrpc.com/connect"
	"github.com/Fabric-Labs/polyester-sdk-go/auth"
	"github.com/Fabric-Labs/polyester-sdk-go/catalogs"
	sdkerrors "github.com/Fabric-Labs/polyester-sdk-go/errors"
	orderv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/orders/v1"
	triggersv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/triggers/v1"
	"github.com/Fabric-Labs/polyester-sdk-go/gen/triggers/v1/triggersv1connect"
	"github.com/Fabric-Labs/polyester-sdk-go/internal/hardening"
	"github.com/Fabric-Labs/polyester-sdk-go/models"
	"github.com/Fabric-Labs/polyester-sdk-go/publicid"
	"github.com/Fabric-Labs/polyester-sdk-go/transport"
)

// batchTriggersHandler answers a trigger batch cancel with a fixed reply.
type batchTriggersHandler struct {
	triggersv1connect.UnimplementedTriggersServiceHandler
	cancel *triggersv1.BatchCancelTriggersResponse
}

func (h *batchTriggersHandler) BatchCancelTriggers(context.Context, *connect.Request[triggersv1.BatchCancelTriggersRequest]) (*connect.Response[triggersv1.BatchCancelTriggersResponse], error) {
	return connect.NewResponse(h.cancel), nil
}

func newBatchTriggersService(t *testing.T, cancel *triggersv1.BatchCancelTriggersResponse, wire string) *TriggersService {
	t.Helper()
	mux := http.NewServeMux()
	mux.Handle(triggersv1connect.NewTriggersServiceHandler(&batchTriggersHandler{cancel: cancel}))
	srv := hardening.NewTestServer(mux)
	t.Cleanup(srv.Close)
	creds, err := auth.LoadCredentials("ak_test", auth.GenerateEd25519Keypair().SecretKeyHex.Reveal(), false)
	if err != nil {
		t.Fatal(err)
	}
	cfg := transport.DefaultConfig()
	cfg.APIURL = srv.URL
	cfg.WireFormat = transport.WireFormatFromString(wire)
	return NewTriggersService(transport.NewFactory(cfg, creds, nil), catalogs.NewManager(), nil, nil, nil, nil, nil)
}

// An order or trigger batch answered with fewer or more results than the items
// sent breaks the response contract, even when its own counts agree: no
// result can be matched to its item.
func TestBatchRefusesAResultCountOtherThanTheItems(t *testing.T) {
	const sent = 2
	symbolID := uint32(1)
	price := models.PriceFromDecimal("100")
	creates := make([]models.CreateOrderRequest, sent)
	cancels := make([]models.BatchCancelItem, sent)
	replaces := make([]models.BatchReplaceItem, sent)
	triggerIDs := make([]string, sent)
	for i := range sent {
		creates[i] = models.CreateOrderRequest{SymbolID: &symbolID, Side: "buy", OrderType: "limit", Price: &price, Qty: models.QtyFromDecimal("0.01")}
		key := models.OrderKeyByID(publicid.Format(publicid.Order, uint64(42+i)))
		cancels[i] = models.BatchCancelItem{Key: key}
		replaces[i] = models.BatchReplaceItem{Key: key, NewPrice: &price}
		triggerIDs[i] = publicid.Format(publicid.Trigger, uint64(42+i))
	}
	for _, wire := range []string{"binary", "json"} {
		for _, tc := range []struct {
			name     string
			received int
			msg      string
		}{
			{"none", 0, "expected 2 results, one per item sent, received 0"},
			{"fewer", 1, "expected 2 results, one per item sent, received 1"},
			{"more", 3, "expected 2 results, one per item sent, received 3"},
		} {
			h := &batchReceiptHandler{
				create: &orderv1.BatchCreateOrdersResponse{AcceptedCount: uint32(tc.received)},
				cancel: &orderv1.BatchCancelOrdersResponse{AcceptedCount: uint32(tc.received)},
				replace: &orderv1.BatchReplaceOrdersResponse{
					BatchRequestId: 9, Status: orderv1.BatchReplaceAdmissionStatus_BATCH_REPLACE_ADMISSION_STATUS_ADMITTED, AcceptedCount: uint32(tc.received),
				},
			}
			triggers := &triggersv1.BatchCancelTriggersResponse{AcceptedCount: uint32(tc.received)}
			for i := range tc.received {
				id := uint64(42 + i)
				h.create.Results = append(h.create.Results, &orderv1.BatchCreateResultItem{Outcome: &orderv1.BatchCreateResultItem_Accepted{
					Accepted: &orderv1.BatchCreateAccepted{OrderId: id, ResolvedBaseQtyScaled: 1_000_000},
				}})
				h.cancel.Results = append(h.cancel.Results, &orderv1.BatchCancelResultItem{Status: orderv1.BatchCancelResultItem_ACCEPTED, OrderId: id})
				h.replace.Results = append(h.replace.Results, &orderv1.BatchReplaceAdmissionItem{
					ItemIndex: uint32(i), Status: orderv1.BatchReplaceItemAdmissionStatus_BATCH_REPLACE_ITEM_ADMISSION_STATUS_ADMITTED, OldOrderId: id, ReplacementOrderId: id + 100,
				})
				triggers.Results = append(triggers.Results, &triggersv1.BatchCancelTriggersResultItem{Status: triggersv1.BatchCancelTriggersResultItem_ACCEPTED, TriggerId: id})
			}
			service := newBatchReceiptService(t, h, wire)
			check := func(t *testing.T, operation string, result any, err error) {
				t.Helper()
				var contract *sdkerrors.ResponseContractError
				if !errors.As(err, &contract) {
					t.Fatalf("err = %T %v, want a ResponseContractError", err, err)
				}
				if contract.Operation != operation || contract.Msg != tc.msg {
					t.Fatalf("contract error = %q %q, want %q %q", contract.Operation, contract.Msg, operation, tc.msg)
				}
				if !reflect.ValueOf(result).IsZero() {
					t.Fatalf("result = %+v, want none", result)
				}
				// The write may have been applied, so it is never safe to resend.
				if !sdkerrors.MutationOutcomeUnknown(err) || sdkerrors.IsRetryable(err) {
					t.Fatalf("MutationOutcomeUnknown = %t, IsRetryable = %t; want true, false", sdkerrors.MutationOutcomeUnknown(err), sdkerrors.IsRetryable(err))
				}
			}
			t.Run(wire+"/create/"+tc.name, func(t *testing.T) {
				result, err := service.BatchCreate(context.Background(), nil, creates, nil, nil, nil)
				check(t, "BatchCreateOrders", result, err)
			})
			t.Run(wire+"/cancel/"+tc.name, func(t *testing.T) {
				result, err := service.BatchCancel(context.Background(), nil, cancels, nil, nil)
				check(t, "BatchCancelOrders", result, err)
			})
			t.Run(wire+"/replace/"+tc.name, func(t *testing.T) {
				result, err := service.BatchReplace(context.Background(), nil, replaces, "BTC-USDT", nil, nil)
				check(t, "BatchReplaceOrders", result, err)
			})
			t.Run(wire+"/triggers/"+tc.name, func(t *testing.T) {
				result, err := newBatchTriggersService(t, triggers, wire).BatchCancel(context.Background(), nil, triggerIDs, nil, nil)
				check(t, "BatchCancelTriggers", result, err)
			})
		}
	}
}
