package realtime

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"net"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Fabric-Labs/polyester-sdk-go/codecs/decode"
	sdkerrors "github.com/Fabric-Labs/polyester-sdk-go/errors"
	orderv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/orders/v1"
	privatewsv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/privatews/v1"
	"github.com/Fabric-Labs/polyester-sdk-go/internal/callbackmark"
	"github.com/Fabric-Labs/polyester-sdk-go/internal/clock"
	"github.com/Fabric-Labs/polyester-sdk-go/internal/redact"
	"github.com/Fabric-Labs/polyester-sdk-go/internal/retrywait"
	"github.com/Fabric-Labs/polyester-sdk-go/internal/wsconn"
	"github.com/Fabric-Labs/polyester-sdk-go/publicid"
	"google.golang.org/protobuf/proto"
)

// privateWSSubprotocol selects binary protobuf frames on /v1/ws/private.
const privateWSSubprotocol = "polyester.v1.proto"

// privateOrdersChannelPrefix names the channel the subscribe token is minted
// for, followed by the account's public ID ("acc_" and base58).
const privateOrdersChannelPrefix = "private:spot:orders:"

// closeHeartbeatTimeout is the close code sent when the server went silent,
// with the reason heartbeatTimeoutReason.
const (
	closeHeartbeatTimeout  = 4000
	heartbeatTimeoutReason = "heartbeat timeout"
)

// privateStreamTiming holds the protocol's timing; tests shorten it.
type privateStreamTiming struct {
	// heartbeatTimeout drops a connection that sent nothing for this long.
	heartbeatTimeout time.Duration
	// backoffBase and backoffMax bound reconnect and resubscribe delays.
	backoffBase time.Duration
	backoffMax  time.Duration
	// stableAfter resets the reconnect backoff for a connection up this long.
	stableAfter  time.Duration
	writeTimeout time.Duration
	dialTimeout  time.Duration
	// subscribeAckTimeout bounds waiting for the server to confirm a subscribe.
	// Heartbeats keep the connection alive without answering it, so the
	// heartbeat timeout cannot.
	subscribeAckTimeout time.Duration
}

var defaultPrivateStreamTiming = privateStreamTiming{
	heartbeatTimeout: 3 * time.Second,
	backoffBase:      500 * time.Millisecond,
	backoffMax:       10 * time.Second,
	stableAfter:      10 * time.Second,
	writeTimeout:     5 * time.Second,
	dialTimeout:      10 * time.Second,

	subscribeAckTimeout: 30 * time.Second,
}

type privateStreamConfig struct {
	url                 string
	fetchConnectToken   func(ctx context.Context) (string, error)
	fetchSubscribeToken func(ctx context.Context, channel string) (string, error)
	maxQueue            int
	timing              privateStreamTiming
	// quantityScales attaches a pair's base quantity scale to the stream's
	// orders and fills; nil leaves them unscaled.
	quantityScales decode.BaseQuantityScales
	// handshake returns the settings of each handshake: its HTTP client or
	// proxy, and whether the answer's update header stays unread. nil: a
	// direct connection that reads it.
	handshake func() wsconn.DialOptions
}

// streamSession spans one run of the stream, from its first subscription to
// the departure of its last. Every goroutine and timer of the run belongs to
// it, so a consumer's Close can wait for them all.
type streamSession struct {
	ctx    context.Context
	cancel context.CancelFunc
	wg     sync.WaitGroup
}

type privateConn struct {
	ws *wsconn.Conn
}

type sessionTimer struct {
	timer *time.Timer
	sess  *streamSession
}

// stop cancels the timer; must hold the stream lock.
func (t *sessionTimer) stop() {
	if t != nil && t.timer.Stop() {
		t.sess.wg.Done()
	}
}

type orderConsumer struct {
	sub     *Subscription[OrderStreamEvent]
	sess    *streamSession
	stopCtx func() bool
	// catchUp is set for a consumer that joined a running subscription: the
	// cached view follows its OrderStreamConnected.
	catchUp bool

	// callbacksMu guards callbacks and finished. callbacks counts the
	// SetOnError calls in flight; Done closes once the consumer has finished
	// and none is left, so a Close never returns while one runs.
	callbacksMu sync.Mutex
	callbacks   int
	finished    bool
}

type subState int

const (
	subPending subState = iota
	subConnected
	subDisconnected
)

// orderStreamSub is one server subscription, shared by every consumer of
// its account.
type orderStreamSub struct {
	consumers map[*orderConsumer]struct{}
	channel   string
	account   uint64
	// sub is the server subscription ID; empty until Subscribed.
	sub string
	seq uint64
	// cursor is the last applied resume position, kept across resubscribes
	// and reconnects.
	cursor  string
	staging bool
	staged  []*orderv1.Order
	// orders is the live view as last applied, as the server sent it, for
	// consumers that join later; nil before the first snapshot. Each joining
	// consumer gets its own decode, so no consumer's edits reach another.
	orders map[uint64]*orderv1.Order
	state  subState
	// stale is the server's last word on whether the view is current. It
	// outlives a resubscribe or reconnect: the new server subscription says.
	stale       bool
	staleReason string
	// staleOrderIDs are the orders an order_unavailable names. Each
	// OrderStale gets its own copy.
	staleOrderIDs []string
	// unavailable: the server subscription sent Unavailable, so its Ready
	// does not make a stale view current; only Available does. Reset with
	// every new server subscription.
	unavailable bool
	// ready: the server subscription reached the account's read boundary
	// sampled at subscribe. Reset with every new server subscription.
	ready bool
	// retries counts subscribe attempts since the subscription last
	// delivered data; it drives the resubscribe backoff.
	retries    int
	retryTimer *sessionTimer
	// confirmed: the server has confirmed this subscription at least once.
	confirmed bool
	// ackTimer bounds waiting for the current subscribe's confirmation.
	ackTimer *sessionTimer
}

