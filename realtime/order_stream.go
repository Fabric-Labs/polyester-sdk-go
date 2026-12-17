package realtime

import (
	"context"
	"net/url"
	"strings"

	"github.com/Fabric-Labs/polyester-sdk-go/codecs"
	sdkerrors "github.com/Fabric-Labs/polyester-sdk-go/errors"
	"github.com/Fabric-Labs/polyester-sdk-go/internal/redact"
	"github.com/Fabric-Labs/polyester-sdk-go/models"
)

// OrderStreamEvent is one delivery on an account's private order stream. It
// is one of OrderStreamConnected, OrderStreamDisconnected, OrderSnapshot,
// OrderReady, OrderUnit, OrderStale and OrderStreamError.
//
// Live events are shared: every subscription of the same account receives the
// same event values as they are delivered. Their slices (Orders,
// RemovedOrderIDs, Events, OrderIDs) share one backing array; each order's
// fields and pointers (Lineage, AttachedRisk, Origin, FeeTotal, ...) point at
// the same structs; the payloads of OrderUnit.Events (Order, Outcome) are
// shared; and so is OrderStreamError.Err. A change one consumer makes reaches
// the others. Treat events as read-only. To change one, copy the slice and
// every nested value you change: slices.Clone(e.Orders) alone is a shallow
// copy, and its orders still point at the shared structs. The catch-up a
// subscription joining later starts from is decoded for it alone, so no
// consumer's change reaches it.
type OrderStreamEvent interface {
	isOrderStreamEvent()
}

// OrderStreamConnected reports that the server confirmed the subscription.
// It comes again after each reconnect or resubscribe.
type OrderStreamConnected struct{}

// OrderStreamDisconnected reports that the subscription dropped. The stream
// reconnects by itself and resumes from its last position, unless the
// subscription ended: then the events channel closes and Err reports why.
type OrderStreamDisconnected struct{}

// OrderSnapshot is the account's full live view: open orders, accepted
// orders not yet on the book, and recently ended orders still retained.
// Replace local state with it. A snapshot also follows a resync, when the
// server could not resume from the last position; the events between the two
// states are not delivered.
type OrderSnapshot struct {
	Orders []models.Order
}

// OrderReady reports that the subscription reached the account's read
// boundary, sampled when the server received the subscribe. From then on the
// stream reflects at least every acknowledgement given before it, including
// every order read made before it: wait for OrderReady before trusting that
// an order missing from the stream does not exist. It comes once per server
// subscription, so again after each resubscribe or reconnect. A subscription
// that joins one already ready gets it right after its OrderSnapshot.
type OrderReady struct{}

// OrderUnit is one change, applied whole.
type OrderUnit struct {
	// Orders are the changed orders, complete. Replace each by OrderID. A
	// higher Version is always newer. Version does not cover FeeTotal, which
	// stream orders leave unset, so a read with the same Version can carry a
	// FeeTotal this copy lacks.
	Orders []models.Order
	// RemovedOrderIDs left the live view. A removal is not a cancellation:
	// ended orders stay readable from order history.
	RemovedOrderIDs []string
	// Events are what caused the change, in order: order events and answers
	// to commands that changed no order.
	Events []models.OrderUnitEvent
}

// OrderStale reports that the account's live view is temporarily behind
// (Stale true, with the server's Reason such as "view_behind") or that the
// server says it is current (Stale false). The subscription stays open and
// recovers by itself.
//
// With Reason "order_unavailable", only the orders in OrderIDs are not
// current: their last delivered state is earlier (an order may have none yet).
// The rest of the view is current and units keep arriving. OrderIDs is empty
// for every other reason, which covers the whole view. A later OrderStale
// replaces the earlier reason and IDs. Each change is delivered once.
//
// A stale view stays stale across a resubscribe or reconnect: OrderStale with
// Stale false comes only once the new server subscription says the view is
// current, when it reports the view available, or reaches OrderReady without
// reporting anything unavailable first. Until then the orders it named keep
// their earlier state.
type OrderStale struct {
	Stale    bool
	Reason   string
	OrderIDs []string
}

// OrderStreamError reports an error. The stream keeps running unless the
// events channel closes after it; Err then returns the terminal error.
type OrderStreamError struct {
	Err error
}

func (OrderStreamConnected) isOrderStreamEvent()    {}
func (OrderStreamDisconnected) isOrderStreamEvent() {}
func (OrderSnapshot) isOrderStreamEvent()           {}
func (OrderReady) isOrderStreamEvent()              {}
func (OrderUnit) isOrderStreamEvent()               {}
func (OrderStale) isOrderStreamEvent()              {}
func (OrderStreamError) isOrderStreamEvent()        {}

