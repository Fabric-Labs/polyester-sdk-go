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
	orderv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/orders/v1"
	"github.com/Fabric-Labs/polyester-sdk-go/gen/orders/v1/ordersv1connect"
	triggersv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/triggers/v1"
	"github.com/Fabric-Labs/polyester-sdk-go/gen/triggers/v1/triggersv1connect"
	"github.com/Fabric-Labs/polyester-sdk-go/internal/hardening"
	"github.com/Fabric-Labs/polyester-sdk-go/transport"
)

// killSwitchExchange holds open orders and live triggers. CancelAllOrders
// cancels the orders, and with include_triggers the triggers too, as the API
// does.
type killSwitchExchange struct {
	triggersv1connect.UnimplementedTriggersServiceHandler
	ordersv1connect.UnimplementedOrdersServiceHandler
	mu         sync.Mutex
	openOrders map[uint64]bool
	live       map[uint64]bool
	// listRefused fails every ListTriggers.
	listRefused bool
	// createdAfterListing, when set, is a trigger the account creates once a
	// listing has answered.
	createdAfterListing uint64
	cancelAlls          []*orderv1.CancelAllOrdersRequest
}

func newKillSwitchExchange() *killSwitchExchange {
	return &killSwitchExchange{openOrders: map[uint64]bool{1: true, 2: true}, live: map[uint64]bool{11: true}}
}

func (e *killSwitchExchange) ListTriggers(context.Context, *connect.Request[triggersv1.ListTriggersRequest]) (*connect.Response[triggersv1.ListTriggersResponse], error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.listRefused {
		return nil, connect.NewError(connect.CodeUnavailable, errors.New("listing unavailable"))
	}
	var page []*triggersv1.Trigger
	for id := range e.live {
		page = append(page, &triggersv1.Trigger{TriggerId: id, Status: triggersv1.TriggerStatus_STATUS_ARMED})
	}
	if e.createdAfterListing != 0 {
		e.live[e.createdAfterListing] = true
	}
	return connect.NewResponse(&triggersv1.ListTriggersResponse{Triggers: page}), nil
}

func (e *killSwitchExchange) CancelTrigger(_ context.Context, req *connect.Request[triggersv1.CancelTriggerRequest]) (*connect.Response[triggersv1.CancelTriggerResponse], error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	delete(e.live, req.Msg.GetTriggerId())
	return connect.NewResponse(&triggersv1.CancelTriggerResponse{
		TriggerId: req.Msg.GetTriggerId(), Status: triggersv1.TriggerStatus_STATUS_CANCELED,
	}), nil
}

func (e *killSwitchExchange) CancelAllOrders(_ context.Context, req *connect.Request[orderv1.CancelAllOrdersRequest]) (*connect.Response[orderv1.CancelAllOrdersResponse], error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.cancelAlls = append(e.cancelAlls, req.Msg)
	canceled, stopped := uint32(len(e.openOrders)), uint32(0)
	e.openOrders = map[uint64]bool{}
	if req.Msg.GetIncludeTriggers() {
		stopped = uint32(len(e.live))
		e.live = map[uint64]bool{}
	}
	return connect.NewResponse(&orderv1.CancelAllOrdersResponse{
		Status:        orderv1.CancelAllOrdersResponse_SUBMITTED,
		MatchedOrders: canceled, SubmittedCancels: canceled, MatchedTriggers: stopped,
	}), nil
}

func killSwitchServices(t *testing.T, exchange *killSwitchExchange) (*TriggersService, *OrdersService) {
	t.Helper()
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
	return NewTriggersService(factory, cats, nil, nil, nil, nil, nil), NewOrdersService(factory, cats, nil, nil, nil, nil, nil)
}

// StopAllTrading is a kill switch: when the triggers cannot be listed, the
// open orders are still canceled.
func TestStopAllTradingCancelsTheOrdersWhenTheTriggersCannotBeListed(t *testing.T) {
	exchange := newKillSwitchExchange()
	exchange.listRefused = true
	triggers, orders := killSwitchServices(t, exchange)

	_, _ = StopAllTrading(context.Background(), triggers, orders, nil, StopAllTradingScope{})

	exchange.mu.Lock()
	defer exchange.mu.Unlock()
	if len(exchange.openOrders) != 0 || len(exchange.live) != 0 {
		t.Fatalf("a refused listing left orders %v and triggers %v working", exchange.openOrders, exchange.live)
	}
}

// A trigger created while StopAllTrading runs is stopped too: the cancel-all
// sets include_triggers, which stops every matching trigger created before
// the request is accepted.
func TestStopAllTradingStopsATriggerCreatedWhileItRuns(t *testing.T) {
	exchange := newKillSwitchExchange()
	exchange.createdAfterListing = 99
	triggers, orders := killSwitchServices(t, exchange)

	if _, err := StopAllTrading(context.Background(), triggers, orders, nil, StopAllTradingScope{}); err != nil {
		t.Fatal(err)
	}

	exchange.mu.Lock()
	defer exchange.mu.Unlock()
	if len(exchange.live) != 0 || len(exchange.openOrders) != 0 {
		t.Fatalf("triggers %v and orders %v were left working", exchange.live, exchange.openOrders)
	}
	if len(exchange.cancelAlls) != 1 || !exchange.cancelAlls[0].GetIncludeTriggers() {
		t.Fatalf("cancel-all requests = %v, want one with include_triggers", exchange.cancelAlls)
	}
}