type requestKind int

const (
	requestSubscribe requestKind = iota
	requestRefresh
)

type pendingRequest struct {
	kind requestKind
	s    *orderStreamSub
}

// privateOrderStream carries every account order subscription of a client
// over one private WebSocket. All state is guarded by mu; the reader, token
// fetches and timers take it for each step. Consumers are only ever sent
// to through their bounded queues, never called, so no consumer code runs
// under the lock or on a stream goroutine.
type privateOrderStream struct {
	cfg privateStreamConfig

	mu            sync.Mutex
	subs          map[string]*orderStreamSub
	pending       map[string]pendingRequest
	bySub         map[string]*orderStreamSub
	unsubscribing map[string]struct{}
	sess          *streamSession
	conn          *privateConn
	connecting    bool
	authSent      bool
	authSentAt    time.Time
	// reconnectAttempt is the backoff's step and reconnectAt (on clock.Now)
	// the earliest the next connect may start. Both outlive a run: a run
	// that starts after every consumer left waits out the rest of the last
	// delay, and the backoff goes on from its step.
	reconnectAttempt int
	reconnectAt      time.Time
	reconnectTimer   *sessionTimer
	requestSeq       uint64
}

func newPrivateOrderStream(cfg privateStreamConfig) *privateOrderStream {
	if cfg.maxQueue <= 0 {
		cfg.maxQueue = 1000
	}
	return &privateOrderStream{
		cfg:           cfg,
		subs:          map[string]*orderStreamSub{},
		pending:       map[string]pendingRequest{},
		bySub:         map[string]*orderStreamSub{},
		unsubscribing: map[string]struct{}{},
	}
}

func (p *privateOrderStream) subscribe(ctx context.Context, account uint64) *Subscription[OrderStreamEvent] {
	channel := privateOrdersChannelPrefix + publicid.Format(publicid.Account, account)
	sub := newSubscription[OrderStreamEvent](p.cfg.maxQueue, nil)
	c := &orderConsumer{sub: sub}

	p.mu.Lock()
	defer p.mu.Unlock()
	if p.sess == nil {
		sessCtx, cancel := context.WithCancel(context.Background())
		p.sess = &streamSession{ctx: sessCtx, cancel: cancel}
	}
	c.sess = p.sess
	s, existing := p.subs[channel]
	if !existing {
		s = &orderStreamSub{
			consumers: map[*orderConsumer]struct{}{},
			channel:   channel,
			account:   account,
		}
		p.subs[channel] = s
	}
	s.consumers[c] = struct{}{}
	sub.cancel = func() { p.remove(s, c) }
	c.stopCtx = context.AfterFunc(ctx, sub.Close)
	if existing {
		p.catchUp(s, c)
	} else if p.conn != nil && p.authSent {
		p.subscribeServer(p.conn, s)
	} else if p.conn == nil && !p.connecting && p.reconnectTimer == nil {
		p.openWhenDue()
	}
	return sub
}

// catchUp gives a consumer that joined a running subscription what the
// others already know: OrderStreamConnected first, then the cached view. A
// consumer joining while the subscription is not connected gets both once it
// reconnects.
func (p *privateOrderStream) catchUp(s *orderStreamSub, c *orderConsumer) {
	c.catchUp = true
	if s.state == subConnected {
		p.offer(s, c, OrderStreamConnected{})
	}
}

func (p *privateOrderStream) deliverCached(s *orderStreamSub, c *orderConsumer) {
	if s.orders != nil {
		// Each order decoded when it arrived, so this decode cannot fail.
		orders, err := decode.OrdersFromProto(sortedOrders(s.orders))
		if err != nil {
			p.offer(s, c, OrderStreamError{Err: &sdkerrors.RealtimeError{Msg: "private order stream: " + err.Error(), Err: err}})
		} else {
			// The scales known now, so a consumer joining after the catalogs
			// loaded gets them; a pair still unknown stays unscaled.
			decode.ScaleOrders(orders, p.cfg.quantityScales)
			p.offer(s, c, OrderSnapshot{Orders: orders})
		}
	}
	if s.ready {
		p.offer(s, c, OrderReady{})
	}
	if s.stale {
		p.offer(s, c, OrderStale{Stale: true, Reason: s.staleReason, OrderIDs: slices.Clone(s.staleOrderIDs)})
	}
}

