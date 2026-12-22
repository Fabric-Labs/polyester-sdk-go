package services

import (
	"context"
	"errors"
	"net/http"
	"sync"
	"testing"

	"connectrpc.com/connect"
	"github.com/Fabric-Labs/polyester-sdk-go/auth"
	"github.com/Fabric-Labs/polyester-sdk-go/catalogs"
	"github.com/Fabric-Labs/polyester-sdk-go/codecs"
	sdkerrors "github.com/Fabric-Labs/polyester-sdk-go/errors"
	orderv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/orders/v1"
	"github.com/Fabric-Labs/polyester-sdk-go/gen/orders/v1/ordersv1connect"
	triggersv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/triggers/v1"
	"github.com/Fabric-Labs/polyester-sdk-go/gen/triggers/v1/triggersv1connect"
	"github.com/Fabric-Labs/polyester-sdk-go/internal/hardening"
	"github.com/Fabric-Labs/polyester-sdk-go/models"
	"github.com/Fabric-Labs/polyester-sdk-go/publicid"
	"github.com/Fabric-Labs/polyester-sdk-go/transport"
	"google.golang.org/protobuf/types/known/timestamppb"
)

// dryRunAnswer is what a dry run of a cancel would do: release the order's
// hold and cancel it, with one market check.
func dryRunAnswer() *orderv1.DryRunResult {
	price := int64(65_000_000_000_000)
	return &orderv1.DryRunResult{
		Admissible:  true,
		EvaluatedAt: timestamppb.New(timestamppb.Now().AsTime().Truncate(0)),
		Holds:       []*orderv1.DryRunHold{{AssetId: 2, Reserve: "0", FeeReserve: "0", Release: "650.5", FeeRelease: "0.65"}},
		Orders:      []*orderv1.DryRunOrderEffect{{OrderId: 42, Effect: orderv1.DryRunOrderEffect_CANCELED}},
		Triggers: []*orderv1.DryRunTriggerEffect{
			{TriggerId: 9, Effect: orderv1.DryRunTriggerEffect_ENDS, Leg: orderv1.DryRunTriggerEffect_TAKE_PROFIT},
			{Effect: orderv1.DryRunTriggerEffect_INSTALLED, Leg: orderv1.DryRunTriggerEffect_STOP_LOSS, ReplacesTriggerId: 10},
		},
		EndedOrderListIds: []uint64{77},
		MarketChecks: []*orderv1.MarketCheck{
			{Kind: orderv1.MarketCheck_PRICE_BAND, Result: orderv1.MarketCheck_PASSED, PriceTicks: &price, ObservedAt: timestamppb.New(timestamppb.Now().AsTime())},
			{Kind: orderv1.MarketCheck_TRIGGER_STATE, Result: orderv1.MarketCheck_NOT_CHECKED},
		},
	}
}

type dryRunOrders struct {
	ordersv1connect.UnimplementedOrdersServiceHandler
	mu      sync.Mutex
	dryRuns []bool
	// omit answers a dry run without its result.
	omit bool
}

func (h *dryRunOrders) answer(dryRun bool) *orderv1.DryRunResult {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.dryRuns = append(h.dryRuns, dryRun)
	if !dryRun || h.omit {
		return nil
	}
	return dryRunAnswer()
}

func (h *dryRunOrders) CancelOrder(_ context.Context, req *connect.Request[orderv1.CancelOrderRequest]) (*connect.Response[orderv1.CancelOrderResponse], error) {
	resp := &orderv1.CancelOrderResponse{OrderId: 42, DryRunResult: h.answer(req.Msg.GetDryRun())}
	if resp.DryRunResult == nil {
		resp.Status = orderv1.CancelOrderResponse_ACCEPTED
	}
	return connect.NewResponse(resp), nil
}

