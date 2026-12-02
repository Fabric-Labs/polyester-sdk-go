package services

import (
	"context"
	"net/http"
	"reflect"
	"sync"
	"testing"

	"connectrpc.com/connect"
	"github.com/Fabric-Labs/polyester-sdk-go/auth"
	"github.com/Fabric-Labs/polyester-sdk-go/catalogs"
	orderv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/orders/v1"
	"github.com/Fabric-Labs/polyester-sdk-go/gen/orders/v1/ordersv1connect"
	triggersv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/triggers/v1"
	"github.com/Fabric-Labs/polyester-sdk-go/gen/triggers/v1/triggersv1connect"
	"github.com/Fabric-Labs/polyester-sdk-go/internal/hardening"
	"github.com/Fabric-Labs/polyester-sdk-go/transport"
)

// replayingExchange holds open orders and live triggers, and replays a
// CancelAllOrders request ID it has seen as the API does: the first answer,
// covering no order admitted since.
type replayingExchange struct {
	triggersv1connect.UnimplementedTriggersServiceHandler
	ordersv1connect.UnimplementedOrdersServiceHandler
	mu         sync.Mutex
	openOrders map[uint64]bool
	live       map[uint64]bool
	requestIDs []string
	replies    map[string]*orderv1.CancelAllOrdersResponse
}

func (e *replayingExchange) ListTriggers(context.Context, *connect.Request[triggersv1.ListTriggersRequest]) (*connect.Response[triggersv1.ListTriggersResponse], error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	var page []*triggersv1.Trigger
	for id := range e.live {
		page = append(page, &triggersv1.Trigger{TriggerId: id, Status: triggersv1.TriggerStatus_STATUS_ARMED})
	}
	return connect.NewResponse(&triggersv1.ListTriggersResponse{Triggers: page}), nil
}

func (e *replayingExchange) CancelTrigger(_ context.Context, req *connect.Request[triggersv1.CancelTriggerRequest]) (*connect.Response[triggersv1.CancelTriggerResponse], error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	delete(e.live, req.Msg.GetTriggerId())
	return connect.NewResponse(&triggersv1.CancelTriggerResponse{
		TriggerId: req.Msg.GetTriggerId(), Status: triggersv1.TriggerStatus_STATUS_CANCELED,
	}), nil
}

func (e *replayingExchange) CancelAllOrders(_ context.Context, req *connect.Request[orderv1.CancelAllOrdersRequest]) (*connect.Response[orderv1.CancelAllOrdersResponse], error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	id := req.Msg.GetRequestId()
	e.requestIDs = append(e.requestIDs, id)
	if e.replies[id] == nil {
		// A first request covers every order admitted before it, and with
		// include_triggers every trigger; a replay covers nothing new.
		canceled := uint32(len(e.openOrders))
		e.openOrders = map[uint64]bool{}
		if req.Msg.GetIncludeTriggers() {
			e.live = map[uint64]bool{}
		}
		e.replies[id] = &orderv1.CancelAllOrdersResponse{
			Status: orderv1.CancelAllOrdersResponse_SUBMITTED, MatchedOrders: canceled, SubmittedCancels: canceled,
		}
	}
	return connect.NewResponse(e.replies[id]), nil
}

// A retried StopAllTrading, say after a timeout, cancels the orders and
// triggers placed since the first call, as a fresh call would: its cancel-all
// never replays the first one.
func TestARetriedStopAllTradingCancelsWhatWasPlacedSinceTheFirstCall(t *testing.T) {
	exchange := &replayingExchange{
		openOrders: map[uint64]bool{1: true, 2: true},
		live:       map[uint64]bool{11: true},
		replies:    map[string]*orderv1.CancelAllOrdersResponse{},
	}
	mux := http.NewServeMux()
	mux.Handle(triggersv1connect.NewTriggersServiceHandler(exchange))
	mux.Handle(ordersv1connect.NewOrdersServiceHandler(exchange))
	srv := hardening.NewTestServer(mux)
	t.Cleanup(srv.Close)
	creds, err := auth.LoadCredentials("ak_test", auth.GenerateEd25519Keypair().SecretKeyHex.Reveal(), false)
	if err != nil {
		t.Fatal(err)
	}
	cfg := transport.DefaultConfig()
	cfg.APIURL = srv.URL
	factory := transport.NewFactory(cfg, creds, nil)
	cats := catalogs.NewManager()
	orders := NewOrdersService(factory, cats, nil, nil, nil, nil, nil)
	ctx := context.Background()

	if _, err := StopAllTrading(ctx, orders, nil, StopAllTradingScope{}); err != nil {
		t.Fatal(err)
	}
	exchange.mu.Lock()
	exchange.openOrders[3] = true
	exchange.live[12] = true
	exchange.mu.Unlock()
	retry, err := StopAllTrading(ctx, orders, nil, StopAllTradingScope{})
	if err != nil {
		t.Fatal(err)
	}

	exchange.mu.Lock()
	defer exchange.mu.Unlock()
	if len(exchange.openOrders) != 0 || len(exchange.live) != 0 {
		t.Fatalf("the retry left orders %v and triggers %v working", exchange.openOrders, exchange.live)
	}
	if retry.CancelAll.MatchedOrders != 1 {
		t.Fatalf("retry result = %+v", retry)
	}
	if ids := exchange.requestIDs; len(ids) != 2 || ids[0] == "" || ids[1] == "" || ids[0] == ids[1] {
		t.Fatalf("cancel-all request IDs = %q, want two fresh ones", ids)
	}
}

// StopAllTradingScope takes no request ID: one passed to the cancel-all made a
// retry replay it, and the orders placed since the first call stayed working.
func TestStopAllTradingScopeTakesNoRequestIDThatCouldReplay(t *testing.T) {
	if _, ok := reflect.TypeOf(StopAllTradingScope{}).FieldByName("RequestID"); ok {
		t.Fatal("StopAllTradingScope.RequestID makes a retried StopAllTrading replay its cancel-all")
	}
}