func sortedOrders(orders map[uint64]*orderv1.Order) []*orderv1.Order {
	ids := make([]uint64, 0, len(orders))
	for id := range orders {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	out := make([]*orderv1.Order, 0, len(ids))
	for _, id := range ids {
		out = append(out, orders[id])
	}
	return out
}

// remove drops a consumer; the last one ends the server subscription, and
// the connection when no account is left. When the run ended, it waits for
// the run's goroutines to stop.
func (p *privateOrderStream) remove(s *orderStreamSub, c *orderConsumer) {
	p.mu.Lock()
	if _, ok := s.consumers[c]; ok {
		delete(s.consumers, c)
		p.finish(c, nil, nil)
		if len(s.consumers) == 0 {
			p.teardown(s)
		}
	}
	p.mu.Unlock()
	if c.sess.ctx.Err() != nil {
		c.sess.wg.Wait()
	}
}

// finish closes a consumer's queue; the consumer must already be out of its
// subscription's set, so nothing sends to it any more. callback, when not
// nil, gets err once Err and the closed queue show it. Done closes once every
// error callback of the consumer has returned.
func (p *privateOrderStream) finish(c *orderConsumer, err error, callback func(error)) {
	sub := c.sub
	sub.mu.Lock()
	if err != nil {
		sub.failLocked(err)
	}
	sub.closed = true
	sub.mu.Unlock()
	close(sub.ch)
	if err != nil {
		notify(c, callback, err)
	}
	c.callbacksMu.Lock()
	c.finished = true
	idle := c.callbacks == 0
	c.callbacksMu.Unlock()
	if idle {
		sub.markFinished()
	}
	if c.stopCtx != nil {
		c.stopCtx()
	}
}

// offer queues an event for one consumer. A consumer whose queue is full
// fails with QueueOverflowError instead of losing events.
func (p *privateOrderStream) offer(s *orderStreamSub, c *orderConsumer, event OrderStreamEvent) {
	sub := c.sub
	sub.mu.Lock()
	if sub.closed {
		sub.mu.Unlock()
		return
	}
	select {
	case sub.ch <- event:
		sub.mu.Unlock()
		if _, connected := event.(OrderStreamConnected); connected && c.catchUp {
			c.catchUp = false
			p.deliverCached(s, c)
		}
		return
	default:
	}
	callback := sub.onError
	sub.mu.Unlock()
	err := &sdkerrors.QueueOverflowError{Msg: "private order stream queue full; consumer too slow"}
	delete(s.consumers, c)
	p.finish(c, err, callback)
	if len(s.consumers) == 0 {
		p.teardown(s)
	}
}

func (p *privateOrderStream) deliver(s *orderStreamSub, event OrderStreamEvent) {
	for c := range s.consumers {
		p.offer(s, c, event)
	}
}

// report delivers a non-terminal error to a subscription's consumers.
func (p *privateOrderStream) report(s *orderStreamSub, err error) {
	for c := range s.consumers {
		c.sub.mu.Lock()
		callback := c.sub.onError
		c.sub.mu.Unlock()
		// Counted before the offer, which can fail the consumer: its Done
		// then waits for this callback too.
		start := holdCallback(c, callback, err)
		p.offer(s, c, OrderStreamError{Err: err})
		if testHookReportOffered != nil {
			testHookReportOffered()
		}
		start()
	}
}

// testHookReportOffered, when set by a test, runs in report between a
// consumer's error event and the start of its error callback.
var testHookReportOffered func()

func (p *privateOrderStream) reportAll(err error) {
	for _, s := range p.snapshotSubs() {
		p.report(s, err)
	}
}

// notify runs a SetOnError callback off the stream's goroutines, which call
// it under the stream lock. It counts as a callback of the consumer's
// subscription (internal/callbackmark), so a Close from inside it returns
// without waiting, and the consumer's Done waits for it. Called before the
// consumer finishes.
func notify(c *orderConsumer, callback func(error), err error) {
	holdCallback(c, callback, err)()
}

// holdCallback counts callback with err as running on c, so c's Done waits
// for it, and returns what starts it, as notify does. Called before the
// consumer finishes; start must be called.
func holdCallback(c *orderConsumer, callback func(error), err error) (start func()) {
	if callback == nil {
		return func() {}
	}
	c.callbacksMu.Lock()
	c.callbacks++
	c.callbacksMu.Unlock()
	return func() { go runErrorCallback(c, callback, err) }
}

// runErrorCallback runs a callback holdCallback counted, then closes c's Done
// if c has finished and it was the last.
func runErrorCallback(c *orderConsumer, callback func(error), err error) {
	callbackmark.Run(c.sub, func() { callErrorCallback(callback, err) })
	c.callbacksMu.Lock()
	c.callbacks--
	last := c.finished && c.callbacks == 0
	c.callbacksMu.Unlock()
	if last {
		c.sub.markFinished()
	}
}

func (p *privateOrderStream) snapshotSubs() []*orderStreamSub {
	out := make([]*orderStreamSub, 0, len(p.subs))
	for _, s := range p.subs {
		out = append(out, s)
	}
	return out
}

func (p *privateOrderStream) isCurrent(s *orderStreamSub) bool {
	return p.subs[s.channel] == s
}

// goSession runs f on a goroutine of the current run; nothing once the run
// ended.
func (p *privateOrderStream) goSession(f func(ctx context.Context)) {
	sess := p.sess
	if sess == nil {
		return
	}
	sess.wg.Add(1)
	go func() {
		defer sess.wg.Done()
		f(sess.ctx)
	}()
}

// afterFunc runs f under the stream lock after d, as part of the current
// run; nothing once the run ended.
func (p *privateOrderStream) afterFunc(d time.Duration, f func(t *sessionTimer)) *sessionTimer {
	sess := p.sess
	if sess == nil {
		return nil
	}
	t := &sessionTimer{sess: sess}
	sess.wg.Add(1)
	t.timer = time.AfterFunc(d, func() {
		defer sess.wg.Done()
		p.mu.Lock()
		defer p.mu.Unlock()
		f(t)
	})
	return t
}

// backoff is 0.5 s doubling to 10 s, jittered over the upper half of each step.
// A reconnect can wait longer: see reconnectDelay.
func (p *privateOrderStream) backoff(attempt int) time.Duration {
	ceiling := p.cfg.timing.backoffMax
	if attempt < 30 {
		ceiling = min(ceiling, p.cfg.timing.backoffBase<<(attempt+1))
	}
	half := ceiling / 2
	return half + rand.N(half+1)
}

// open fetches the connect token first: the server closes a socket that
// sends no auth within 5 seconds.
func (p *privateOrderStream) open() {
	sess := p.sess
	p.connecting = true
	p.goSession(func(ctx context.Context) {
		token, err := p.cfg.fetchConnectToken(ctx)
		tokenFailed := err != nil
		var ws *wsconn.Conn
		if err == nil {
			ws, err = p.dial(ctx)
		}
		p.mu.Lock()
		defer p.mu.Unlock()
		if p.sess != sess {
			if ws != nil {
				_ = ws.Close()
			}
			return
		}
		p.connecting = false
		if err != nil {
			if tokenFailed && isTerminalTokenError(err) {
				p.terminateAll(err)
				return
			}
			p.reportAll(err)
			p.scheduleReconnect(reconnectDelay(p.backoff(p.reconnectAttempt), err, 0))
			return
		}
		conn := &privateConn{ws: ws}
		p.conn = conn
		p.authenticate(conn, token)
		p.goSession(func(context.Context) { p.read(conn) })
	})
}

func (p *privateOrderStream) dial(ctx context.Context) (*wsconn.Conn, error) {
	var opts wsconn.DialOptions
	if p.cfg.handshake != nil {
		opts = p.cfg.handshake()
	}
	opts.HandshakeTimeout = p.cfg.timing.dialTimeout
	opts.Subprotocols = []string{privateWSSubprotocol}
	ws, resp, err := wsconn.Dial(ctx, p.cfg.url, opts)
	if err != nil {
		return nil, upgradeAnswerError(&sdkerrors.RealtimeError{Msg: "private order stream: " + redact.URLError(err).Error()}, resp)
	}
	// The server defaults to protobuf frames when it echoes no subprotocol.
	if sp := ws.Subprotocol(); sp != "" && sp != privateWSSubprotocol {
		_ = ws.Close()
		return nil, &sdkerrors.RealtimeError{Msg: "private order stream: server chose subprotocol " + sp}
	}
	ws.SetReadLimit(MaxRealtimeMessageBytes)
	// A server silent past the heartbeat timeout is told why the client
	// closes: closeHeartbeatTimeout, sent within the write timeout.
	ws.SetReadTimeoutClose(closeHeartbeatTimeout, heartbeatTimeoutReason, p.cfg.timing.writeTimeout)
	return ws, nil
}

func isTerminalTokenError(err error) bool {
	var authErr *sdkerrors.AuthError
	var redirected *sdkerrors.RedirectRefusedError
	return errors.As(err, &authErr) || errors.As(err, &redirected)
}

func (p *privateOrderStream) authenticate(conn *privateConn, token string) {
	p.send(conn, &privatewsv1.ClientMessage{Op: &privatewsv1.ClientMessage_Auth{Auth: &privatewsv1.Auth{Token: token}}})
	p.authSent = true
	p.authSentAt = clock.Now()
	for _, s := range p.snapshotSubs() {
		p.subscribeServer(conn, s)
	}
}

func (p *privateOrderStream) reauthenticate(conn *privateConn) {
	p.goSession(func(ctx context.Context) {
		token, err := p.cfg.fetchConnectToken(ctx)
		p.mu.Lock()
		defer p.mu.Unlock()
		if p.conn != conn {
			return
		}
		if err != nil {
			if isTerminalTokenError(err) {
				p.terminateAll(err)
			} else {
				p.reportAll(err)
			}
			return
		}
		p.send(conn, &privatewsv1.ClientMessage{Op: &privatewsv1.ClientMessage_Auth{Auth: &privatewsv1.Auth{Token: token}}})
	})
}

func (p *privateOrderStream) subscribeServer(conn *privateConn, s *orderStreamSub) {
	if !p.isCurrent(s) {
		return
	}
	id := p.nextRequestID()
	p.pending[id] = pendingRequest{kind: requestSubscribe, s: s}
	p.goSession(func(ctx context.Context) {
		token, err := p.cfg.fetchSubscribeToken(ctx, s.channel)
		p.mu.Lock()
		defer p.mu.Unlock()
		if request, ok := p.pending[id]; !ok || request.s != s {
			return
		}
		if err != nil {
			delete(p.pending, id)
			if isTerminalTokenError(err) {
				p.terminate(s, err)
				return
			}
			p.report(s, err)
			p.retrySubscribe(conn, s, err)
			return
		}
		if p.conn != conn {
			return
		}
		p.send(conn, &privatewsv1.ClientMessage{Op: &privatewsv1.ClientMessage_Subscribe{Subscribe: &privatewsv1.Subscribe{
			Id:      id,
			Channel: privatewsv1.Channel_ORDERS,
			Account: s.account,
			Token:   token,
			Cursor:  s.cursor,
		}}})
		p.clearAck(s)
		s.ackTimer = p.afterFunc(p.cfg.timing.subscribeAckTimeout, func(t *sessionTimer) {
			if s.ackTimer != t {
				return
			}
			s.ackTimer = nil
			p.expireSubscribe(conn, s, id)
		})
	})
}

// expireSubscribe handles a subscribe the server never answered: a new
// subscription ends, a confirmed one reports it and subscribes again. A late
// answer is unsubscribed, since its request is gone.
func (p *privateOrderStream) expireSubscribe(conn *privateConn, s *orderStreamSub, id string) {
	if request, ok := p.pending[id]; !ok || request.s != s {
		return
	}
	err := &sdkerrors.RealtimeError{Msg: "private order stream subscribe timed out: subscription not confirmed"}
	if !s.confirmed {
		p.terminate(s, err)
		return
	}
	delete(p.pending, id)
	p.report(s, err)
	if p.conn == conn && p.isCurrent(s) && s.sub == "" {
		p.retrySubscribe(conn, s, nil)
	}
}

func (p *privateOrderStream) clearAck(s *orderStreamSub) {
	s.ackTimer.stop()
	s.ackTimer = nil
}

// testHookResubscribeDelay, when set by a test, sees each resubscribe's
// delay and returns the delay to wait instead.
var testHookResubscribeDelay func(time.Duration) time.Duration

// retrySubscribe subscribes again after a backoff that grows until the
// subscription delivers data, or after the Retry-After of refused, a refused
// subscribe token request, when that is longer (reconnectWait). A subscribe
// that timed out or a gap has no answer: it waits the backoff.
func (p *privateOrderStream) retrySubscribe(conn *privateConn, s *orderStreamSub, refused error) {
	p.clearRetry(s)
	delay := reconnectWait(p.backoff(s.retries), refused)
	if testHookResubscribeDelay != nil {
		delay = testHookResubscribeDelay(delay)
	}
	s.retries++
	s.retryTimer = p.afterFunc(delay, func(t *sessionTimer) {
		if s.retryTimer != t {
			return
		}
		s.retryTimer = nil
		if p.conn == conn && p.isCurrent(s) && s.sub == "" {
			p.subscribeServer(conn, s)
		}
	})
}

func (p *privateOrderStream) clearRetry(s *orderStreamSub) {
	s.retryTimer.stop()
	s.retryTimer = nil
}

func (p *privateOrderStream) refresh(conn *privateConn, s *orderStreamSub) {
	serverSub := s.sub
	p.goSession(func(ctx context.Context) {
		token, err := p.cfg.fetchSubscribeToken(ctx, s.channel)
		p.mu.Lock()
		defer p.mu.Unlock()
		if p.conn != conn || s.sub != serverSub || !p.isCurrent(s) {
			return
		}
		if err != nil {
			// An unrefreshed subscription ends with TOKEN_EXPIRED and resubscribes.
			p.report(s, err)
			return
		}
		id := p.nextRequestID()
		p.pending[id] = pendingRequest{kind: requestRefresh, s: s}
		p.send(conn, &privatewsv1.ClientMessage{Op: &privatewsv1.ClientMessage_SubscribeRefresh{SubscribeRefresh: &privatewsv1.SubscribeRefresh{
			Id:    id,
			Sub:   serverSub,
			Token: token,
		}}})
	})
}

// resubscribe drops the server subscription and subscribes again from the
// last applied cursor: at once the first time, then with backoff until the
// subscription delivers data.
// refuseUnit reports a snapshot or unit that breaks the contract, such as
// an order with a negative quantity, as a *errors.RealtimeError whose Err is
// the *errors.ResponseContractError, and subscribes again from the last
// cursor: nothing of it is delivered.
func (p *privateOrderStream) refuseUnit(conn *privateConn, s *orderStreamSub, err error) {
	p.report(s, &sdkerrors.RealtimeError{Msg: "private order stream: " + err.Error(), Err: err})
	p.resubscribe(conn, s)
}

func (p *privateOrderStream) resubscribe(conn *privateConn, s *orderStreamSub) {
	if s.sub != "" {
		delete(p.bySub, s.sub)
		p.unsubscribe(conn, s.sub)
	}
	s.sub = ""
	s.seq = 0
	s.ready = false
	s.staging = false
	s.staged = nil
	if s.retries > 0 {
		p.retrySubscribe(conn, s, nil)
	} else {
		s.retries = 1
		p.subscribeServer(conn, s)
	}
	// Consumers see the gap as a disconnect and the new Subscribed as a reconnect.
	if s.state == subConnected {
		s.state = subDisconnected
		p.deliver(s, OrderStreamDisconnected{})
	}
}

func (p *privateOrderStream) unsubscribe(conn *privateConn, serverSub string) {
	id := p.nextRequestID()
	p.unsubscribing[id] = struct{}{}
	p.send(conn, &privatewsv1.ClientMessage{Op: &privatewsv1.ClientMessage_Unsubscribe{Unsubscribe: &privatewsv1.Unsubscribe{
		Id:  id,
		Sub: serverSub,
	}}})
}

func (p *privateOrderStream) read(conn *privateConn) {
	for {
		_ = conn.ws.SetReadDeadline(time.Now().Add(p.cfg.timing.heartbeatTimeout))
		messageType, data, err := conn.ws.ReadMessage()
		if err != nil {
			code, reason := p.closeInfo(err)
			p.mu.Lock()
			p.onClosed(conn, code, reason)
			p.mu.Unlock()
			return
		}
		p.mu.Lock()
		p.onFrame(conn, messageType, data)
		p.mu.Unlock()
	}
}

// closeInfo maps a read error to a close code. A connection silent past the
// heartbeat timeout has been closed by the client with 4000
// (SetReadTimeoutClose).
func (p *privateOrderStream) closeInfo(err error) (int, string) {
	var netErr net.Error
	if errors.As(err, &netErr) && netErr.Timeout() {
		return closeHeartbeatTimeout, heartbeatTimeoutReason
	}
	var closeErr *wsconn.CloseError
	if errors.As(err, &closeErr) {
		return closeErr.Code, closeErr.Text
	}
	return wsconn.CloseAbnormalClosure, err.Error()
}

func (p *privateOrderStream) onFrame(conn *privateConn, messageType int, data []byte) {
	if p.conn != conn {
		return
	}
	if messageType != wsconn.BinaryMessage {
		p.reportAll(&sdkerrors.RealtimeError{Msg: "private order stream: expected a binary frame"})
		return
	}
	msg := &privatewsv1.ServerMessage{}
	if err := proto.Unmarshal(data, msg); err != nil {
		p.reportAll(&sdkerrors.RealtimeError{Msg: "private order stream: invalid frame: " + err.Error()})
		return
	}

	switch frame := msg.GetFrame().(type) {
	case *privatewsv1.ServerMessage_Subscribed:
		request, ok := p.pending[frame.Subscribed.GetId()]
		if !ok || request.kind != requestSubscribe {
			// Its consumers left before the server confirmed it.
			if msg.GetSub() != "" {
				p.unsubscribe(conn, msg.GetSub())
			}
			return
		}
		delete(p.pending, frame.Subscribed.GetId())
		s := request.s
		p.clearAck(s)
		s.confirmed = true
		s.sub = msg.GetSub()
		s.seq = 0
		s.ready = false
		s.unavailable = false
		p.bySub[s.sub] = s
		if s.state != subConnected {
			s.state = subConnected
			p.deliver(s, OrderStreamConnected{})
		}
		// A stale view stays stale until the new subscription says otherwise:
		// it sends any Unavailable still current before its Ready.
		return
	case *privatewsv1.ServerMessage_SubscribeRefreshed:
		delete(p.pending, frame.SubscribeRefreshed.GetId())
		return
	case *privatewsv1.ServerMessage_Unsubscribed:
		if _, ok := p.unsubscribing[frame.Unsubscribed.GetId()]; ok {
			delete(p.unsubscribing, frame.Unsubscribed.GetId())
			return
		}
	case *privatewsv1.ServerMessage_Error:
		p.onRequestError(conn, msg.GetSub(), frame.Error)
		return
	case *privatewsv1.ServerMessage_TokenExpiring:
		p.reauthenticate(conn)
		return
	}

	s := p.bySub[msg.GetSub()]
	if s == nil {
		return
	}
	// A frame kind this client does not know is skipped, but its seq counts.
	if seq := msg.GetSeq(); seq > 0 {
		if seq != s.seq+1 {
			p.resubscribe(conn, s)
			return
		}
		s.seq = seq
	}

	switch frame := msg.GetFrame().(type) {
	case *privatewsv1.ServerMessage_SnapshotBegin:
		s.staging = true
		s.staged = nil
	case *privatewsv1.ServerMessage_SnapshotPage:
		if s.staging {
			s.staged = append(s.staged, frame.SnapshotPage.GetOrders()...)
		}
	case *privatewsv1.ServerMessage_SnapshotEnd:
		staged, staging := s.staged, s.staging
		s.staging = false
		s.staged = nil
		if !staging || len(staged) != int(frame.SnapshotEnd.GetCount()) {
			s.cursor = ""
			p.resubscribe(conn, s)
			return
		}
		orders, err := decode.OrderStreamOrdersFromProto("SnapshotPage", staged)
		if err != nil {
			s.cursor = ""
			p.refuseUnit(conn, s, err)
			return
		}
		s.cursor = frame.SnapshotEnd.GetCursor()
		s.retries = 0
		decode.ScaleOrders(orders, p.cfg.quantityScales)
		s.orders = make(map[uint64]*orderv1.Order, len(staged))
		for _, order := range staged {
			s.orders[order.GetOrderId()] = order
		}
		p.deliver(s, OrderSnapshot{Orders: orders})
	case *privatewsv1.ServerMessage_Unit:
		unit := frame.Unit
		orders, err := decode.OrderStreamOrdersFromProto("Unit", unit.GetOrders())
		if err != nil {
			p.refuseUnit(conn, s, err)
			return
		}
		removed, err := decode.OrderUnitRemovedIDsFromProto(unit)
		if err != nil {
			p.refuseUnit(conn, s, err)
			return
		}
		events, err := decode.OrderUnitEventsFromProto(unit.GetEvents(), unit.GetOrders())
		if err != nil {
			p.refuseUnit(conn, s, err)
			return
		}
		s.cursor = unit.GetNextCursor()
		s.retries = 0
		decode.ScaleOrders(orders, p.cfg.quantityScales)
		decode.ScaleOrderUnitEvents(events, p.cfg.quantityScales)
		if s.orders != nil {
			for _, order := range unit.GetOrders() {
				s.orders[order.GetOrderId()] = order
			}
			for _, id := range unit.GetRemovedOrderIds() {
				delete(s.orders, id)
			}
		}
		p.deliver(s, OrderUnit{
			Orders:          orders,
			RemovedOrderIDs: removed,
			Events:          events,
		})
	case *privatewsv1.ServerMessage_Covered:
		s.cursor = frame.Covered.GetCursor()
		s.retries = 0
	case *privatewsv1.ServerMessage_Ready:
		// A resumed subscription on a quiet account delivers no data, only this.
		s.retries = 0
		if !s.ready {
			s.ready = true
			p.deliver(s, OrderReady{})
		}
		// Ready without an Unavailable before it: what was stale is current.
		if !s.unavailable {
			p.markCurrent(s)
		}
	case *privatewsv1.ServerMessage_ResyncRequired:
		// The snapshot that follows replaces the state; nothing in between is delivered.
		s.staging = false
		s.staged = nil
	case *privatewsv1.ServerMessage_Unavailable:
		// An Unavailable carries the full list: it replaces the earlier reason
		// and order IDs, and one that repeats them changes nothing.
		reason, orderIDs, err := decodeUnavailable(frame.Unavailable)
		if err != nil {
			p.refuseUnit(conn, s, err)
			return
		}
		s.unavailable = true
		if s.stale && s.staleReason == reason && slices.Equal(s.staleOrderIDs, orderIDs) {
			return
		}
		s.stale = true
		s.staleReason = reason
		s.staleOrderIDs = orderIDs
		p.deliver(s, OrderStale{Stale: true, Reason: s.staleReason, OrderIDs: slices.Clone(s.staleOrderIDs)})
	case *privatewsv1.ServerMessage_Available:
		p.markCurrent(s)
	case *privatewsv1.ServerMessage_SubscribeExpiring:
		p.refresh(conn, s)
	case *privatewsv1.ServerMessage_Unsubscribed:
		// The server ended it: its token expired, or for a reason this client does not know.
		delete(p.bySub, s.sub)
		s.sub = ""
		p.resubscribe(conn, s)
	}
}

// markCurrent clears a stale view and tells the consumers once.
func (p *privateOrderStream) markCurrent(s *orderStreamSub) {
	if !s.stale {
		return
	}
	s.stale = false
	s.staleReason = ""
	s.staleOrderIDs = nil
	p.deliver(s, OrderStale{Stale: false})
}

// decodeUnavailable returns an Unavailable's reason and the public IDs of
// the orders it names. Only ORDER_UNAVAILABLE names orders: every other
// reason, one this client does not know included, covers the whole view, so
// order IDs sent with it are dropped. An ORDER_UNAVAILABLE that names order 0
// breaks the contract and returns a *errors.ResponseContractError.
func decodeUnavailable(u *privatewsv1.Unavailable) (string, []string, error) {
	reason := unavailableReason(u.GetReason())
	if u.GetReason() != privatewsv1.UnavailableReason_ORDER_UNAVAILABLE {
		return reason, nil, nil
	}
	orderIDs, err := decode.UnavailableOrderIDsFromProto(u)
	return reason, orderIDs, err
}

func unavailableReason(reason privatewsv1.UnavailableReason) string {
	if reason == privatewsv1.UnavailableReason_UNAVAILABLE_REASON_UNSPECIFIED {
		return ""
	}
	return strings.ToLower(reason.String())
}

func (p *privateOrderStream) onRequestError(conn *privateConn, serverSub string, requestErr *privatewsv1.RequestError) {
	id := requestErr.GetId()
	if id != "" {
		if _, ok := p.unsubscribing[id]; ok {
			delete(p.unsubscribing, id)
			return
		}
	}
	var request pendingRequest
	hasRequest := false
	if id != "" {
		request, hasRequest = p.pending[id]
		// The answer to a request already answered, or whose subscription has gone.
		if !hasRequest {
			return
		}
		delete(p.pending, id)
	}
	s := request.s
	if !hasRequest {
		s = p.bySub[serverSub]
	}
	code := requestErr.GetCode().String()
	message := requestErr.GetMessage()
	if message == "" {
		message = "private order stream request failed: " + code
	}
	err := &sdkerrors.RealtimeError{Msg: message, Code: code}
	if s == nil {
		p.reportAll(err)
		return
	}
	if hasRequest && request.kind == requestSubscribe {
		if requestErr.GetCode() == privatewsv1.RequestError_CURSOR_INVALID {
			s.cursor = ""
			p.subscribeServer(conn, s)
			return
		}
		p.terminate(s, err)
		return
	}
	if requestErr.GetCode() == privatewsv1.RequestError_SUBSCRIPTION_UNKNOWN && s.sub == serverSub {
		delete(p.bySub, s.sub)
		s.sub = ""
		p.resubscribe(conn, s)
		return
	}
	p.report(s, err)
}

func (p *privateOrderStream) onClosed(conn *privateConn, code int, reason string) {
	if p.conn != conn {
		return
	}
	stable := p.stable()
	p.detach()
	_ = conn.ws.Close()
	if stable {
		p.reconnectAttempt = 0
	}
	if len(p.subs) == 0 {
		return
	}
	// A malformed frame (4400) and a refused connect token (4403) recur on every reconnect.
	if code == 4400 || code == 4403 {
		if reason == "" {
			reason = "private WebSocket closed with code " + strconv.Itoa(code)
		}
		p.terminateAll(&sdkerrors.RealtimeError{Msg: reason, CloseCode: code})
		return
	}
	p.scheduleReconnect(reconnectDelay(p.backoff(p.reconnectAttempt), nil, code))
	// A close that reconnects is not an error.
	for _, s := range p.snapshotSubs() {
		if s.state == subConnected {
			s.state = subDisconnected
			p.deliver(s, OrderStreamDisconnected{})
		}
	}
}

// tryAgainLaterDelay is the least a reconnect waits after the server closed
// the connection with 1013 (try again later), as it does to shed connections
// at capacity: the backoff's first steps would come back sooner.
const tryAgainLaterDelay = time.Second

// reconnectDelay is how long the stream waits before connecting again after
// backoff's step: longer when the server asked for more. An attempt refused
// with Retry-After (errors.RetryAfter of refused), a connect token's answer
// or the WebSocket upgrade's, waits that long, bounded as the SDK's REST
// retries bound it; a connection closed with 1013 waits at least
// tryAgainLaterDelay. Every other close keeps the backoff's delay.
func reconnectDelay(backoff time.Duration, refused error, closeCode int) time.Duration {
	if closeCode == wsconn.CloseTryAgainLater {
		backoff = max(backoff, tryAgainLaterDelay)
	}
	return retrywait.AtLeast(backoff, sdkerrors.RetryAfter(refused))
}

// scheduleReconnect connects again after delay, a reconnectDelay of the
// current attempt's backoff, and counts the attempt.
func (p *privateOrderStream) scheduleReconnect(delay time.Duration) {
	p.reconnectAttempt++
	p.reconnectAt = clock.Now().Add(delay)
	p.reconnectAfter(delay)
}

// openWhenDue connects at once, or once what is left of the last reconnect
// delay has passed: every consumer may have left during it, and another
// subscribed since.
func (p *privateOrderStream) openWhenDue() {
	if wait := p.reconnectAt.Sub(clock.Now()); wait > 0 {
		p.reconnectAfter(wait)
		return
	}
	p.open()
}

// reconnectAfter connects again after d, unless a connection came up since
// or no subscription is left.
func (p *privateOrderStream) reconnectAfter(d time.Duration) {
	p.reconnectTimer = p.afterFunc(d, func(t *sessionTimer) {
		if p.reconnectTimer != t {
			return
		}
		p.reconnectTimer = nil
		if len(p.subs) > 0 && p.conn == nil && !p.connecting {
			p.open()
		}
	})
}

// stable reports whether the connection has been up for the stable period,
// which resets the backoff when it ends.
func (p *privateOrderStream) stable() bool {
	return p.authSent && clock.Now().Sub(p.authSentAt) >= p.cfg.timing.stableAfter
}

// detach forgets the current connection and every server subscription on it.
func (p *privateOrderStream) detach() {
	p.conn = nil
	p.authSent = false
	clear(p.pending)
	clear(p.bySub)
	clear(p.unsubscribing)
	for _, s := range p.subs {
		p.clearRetry(s)
		p.clearAck(s)
		s.sub = ""
		s.seq = 0
		s.ready = false
		s.staging = false
		s.staged = nil
	}
}

// shutdown ends the run: it closes the connection and cancels every
// goroutine and timer of the run. The reconnect pacing stays: a connection
// up for the stable period resets the backoff, as its close would have, and
// a shorter one leaves it at its step.
func (p *privateOrderStream) shutdown() {
	conn := p.conn
	if p.stable() {
		p.reconnectAttempt = 0
	}
	p.detach()
	p.reconnectTimer.stop()
	p.reconnectTimer = nil
	p.connecting = false
	if p.sess != nil {
		p.sess.cancel()
		p.sess = nil
	}
	if conn != nil {
		_ = conn.ws.WriteClose(wsconn.CloseNormalClosure, "", time.Now().Add(p.cfg.timing.writeTimeout))
		_ = conn.ws.Close()
	}
}

func (p *privateOrderStream) teardown(s *orderStreamSub) {
	if !p.isCurrent(s) {
		return
	}
	delete(p.subs, s.channel)
	for c := range s.consumers {
		delete(s.consumers, c)
		p.finish(c, nil, nil)
	}
	p.clearRetry(s)
	p.clearAck(s)
	if p.conn != nil && s.sub != "" {
		delete(p.bySub, s.sub)
		p.unsubscribe(p.conn, s.sub)
	}
	s.sub = ""
	for id, request := range p.pending {
		if request.s == s {
			delete(p.pending, id)
		}
	}
	if len(p.subs) == 0 {
		p.shutdown()
	}
}

// terminate ends a subscription with err: its consumers get the error and a
// disconnect, then their queues close with Err set.
func (p *privateOrderStream) terminate(s *orderStreamSub, err error) {
	if !p.isCurrent(s) {
		return
	}
	p.report(s, err)
	if s.state != subDisconnected {
		s.state = subDisconnected
		p.deliver(s, OrderStreamDisconnected{})
	}
	for c := range s.consumers {
		delete(s.consumers, c)
		// report gave err to the callbacks.
		p.finish(c, err, nil)
	}
	p.teardown(s)
}

func (p *privateOrderStream) terminateAll(err error) {
	for _, s := range p.snapshotSubs() {
		p.terminate(s, err)
	}
}

func (p *privateOrderStream) send(conn *privateConn, msg *privatewsv1.ClientMessage) {
	if p.conn != conn {
		return
	}
	data, err := proto.Marshal(msg)
	if err != nil {
		p.reportAll(&sdkerrors.RealtimeError{Msg: fmt.Sprintf("private order stream: encode %T: %v", msg.GetOp(), err)})
		return
	}
	_ = conn.ws.SetWriteDeadline(time.Now().Add(p.cfg.timing.writeTimeout))
	if err := conn.ws.WriteMessage(wsconn.BinaryMessage, data); err != nil {
		// The reader sees the broken connection and reconnects.
		_ = conn.ws.Close()
	}
}

func (p *privateOrderStream) nextRequestID() string {
	p.requestSeq++
	return strconv.FormatUint(p.requestSeq, 10)
}