func (h *dryRunOrders) ModifyOrder(_ context.Context, req *connect.Request[orderv1.ModifyOrderRequest]) (*connect.Response[orderv1.ModifyOrderResponse], error) {
	resp := &orderv1.ModifyOrderResponse{TsNs: 5, DryRunResult: h.answer(req.Msg.GetDryRun())}
	if resp.DryRunResult != nil {
		resp.DryRunResult.ModifyAction = orderv1.ModifyActionTaken_REPLACED
	} else {
		resp.ActionTaken, resp.OldOrderId, resp.FinalOrderId = orderv1.ModifyActionTaken_AMENDED, 42, 42
	}
	return connect.NewResponse(resp), nil
}

func (h *dryRunOrders) CancelOrderList(_ context.Context, req *connect.Request[orderv1.CancelOrderListRequest]) (*connect.Response[orderv1.CancelOrderListResponse], error) {
	return connect.NewResponse(&orderv1.CancelOrderListResponse{OrderListId: req.Msg.GetOrderListId(), DryRunResult: h.answer(req.Msg.GetDryRun())}), nil
}

type dryRunTriggers struct {
	triggersv1connect.UnimplementedTriggersServiceHandler
	orders *dryRunOrders
}

func (h *dryRunTriggers) CancelTrigger(_ context.Context, req *connect.Request[triggersv1.CancelTriggerRequest]) (*connect.Response[triggersv1.CancelTriggerResponse], error) {
	return connect.NewResponse(&triggersv1.CancelTriggerResponse{TriggerId: req.Msg.GetTriggerId(), DryRunResult: h.orders.answer(req.Msg.GetDryRun())}), nil
}

func (h *dryRunTriggers) PauseTrigger(_ context.Context, req *connect.Request[triggersv1.PauseTriggerRequest]) (*connect.Response[triggersv1.PauseTriggerResponse], error) {
	return connect.NewResponse(&triggersv1.PauseTriggerResponse{TriggerId: req.Msg.GetTriggerId(), DryRunResult: h.orders.answer(req.Msg.GetDryRun())}), nil
}

func (h *dryRunTriggers) ResumeTrigger(_ context.Context, req *connect.Request[triggersv1.ResumeTriggerRequest]) (*connect.Response[triggersv1.ResumeTriggerResponse], error) {
	return connect.NewResponse(&triggersv1.ResumeTriggerResponse{TriggerId: req.Msg.GetTriggerId(), DryRunResult: h.orders.answer(req.Msg.GetDryRun())}), nil
}

func (h *dryRunTriggers) ModifyTrigger(_ context.Context, req *connect.Request[triggersv1.ModifyTriggerRequest]) (*connect.Response[triggersv1.ModifyTriggerResponse], error) {
	return connect.NewResponse(&triggersv1.ModifyTriggerResponse{TriggerId: req.Msg.GetTriggerId(), DryRunResult: h.orders.answer(req.Msg.GetDryRun())}), nil
}

func (h *dryRunTriggers) CancelOco(_ context.Context, req *connect.Request[triggersv1.CancelOcoRequest]) (*connect.Response[triggersv1.CancelOcoResponse], error) {
	return connect.NewResponse(&triggersv1.CancelOcoResponse{OrderListId: req.Msg.GetOrderListId(), DryRunResult: h.orders.answer(req.Msg.GetDryRun())}), nil
}

// dryRunHandler serves the orders and triggers writes h answers.
func dryRunHandler(h *dryRunOrders) http.Handler {
	mux := http.NewServeMux()
	ordersPath, ordersHandler := ordersv1connect.NewOrdersServiceHandler(h)
	mux.Handle(ordersPath, ordersHandler)
	triggersPath, triggersHandler := triggersv1connect.NewTriggersServiceHandler(&dryRunTriggers{orders: h})
	mux.Handle(triggersPath, triggersHandler)
	return mux
}

func newDryRunServices(t *testing.T, h *dryRunOrders) (*OrdersService, *TriggersService) {
	t.Helper()
	return newDryRunServicesAt(t, dryRunHandler(h), "", auth.GenerateEd25519Keypair())
}