// SubscribeOrders streams an account's orders over the private WebSocket
// (/v1/ws/private). accountID is the account's public ID.
//
// It returns at once; the first event is OrderStreamConnected, then an
// OrderSnapshot, OrderReady once the stream covers every acknowledgement
// given before the subscribe, and OrderUnit changes. One connection carries
// every account of this client, and subscriptions of the same account share
// one server subscription: a later one starts from the current state.
// Sequence gaps, expiring tokens and reconnects resume from the last applied
// position: consumers get OrderStreamDisconnected, then OrderStreamConnected.
// Reconnects back off from 0.5 s, doubling to 10 s, with jitter. A connect
// token or WebSocket upgrade refused with Retry-After (such as 503 from a
// server at capacity, reported as an OrderStreamError) waits at least that
// long, up to 24 hours, and a connection the server closed with 1013 (try
// again later) waits at least 1 s. The pacing outlives the subscriptions:
// after every one is closed, the next SubscribeOrders still waits out the
// rest of the delay, and the backoff goes on from its step, unless the
// connection was up for 10 s.
//
// The subscription ends, closing Messages with Err set, when the server
// refuses it (for example FORBIDDEN), when the API key is refused, on close
// codes 4400 and 4403, and when the consumer falls behind the bounded queue
// (QueueOverflowError). Errors arrive as OrderStreamError events, except a
// queue overflow, and every error also goes to the SetOnError callback.
// Close or cancel ctx to stop.
//
// The SetOnError callback runs on a goroutine of its own. Done closes, and
// Close returns, only once every callback the subscription started has
// returned, and none starts after; Close called from inside the callback
// signals shutdown and returns at once. So a callback must not wait for Done,
// or for a Close made elsewhere, which wait for it.
//
// Live events are shared by every subscription of the same account: treat
// them as read-only, and copy every nested value you change, not only the
// slice (see OrderStreamEvent).
func (c *Client) SubscribeOrders(ctx context.Context, accountID string) (*Subscription[OrderStreamEvent], error) {
	if c == nil {
		return nil, &sdkerrors.RealtimeError{Msg: "Realtime client is not configured"}
	}
	if c.credentials == nil {
		return nil, &sdkerrors.AuthError{Msg: "Cannot subscribe to the private order stream without API-key credentials"}
	}
	account, err := codecs.ParseAccountID(accountID, "account_id")
	if err != nil {
		return nil, err
	}
	wsURL, err := privateWSURL(c.apiURL)
	if err != nil {
		return nil, err
	}
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return nil, ErrClientClosed
	}
	if c.orders == nil {
		c.orders = newPrivateOrderStream(privateStreamConfig{
			url: wsURL,
			fetchConnectToken: func(ctx context.Context) (string, error) {
				return fetchConnectionToken(ctx, c.http, c.credentials, c.apiURL)
			},
			fetchSubscribeToken: func(ctx context.Context, channel string) (string, error) {
				return fetchSubscriptionToken(ctx, c.http, c.credentials, c.apiURL, channel)
			},
			maxQueue:       c.maxQueue,
			timing:         c.privateTiming,
			quantityScales: c.baseQuantityScale,
			handshake:      c.handshakeOptions,
		})
	}
	if testHookSubscribeOrdersRegistering != nil {
		testHookSubscribeOrdersRegistering()
	}
	// Registered under the lock Close takes: a Close either comes first and
	// this returns ErrClientClosed, or comes after and closes this stream.
	sub := c.orders.subscribe(ctx, account)
	if testHookSubscribeOrdersSubscribed != nil {
		testHookSubscribeOrdersSubscribed(sub.Done())
	}
	untrack := c.trackSubscriptionLocked(func() { sub.Close() })
	c.mu.Unlock()
	// The subscription may already have finished, its context cancelled.
	sub.setUntrack(untrack)
	return sub, nil
}

// testHookSubscribeOrdersRegistering, when set by a test, runs between
// SubscribeOrders' closed check and its registration.
var testHookSubscribeOrdersRegistering func()

// testHookSubscribeOrdersSubscribed, when set by a test, runs between the
// stream's subscribe and SubscribeOrders' registration, with the new
// subscription's Done channel.
var testHookSubscribeOrdersSubscribed func(done <-chan struct{})

// privateWSURL is the API URL with https → wss (http → ws) and the private
// WebSocket path.
func privateWSURL(apiURL string) (string, error) {
	if apiURL == "" {
		return "", &sdkerrors.RealtimeError{Msg: "The private order stream requires api_url"}
	}
	u, err := url.Parse(strings.TrimRight(apiURL, "/"))
	if err != nil {
		return "", &sdkerrors.ValidationError{Msg: "api_url is not a valid URL: " + redact.URLError(err).Error()}
	}
	switch u.Scheme {
	case "https":
		u.Scheme = "wss"
	case "http":
		u.Scheme = "ws"
	default:
		return "", &sdkerrors.ValidationError{Msg: "api_url must be an http or https URL"}
	}
	u.Path = strings.TrimRight(u.Path, "/") + "/v1/ws/private"
	u.RawPath = ""
	u.RawQuery = ""
	u.ForceQuery = false
	u.Fragment = ""
	return u.String(), nil
}

// ErrClientClosed is returned when subscribing after Client.Close.
var ErrClientClosed error = &sdkerrors.RealtimeError{Msg: "Realtime client is closed"}