// newDryRunServicesAt are the services of a client that sends to handler in
// the wire format and signs with keypair.
func newDryRunServicesAt(t *testing.T, handler http.Handler, wire string, keypair models.Ed25519Keypair) (*OrdersService, *TriggersService) {
	t.Helper()
	srv := hardening.NewTestServer(handler)
	t.Cleanup(srv.Close)
	creds, err := auth.LoadCredentials("ak_test", keypair.SecretKeyHex.Reveal(), false)
	if err != nil {
		t.Fatal(err)
	}
	cfg := transport.DefaultConfig()
	cfg.APIURL = srv.URL
	cfg.WireFormat = transport.WireFormatFromString(wire)
	cats := catalogs.NewManager()
	if err := cats.HydrateSpotConfig(map[string]any{"pairs": []any{map[string]any{
		"symbol": "BTC-USDT", "symbol_id": float64(1), "base_quantity_scale": float64(8), "quote_quantity_scale": float64(6),
	}}}); err != nil {
		t.Fatal(err)
	}
	factory := transport.NewFactory(cfg, creds, nil)
	return NewOrdersService(factory, cats, nil, nil, nil, nil, nil), NewTriggersService(factory, cats, nil, nil, nil, nil, nil)
}

// dryRunCalls are the writes that take a dry run, each returning the
// result's DryRunResult and status.
func dryRunCalls(orders *OrdersService, triggers *TriggersService) map[string]func(context.Context, bool) (*models.DryRunResult, string, error) {
	trigger := publicid.Format(publicid.Trigger, 9)
	list := publicid.Format(publicid.OrderList, 77)
	key := models.OrderKeyByID(publicid.Format(publicid.Order, 42))
	price := models.PriceFromDecimal("65000")
	opts := func(dry bool) models.DryRunOptions { return models.DryRunOptions{DryRun: dry} }
	return map[string]func(context.Context, bool) (*models.DryRunResult, string, error){
		"Orders.Cancel": func(ctx context.Context, dry bool) (*models.DryRunResult, string, error) {
			r, err := orders.Cancel(ctx, nil, key, nil, nil, nil, opts(dry))
			return r.DryRunResult, r.Status, err
		},
		"Orders.ModifyWith": func(ctx context.Context, dry bool) (*models.DryRunResult, string, error) {
			r, err := orders.ModifyWith(ctx, nil, ModifyParams{Symbol: "BTC-USDT", Key: key, NewPrice: &price, DryRun: dry})
			return r.DryRunResult, r.ActionTaken, err
		},
		"Orders.CancelOrderList": func(ctx context.Context, dry bool) (*models.DryRunResult, string, error) {
			r, err := orders.CancelOrderList(ctx, nil, list, nil, opts(dry))
			return r.DryRunResult, r.Phase, err
		},
		"Triggers.Cancel": func(ctx context.Context, dry bool) (*models.DryRunResult, string, error) {
			r, err := triggers.Cancel(ctx, nil, trigger, nil, opts(dry))
			return r.DryRunResult, r.Status, err
		},
		"Triggers.Pause": func(ctx context.Context, dry bool) (*models.DryRunResult, string, error) {
			r, err := triggers.Pause(ctx, nil, trigger, nil, opts(dry))
			return r.DryRunResult, r.Status, err
		},
		"Triggers.Resume": func(ctx context.Context, dry bool) (*models.DryRunResult, string, error) {
			r, err := triggers.Resume(ctx, nil, trigger, nil, nil, nil, opts(dry))
			return r.DryRunResult, r.Status, err
		},
		"Triggers.Modify": func(ctx context.Context, dry bool) (*models.DryRunResult, string, error) {
			r, err := triggers.Modify(ctx, nil, trigger, nil, nil, nil, codecs.ModifyTriggerOptions{TriggerPrice: &price, DryRun: dry})
			return r.DryRunResult, r.Status, err
		},
		"Triggers.CancelOco": func(ctx context.Context, dry bool) (*models.DryRunResult, string, error) {
			r, err := triggers.CancelOco(ctx, nil, list, nil, opts(dry))
			return r.DryRunResult, r.Status, err
		},
	}
}

// Each write that takes a dry run sends dry_run and returns what the write
// would do in DryRunResult; without it, the write is sent as before.
func TestWritesTakeADryRun(t *testing.T) {
	for name, call := range dryRunCalls(newDryRunServices(t, &dryRunOrders{})) {
		t.Run(name, func(t *testing.T) {
			got, status, err := call(context.Background(), true)
			if err != nil {
				t.Fatal(err)
			}
			if got == nil || !got.Admissible || got.EvaluatedAtTsNs == 0 {
				t.Fatalf("dry run result %+v", got)
			}
			if len(got.Holds) != 1 || got.Holds[0] != (models.DryRunHold{AssetID: 2, Reserve: "0", FeeReserve: "0", Release: "650.5", FeeRelease: "0.65"}) {
				t.Fatalf("holds %+v", got.Holds)
			}
			if len(got.Orders) != 1 || got.Orders[0] != (models.DryRunOrderEffect{OrderID: publicid.Format(publicid.Order, 42), Effect: "canceled"}) {
				t.Fatalf("orders %+v", got.Orders)
			}
			wantTriggers := []models.DryRunTriggerEffect{
				{TriggerID: publicid.Format(publicid.Trigger, 9), Effect: "ends", Leg: "take_profit"},
				{Effect: "installed", Leg: "stop_loss", ReplacesTriggerID: publicid.Format(publicid.Trigger, 10)},
			}
			if len(got.Triggers) != 2 || got.Triggers[0] != wantTriggers[0] || got.Triggers[1] != wantTriggers[1] {
				t.Fatalf("triggers %+v", got.Triggers)
			}
			if len(got.EndedOrderListIDs) != 1 || got.EndedOrderListIDs[0] != publicid.Format(publicid.OrderList, 77) {
				t.Fatalf("ended order lists %v", got.EndedOrderListIDs)
			}
			checks := got.MarketChecks
			if len(checks) != 2 || checks[0].Kind != "price_band" || checks[0].Result != "passed" || checks[0].Price == nil ||
				checks[0].Price.Ticks() != 65_000_000_000_000 || checks[0].ObservedAtTsNs == 0 ||
				checks[1].Kind != "trigger_state" || checks[1].Result != "not_checked" || checks[1].Price != nil {
				t.Fatalf("market checks %+v", checks)
			}
			switch name {
			case "Orders.ModifyWith":
				if got.ModifyAction != "replaced" || status != "" {
					t.Fatalf("modify action %q, action taken %q", got.ModifyAction, status)
				}
			case "Orders.CancelOrderList":
			default:
				if status != "dry_run" {
					t.Fatalf("status %q, want dry_run", status)
				}
			}
			if got, _, err := call(context.Background(), false); err != nil || got != nil {
				t.Fatalf("the write itself: dry run result %+v, err %v", got, err)
			}
		})
	}
}

// A dry run answered without what it would do reads as a write that was
// made, so it breaks the contract.
func TestADryRunAnsweredWithoutItsResultBreaksTheContract(t *testing.T) {
	for name, call := range dryRunCalls(newDryRunServices(t, &dryRunOrders{omit: true})) {
		t.Run(name, func(t *testing.T) {
			_, _, err := call(context.Background(), true)
			var contract *sdkerrors.ResponseContractError
			if !errors.As(err, &contract) {
				t.Fatalf("err %T %v, want a ResponseContractError", err, err)
			}
		})
	}
}

// A write takes at most one DryRunOptions, refused before it is sent.
func TestMoreThanOneDryRunOptionIsRefused(t *testing.T) {
	h := &dryRunOrders{}
	orders, triggers := newDryRunServices(t, h)
	two := []models.DryRunOptions{{DryRun: true}, {}}
	key := models.OrderKeyByID(publicid.Format(publicid.Order, 42))
	_, err := orders.Cancel(context.Background(), nil, key, nil, nil, nil, two...)
	var validation *sdkerrors.ValidationError
	if !errors.As(err, &validation) {
		t.Fatalf("Orders.Cancel: %T %v", err, err)
	}
	if _, err := triggers.Pause(context.Background(), nil, publicid.Format(publicid.Trigger, 9), nil, two...); !errors.As(err, &validation) {
		t.Fatalf("Triggers.Pause: %T %v", err, err)
	}
	if len(h.dryRuns) != 0 {
		t.Fatalf("sent %d requests", len(h.dryRuns))
	}
}
