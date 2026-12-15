package realtime

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Fabric-Labs/polyester-sdk-go/auth"
	"github.com/Fabric-Labs/polyester-sdk-go/codecs/decode"
	sdkerrors "github.com/Fabric-Labs/polyester-sdk-go/errors"
	"github.com/Fabric-Labs/polyester-sdk-go/internal/callbackmark"
	"github.com/Fabric-Labs/polyester-sdk-go/internal/redact"
	"github.com/Fabric-Labs/polyester-sdk-go/internal/retrywait"
	"github.com/Fabric-Labs/polyester-sdk-go/internal/wsconn"
	"github.com/Fabric-Labs/polyester-sdk-go/useragent"
)

const centrifugoProtobufSubprotocol = "centrifuge-protobuf"

// MaxRealtimeMessageBytes bounds inbound WebSocket buffering and protobuf records.
const MaxRealtimeMessageBytes int64 = 8 * 1024 * 1024

type terminalRealtimeError struct {
	err error
}

func (e *terminalRealtimeError) Error() string { return e.err.Error() }
func (e *terminalRealtimeError) Unwrap() error { return e.err }

func terminalRealtime(message string) error {
	return &terminalRealtimeError{err: &sdkerrors.RealtimeError{Msg: message}}
}

// terminalRealtimeCause ends the stream with cause kept typed behind the
// *errors.RealtimeError, so errors.As reaches it.
func terminalRealtimeCause(message string, cause error) error {
	return &terminalRealtimeError{err: &sdkerrors.RealtimeError{Msg: message + ": " + cause.Error(), Err: cause}}
}

// Client connects to Centrifugo for public and private protobuf channels, and
// to the private WebSocket for account order streams (SubscribeOrders).
type Client struct {
	wsURL       string
	apiURL      string
	credentials *auth.Credentials
	http        *http.Client
	maxQueue    int
	// handshakeHTTP performs the WebSocket handshakes; nil gives each one a
	// client of its own that uses the environment's proxy. See
	// SetHandshakeHTTPClient.
	handshakeHTTP atomic.Pointer[http.Client]
	// privateTiming is the private order stream's protocol timing.
	privateTiming privateStreamTiming
	// renewalUnit is the unit of a Centrifugo token TTL: a second; tests
	// shorten it.
	renewalUnit time.Duration
	// access decides whether a subscription the server ended may resume.
	access *subaccountAccess

	mu     sync.Mutex
	closed bool
	// subsMu guards subs and nextSub. It is taken last and holds no other
	// lock: a subscription leaves subs as it finishes, which can be under
	// the private order stream's lock.
	subsMu sync.Mutex
	// subs close the subscriptions that have not finished, by the order they
	// were tracked in; a subscription leaves once it has finished, closed,
	// cancelled, failed or never set up.
	subs    map[uint64]func()
	nextSub uint64
	// orders carries every account order stream; created on first use.
	orders *privateOrderStream
	// quantityScales finds a pair's base quantity scale for the private
	// order stream's orders and fills; unset leaves them unscaled.
	quantityScales atomic.Pointer[decode.BaseQuantityScales]
	// noUpdateWarning leaves the WebSocket handshake answers'
	// Polyester-SDK-Latest header unread; see DisableUpdateWarning.
	noUpdateWarning atomic.Bool
}

// DisableUpdateWarning has the client's WebSocket handshakes log no update
// warning (see useragent.NoteResponse). The token requests go through the
// HTTP client the client was made with, which notes its own answers.
func (c *Client) DisableUpdateWarning() {
	if c != nil {
		c.noUpdateWarning.Store(true)
	}
}

// SetBaseQuantityScales sets how the private order stream finds a pair's base
// quantity scale, so its orders and fills carry it as the order reads do. The
// client polyester.New builds uses its catalogs'
// BaseQuantityScaleForSymbolID. Without it, or for a pair it does not know,
// stream quantities have no scale.
func (c *Client) SetBaseQuantityScales(scales decode.BaseQuantityScales) {
	if c == nil {
		return
	}
	c.quantityScales.Store(&scales)
}

// baseQuantityScale looks a pair's base quantity scale up with the function
// SetBaseQuantityScales set; false when none is set or it does not know it.
func (c *Client) baseQuantityScale(symbolID uint32) (int, bool) {
	scales := c.quantityScales.Load()
	if scales == nil || *scales == nil {
		return 0, false
	}
	return (*scales)(symbolID)
}

// SetHandshakeHTTPClient sets the HTTP client that performs the client's
// WebSocket handshakes, in place of the one NewClient was given, which keeps
// making the token requests. Its Transport supplies the proxy, the TLS
// settings and the dialer; nil gives each handshake a client of its own that
// uses the environment's proxy (http.ProxyFromEnvironment). Redirects are
// never followed, and an *http.Transport is cloned for each connection.
// polyester.New sets its Config.HTTPClient here. A connection already open
// keeps the client it was dialed with.
func (c *Client) SetHandshakeHTTPClient(httpClient *http.Client) {
	if c != nil {
		c.handshakeHTTP.Store(httpClient)
	}
}

// handshakeOptions are the settings every WebSocket handshake of the client
// shares: its handshake HTTP client, or, without one, the environment's
// proxy, the SDK's User-Agent, as the market stream sends, and whether the
// answer's update header is read.
func (c *Client) handshakeOptions() wsconn.DialOptions {
	return wsconn.DialOptions{
		HTTPClient:      c.handshakeHTTP.Load(),
		Proxy:           http.ProxyFromEnvironment,
		Header:          http.Header{useragent.Header: {useragent.String()}},
		NoUpdateWarning: c.noUpdateWarning.Load(),
	}
}

// NewClient creates a realtime client. httpClient makes the token requests
// and performs the WebSocket handshakes (see SetHandshakeHTTPClient); nil
// makes the token requests with a client that times out after 10 seconds,
// and the handshakes with the environment's proxy.
func NewClient(wsURL string, apiURL string, credentials *auth.Credentials, httpClient *http.Client, maxQueue int) *Client {
	handshakeHTTP := httpClient
	if httpClient == nil {
		httpClient = &http.Client{Timeout: 10 * time.Second}
	}
	// Token requests are signed: they never follow a redirect. This wrapper
	// only names the SDK: the caller's client notes the answers when it is
	// the SDK's own, and every WebSocket handshake notes its answer.
	httpClient = useragent.Wrap(auth.RefuseSignedRedirects(httpClient), true)
	c := &Client{
		wsURL:         normalizeWSURL(wsURL),
		apiURL:        apiURL,
		credentials:   credentials,
		http:          httpClient,
		maxQueue:      maxQueue,
		privateTiming: defaultPrivateStreamTiming,
		renewalUnit:   time.Second,
	}
	c.handshakeHTTP.Store(handshakeHTTP)
	c.access = newSubaccountAccess(c, defaultResubscribeTiming)
	return c
}

// Close permanently closes the client and cancels all tracked subscriptions.
// Create a new Client to subscribe again.
func (c *Client) Close() {
	if c == nil {
		return
	}
	c.mu.Lock()
	c.closed = true
	c.subsMu.Lock()
	subs := c.subs
	c.subs = nil
	c.subsMu.Unlock()
	c.mu.Unlock()
	for _, id := range slices.Sorted(maps.Keys(subs)) {
		subs[id]()
	}
}

// trackSubscriptionLocked registers closeFn for Close; c.mu must be held and
// the client open. The untrack it returns takes only subsMu, so it may run
// under any other lock.
func (c *Client) trackSubscriptionLocked(closeFn func()) (untrack func()) {
	c.subsMu.Lock()
	defer c.subsMu.Unlock()
	if c.subs == nil {
		c.subs = map[uint64]func(){}
	}
	c.nextSub++
	id := c.nextSub
	c.subs[id] = closeFn
	return func() {
		c.subsMu.Lock()
		defer c.subsMu.Unlock()
		delete(c.subs, id)
	}
}

func normalizeWSURL(wsURL string) string {
	url := strings.TrimRight(wsURL, "/")
	if strings.HasSuffix(url, "/connection/websocket") {
		return url
	}
	return url + "/connection/websocket"
}

func isPrivateChannel(channel string) bool {
	return strings.HasPrefix(channel, "private:")
}

// SubscribeProtoOptions configures protobuf subscription behavior.
type SubscribeProtoOptions struct {
	// AutoReconnect controls whether the transport reconnects after disconnect.
	// Default true. False ends the subscription at the first lost connection,
	// with Err set, instead of yielding EventDisconnected and resuming.
	AutoReconnect *bool
}

func autoReconnectEnabled(opts *SubscribeProtoOptions) bool {
	if opts == nil || opts.AutoReconnect == nil {
		return true
	}
	return *opts.AutoReconnect
}

// SubscribeProto subscribes to a protobuf Centrifugo channel. The subscription
// yields an Event per publication, and its connection's drops and resumes in
// the same order (see Event).
func SubscribeProto[T any](ctx context.Context, c *Client, channel string, decode func([]byte) (T, error)) (*Subscription[Event[T]], error) {
	return SubscribeProtoWithOptions(ctx, c, channel, decode, nil)
}

// SubscribeProtoBatch subscribes to a protobuf Centrifugo channel whose
// publications each carry a batch of events. decode returns the events of one
// publication in order; each arrives as its own message. A publication that
// does not decode fails the subscription, as with SubscribeProto.
func SubscribeProtoBatch[T any](ctx context.Context, c *Client, channel string, decode func([]byte) ([]T, error)) (*Subscription[Event[T]], error) {
	return subscribeProto(ctx, c, channel, decode, nil)
}

// SubscribeProtoWithOptions subscribes with optional reconnect control.
//
// It waits for the Centrifugo connect/subscribe handshake (including private
// token fetch) to succeed before returning. Initial auth/handshake failures are
// returned immediately and do not reconnect in the background.
func SubscribeProtoWithOptions[T any](
	ctx context.Context,
	c *Client,
	channel string,
	decode func([]byte) (T, error),
	opts *SubscribeProtoOptions,
) (*Subscription[Event[T]], error) {
	return subscribeProto(ctx, c, channel, func(payload []byte) ([]T, error) {
		item, err := decode(payload)
		if err != nil {
			return nil, err
		}
		return []T{item}, nil
	}, opts)
}

func subscribeProto[T any](
	ctx context.Context,
	c *Client,
	channel string,
	decode func([]byte) ([]T, error),
	opts *SubscribeProtoOptions,
) (*Subscription[Event[T]], error) {
	if c == nil {
		return nil, &sdkerrors.RealtimeError{Msg: "Realtime client is not configured"}
	}
	if isPrivateChannel(channel) {
		if c.credentials == nil {
			return nil, &sdkerrors.AuthError{Msg: fmt.Sprintf(`Cannot subscribe to private channel "%s" without API-key credentials`, channel)}
		}
		if c.apiURL == "" {
			return nil, &sdkerrors.RealtimeError{Msg: "Realtime private channels require api_url"}
		}
	}

	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return nil, ErrClientClosed
	}
	runCtx, cancel := context.WithCancel(ctx)
	sub := newSubscription[Event[T]](c.maxQueue, cancel)
	// Register while holding the lock Close takes, so it cannot miss this sub.
	sub.setUntrack(c.trackSubscriptionLocked(func() { sub.Close() }))
	c.mu.Unlock()
	reconnect := autoReconnectEnabled(opts)
	readyCh := make(chan error, 1)
	var readySent atomic.Bool
	sendReady := func(err error) {
		if readySent.CompareAndSwap(false, true) {
			readyCh <- err
		}
	}

	go func() {
		defer close(sub.ch)
		defer sub.markFinished()
		defer sendReady(&sdkerrors.RealtimeError{Msg: "realtime subscription ended before handshake"})
		// The run goroutine runs as a callback of sub (internal/callbackmark):
		// the caller's decoder and the error callbacks it calls run on it, so a
		// Close made from any of them signals shutdown and returns. The mark
		// covers the whole loop, not each publication.
		callbackmark.Run(sub, func() {
			var backoff reconnectBackoff
			var resume *resubscribeAttempt
			var stream streamState
			// disconnected tells the consumer the connection dropped, once
			// per time it was told the subscription is up. False when the
			// subscription ended instead.
			disconnected := func(err error) bool {
				if !stream.up {
					return true
				}
				stream.up = false
				return sub.enqueue(Event[T]{Kind: EventDisconnected, Err: err})
			}
			for {
				if runCtx.Err() != nil {
					return
				}
				err := runSubscriptionOnce(runCtx, c, channel, decode, sub, &stream, func() {
					backoff.reset()
					if resume != nil {
						resume.noteReady(time.Now())
					}
					sendReady(nil)
				})
				if err == nil || runCtx.Err() != nil {
					return
				}
				// Overflow and other terminal subscription faults must not reconnect.
				if sub.Err() != nil {
					return
				}
				var terminal *terminalRealtimeError
				var redirected *sdkerrors.RedirectRefusedError
				if errors.As(err, &terminal) || errors.As(err, &redirected) {
					// Before the first handshake the caller gets this refusal
					// itself, with its answer.
					sendReady(err)
					sub.fail(err)
					return
				}
				var ended *serverUnsubscribedError
				if errors.As(err, &ended) && !ended.temporary() {
					if !reconnect {
						sub.fail(ended.stop(channel, sdkerrors.SubscriptionEndNotResubscribable, nil))
						return
					}
					// The consumer hears of the drop now, not after the
					// access check that decides whether it resumes.
					if c.access.resumable(channel) && !disconnected(err) {
						return
					}
					resume = c.access.attemptAfter(resume, ended, time.Now())
				}
				if resume != nil && !resume.ready {
					// The server ended this subscription: resume, or say why not.
					resume.note(err)
					var authRefused *sdkerrors.AuthError
					if errors.As(err, &authRefused) {
						sub.fail(resume.ended.stop(channel, sdkerrors.SubscriptionEndTokenRefused, err))
						return
					}
					if isRefusal(err) {
						sub.fail(resume.ended.stop(channel, sdkerrors.SubscriptionEndNotResubscribable, err))
						return
					}
					if stop := c.access.awaitResume(runCtx, channel, resume); stop != nil {
						sub.fail(stop)
						return
					}
					continue
				}
				// Match Rust: first handshake failure is terminal (no silent reconnect).
				if !readySent.Load() {
					sendReady(err)
					return
				}
				// A refused token, channel or connection does not change by
				// retrying: it ends the stream.
				if !reconnect || isRefusal(err) {
					sub.fail(err)
					return
				}
				sub.notifyError(err)
				if !disconnected(err) {
					return
				}
				// Never sooner than the Retry-After of a refused upgrade or
				// token request.
				if !waitReconnect(runCtx, reconnectWait(backoff.next(), err)) {
					return
				}
			}
		})
	}()

	select {
	case err := <-readyCh:
		if err != nil {
			cancel()
			<-sub.done
			return nil, err
		}
		return sub, nil
	case <-ctx.Done():
		cancel()
		<-sub.done
		return nil, ctx.Err()
	}
}

// streamState is a Centrifugo subscription's stream across its connections.
type streamState struct {
	// position is the stream position of the last publication delivered,
	// nil when the channel keeps none. A resubscribe recovers from it.
	position *streamPosition
	// started is set once the first subscribe succeeded.
	started bool
	// up reports that the consumer was last told the subscription is up: by
	// its first subscribe or an EventResumed.
	up bool
}

func runSubscriptionOnce[T any](
	ctx context.Context,
	c *Client,
	channel string,
	decode func([]byte) ([]T, error),
	sub *Subscription[Event[T]],
	stream *streamState,
	onReady func(),
) error {
	opts := c.handshakeOptions()
	opts.HandshakeTimeout = 10 * time.Second
	opts.Subprotocols = []string{centrifugoProtobufSubprotocol}
	conn, resp, err := wsconn.Dial(ctx, c.wsURL, opts)
	if err != nil {
		return upgradeAnswerError(&sdkerrors.RealtimeError{Msg: redact.URLError(err).Error()}, resp)
	}
	defer func() { _ = conn.Close() }()
	conn.SetReadLimit(MaxRealtimeMessageBytes)
	// Abort ReadMessage promptly when the subscription context is canceled.
	abortWatcherDone := make(chan struct{})
	defer close(abortWatcherDone)
	go func() {
		select {
		case <-ctx.Done():
			_ = conn.Close()
		case <-abortWatcherDone:
		}
	}()
	if conn.Subprotocol() != centrifugoProtobufSubprotocol {
		return &sdkerrors.RealtimeError{Msg: "server did not negotiate centrifuge-protobuf websocket subprotocol"}
	}

	var pending []incomingMessage
	write := func(frame []byte) error { return conn.WriteMessage(wsconn.BinaryMessage, frame) }
	// A resubscribe asks to recover from the last delivered position.
	var recoverFrom *streamPosition
	if stream.position != nil {
		position := *stream.position
		recoverFrom = &position
	}
	var subscribed incomingMessage
	var renewer *tokenRenewer
	if isPrivateChannel(channel) {
		token, err := fetchConnectionToken(ctx, c.http, c.credentials, c.apiURL)
		if err != nil {
			return err
		}
		connected, err := centrifugoConnect(ctx, conn, token, &pending)
		if err != nil {
			return err
		}
		// The connection token's TTL runs from here, through the rest of setup.
		connectedAt := time.Now()
		subToken, err := fetchSubscriptionToken(ctx, c.http, c.credentials, c.apiURL, channel)
		if err != nil {
			return err
		}
		subscribed, err = centrifugoSubscribe(ctx, conn, channel, subToken, recoverFrom, &pending)
		if err != nil {
			return err
		}
		subscribedAt := time.Now()
		renewer = newTokenRenewer(ctx, conn, channel, c.renewalUnit, 3, func(ctx context.Context, kind renewalKind) (string, error) {
			if kind == renewConnection {
				return fetchConnectionToken(ctx, c.http, c.credentials, c.apiURL)
			}
			return fetchSubscriptionToken(ctx, c.http, c.credentials, c.apiURL, channel)
		}, sub.notifyError)
		defer renewer.stop()
		write = renewer.write
		renewer.schedule(renewConnection, connectedAt, connected.expires, connected.ttl)
		renewer.schedule(renewSubscription, subscribedAt, subscribed.expires, subscribed.ttl)
	} else {
		if _, err := centrifugoConnect(ctx, conn, "", &pending); err != nil {
			return err
		}
		if subscribed, err = centrifugoSubscribe(ctx, conn, channel, "", recoverFrom, &pending); err != nil {
			return err
		}
	}
	if onReady != nil {
		onReady()
	}
	subaccountsChannel := strings.HasPrefix(channel, subaccountsChannelPrefix)
	// stop is the error that ends this connection when an item is not queued.
	stop := func() error {
		if err := sub.Err(); err != nil {
			return err
		}
		return ctx.Err()
	}
	// prepare decodes a publication unless the stream delivered it already
	// (duplicate), and moves position past it.
	prepare := func(message incomingMessage, position *streamPosition) (items []T, duplicate bool, err error) {
		if position != nil && message.offset != 0 {
			if message.offset <= position.offset {
				return nil, true, nil
			}
			position.offset = message.offset
		}
		items, err = decode(message.data)
		if err != nil {
			return nil, false, terminalRealtimeCause("invalid realtime publication", err)
		}
		return items, false, nil
	}
	// send queues a publication's items; false when they were not queued.
	send := func(items []T) bool {
		for _, item := range items {
			if !sub.enqueue(Event[T]{Kind: EventPublication, Publication: item}) {
				return false
			}
		}
		return true
	}
	// deliver queues a live publication unless the stream delivered it
	// already, and moves the stream position past it. False when it was not
	// queued.
	deliver := func(message incomingMessage) (bool, error) {
		items, duplicate, err := prepare(message, stream.position)
		if err != nil || duplicate {
			return err == nil, err
		}
		if subaccountsChannel {
			c.access.noteUpdate(message.data)
		}
		if !send(items) {
			return false, stop()
		}
		return true, nil
	}
	result := subscribed.subscribed
	if result == nil {
		result = &subscribeResult{}
	}
	if !stream.started {
		stream.started = true
		stream.position = result.position
		stream.up = true
	} else {
		// Recovered only when the server returned every publication since
		// the position asked for, in the same epoch.
		recovered := result.recovered && recoverFrom != nil && result.position != nil &&
			result.position.epoch == recoverFrom.epoch
		if recovered {
			// A recovered set is delivered whole or not at all: decode every
			// publication first. One that does not decode ends the
			// subscription, as a live one does, with none of the set sent.
			next := *stream.position
			type decoded struct {
				data  []byte
				items []T
			}
			var prepared []decoded
			for _, publication := range result.publications {
				items, duplicate, err := prepare(publication, &next)
				if err != nil {
					return err
				}
				if !duplicate {
					prepared = append(prepared, decoded{data: publication.data, items: items})
				}
			}
			// The set and the resume marker must fit in the queue's free
			// space: a set that cannot is a gap, not an overflow that ends
			// the stream.
			items := 1
			for _, publication := range prepared {
				items += len(publication.items)
			}
			recovered = items <= sub.room()
			if recovered {
				for _, publication := range prepared {
					if subaccountsChannel {
						c.access.noteUpdate(publication.data)
					}
					if !send(publication.items) {
						return stop()
					}
				}
				// The server's position covers what it filtered out.
				next.offset = max(next.offset, result.position.offset)
				stream.position = &next
			} else {
				stream.position = result.position
			}
		} else {
			// A gap: continue from the server's position, if any.
			stream.position = result.position
		}
		if !sub.enqueue(Event[T]{Kind: EventResumed, Recovered: recovered}) {
			return stop()
		}
		stream.up = true
	}

	for {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		incoming := pending
		pending = nil
		if len(incoming) == 0 {
			// Use a long read deadline so Centrifugo ping/pong can complete: a
			// read past its deadline ends the connection.
			_ = conn.SetReadDeadline(time.Now().Add(30 * time.Second))
			messageType, raw, err := conn.ReadMessage()
			if err != nil {
				if ctx.Err() != nil {
					return ctx.Err()
				}
				if strings.Contains(strings.ToLower(err.Error()), "read limit") ||
					wsconn.IsCloseError(err, wsconn.CloseMessageTooBig) {
					return terminalRealtime(fmt.Sprintf(
						"realtime message exceeds %d bytes",
						MaxRealtimeMessageBytes,
					))
				}
				return &sdkerrors.RealtimeError{Msg: err.Error()}
			}
			if messageType != wsconn.BinaryMessage {
				return terminalRealtime("received JSON text frame on protobuf websocket")
			}
			incoming, err = decodeReplies(raw)
			if err != nil {
				return terminalRealtime("invalid realtime protobuf frame: " + err.Error())
			}
		}
		for _, message := range incoming {
			switch message.kind {
			case incomingPing:
				if err := write(pongCommand()); err != nil {
					return &sdkerrors.RealtimeError{Msg: err.Error()}
				}
			case incomingPublication:
				if ok, err := deliver(message); !ok {
					return err
				}
			case incomingUnsubscribe:
				if message.channel == "" || message.channel == channel {
					return &serverUnsubscribedError{code: message.code, reason: message.reason}
				}
			case incomingReply:
				if renewer != nil && renewer.handleReply(message) {
					continue
				}
				if message.err != nil {
					return centrifugoProtocolError(message.err)
				}
			}
		}
	}
}

func centrifugoConnect(ctx context.Context, conn *wsconn.Conn, token string, pending *[]incomingMessage) (incomingMessage, error) {
	if err := conn.WriteMessage(wsconn.BinaryMessage, connectCommand(1, token)); err != nil {
		return incomingMessage{}, &sdkerrors.RealtimeError{Msg: err.Error()}
	}
	return readCentrifugoReply(ctx, conn, 1, pending)
}

// centrifugoSubscribe subscribes to channel, recovering from recoverFrom when
// set; its reply carries the subscribe result.
func centrifugoSubscribe(ctx context.Context, conn *wsconn.Conn, channel, token string, recoverFrom *streamPosition, pending *[]incomingMessage) (incomingMessage, error) {
	if err := conn.WriteMessage(wsconn.BinaryMessage, subscribeCommand(2, channel, token, recoverFrom)); err != nil {
		return incomingMessage{}, &sdkerrors.RealtimeError{Msg: err.Error()}
	}
	return readCentrifugoReply(ctx, conn, 2, pending)
}

// readCentrifugoReply returns the reply to expectedID, holding back anything
// else that arrives first.
func readCentrifugoReply(ctx context.Context, conn *wsconn.Conn, expectedID uint32, pending *[]incomingMessage) (incomingMessage, error) {
	deadline, ok := ctx.Deadline()
	if !ok {
		deadline = time.Now().Add(10 * time.Second)
	}
	_ = conn.SetReadDeadline(deadline)
	for {
		messageType, raw, err := conn.ReadMessage()
		if err != nil {
			return incomingMessage{}, &sdkerrors.RealtimeError{Msg: err.Error()}
		}
		if messageType != wsconn.BinaryMessage {
			return incomingMessage{}, &sdkerrors.RealtimeError{Msg: "received JSON text reply on protobuf websocket"}
		}
		incoming, err := decodeReplies(raw)
		if err != nil {
			return incomingMessage{}, &sdkerrors.RealtimeError{Msg: err.Error()}
		}
		matched := false
		var reply incomingMessage
		for _, message := range incoming {
			switch {
			case message.kind == incomingPing:
				if err := conn.WriteMessage(wsconn.BinaryMessage, pongCommand()); err != nil {
					return incomingMessage{}, &sdkerrors.RealtimeError{Msg: err.Error()}
				}
			case message.kind == incomingReply && message.id == expectedID && message.err != nil:
				return incomingMessage{}, centrifugoReplyError(message.err)
			case message.kind == incomingReply && message.id == expectedID:
				matched, reply = true, message
			default:
				if len(*pending) >= 200 {
					return incomingMessage{}, &sdkerrors.QueueOverflowError{Msg: "realtime setup buffer full"}
				}
				*pending = append(*pending, message)
			}
		}
		if matched {
			return reply, nil
		}
	}
}

// centrifugoTokenExpired is Centrifugo error 109: the token expired. A client
// fetches a new one and subscribes again.
const centrifugoTokenExpired = 109

// refusedError is a connect or subscribe the server refused for good, as
// Centrifugo's clients treat one: an error neither temporary nor an expired
// token. Retrying cannot change it.
type refusedError struct{ err error }

func (e *refusedError) Error() string { return e.err.Error() }
func (e *refusedError) Unwrap() error { return e.err }

// centrifugoReplyError is the error of a connect or subscribe error reply.
func centrifugoReplyError(protocolErr *protocolError) error {
	err := centrifugoProtocolError(protocolErr)
	if !protocolErr.temporary && protocolErr.code != centrifugoTokenExpired {
		return &refusedError{err: err}
	}
	return err
}

// isRefusal reports whether err refuses a reconnect for good: the server
// refused the connect or subscribe, or the token API refused a token.
func isRefusal(err error) bool {
	var refused *refusedError
	var authRefused *sdkerrors.AuthError
	return errors.As(err, &refused) || errors.As(err, &authRefused)
}

func centrifugoProtocolError(protocolErr *protocolError) error {
	temporary := ""
	if protocolErr.temporary {
		temporary = " (temporary)"
	}
	return &sdkerrors.RealtimeError{
		Msg: fmt.Sprintf("centrifugo error %d: %s%s", protocolErr.code, protocolErr.message, temporary),
	}
}

// SnapshotThenStream coordinates REST snapshot hydration with a live channel.
//
// Callbacks and shutdown. Every callback the stream calls (the config's
// FetchSnapshot, ReadPublication, ApplySnapshot, ApplyLivePublications,
// OnReconnect, OnSnapshotRefresh and OnError) runs inside runCallback, which
// records the calling goroutine as running a callback of this stream
// (internal/callbackmark); the managed orderbook and market-overview
// subscriptions mark the callbacks they call for it the same way. Close
// called from such a goroutine only signals shutdown and returns. Every other
// Close waits for the worker.
//
// Lock order: refreshSem, then mu, then the client's mu and its subsMu (Start
// registers the stream with its client under mu), then the callbackmark lock.
//   - mu and the callbackmark lock are never held across a callback, a wait
//     on a channel or another lock acquisition, apart from this order.
//   - refreshSem is held for a whole refresh, its callbacks included. A refresh
//     acquires it in a select that also returns when the stream is stopped
//     (stopped closes) or its context ends, so no wait on it outlives Stop.
//   - Waits: Close waits on done, and run waits on refreshDone (the reconnect
//     refresh it started). Neither is ever made while holding refreshSem or mu,
//     or from inside a callback: a Close from a callback never waits. Once the
//     stream is stopped, a refresh that waits for refreshSem gives up, so a
//     chain of waits that reaches refreshSem ends when the stream stops.
type SnapshotThenStream[TSnapshot any, TPublication any] struct {
	client                *Client
	channel               string
	decode                func([]byte) (TPublication, error)
	fetchSnapshot         func(context.Context) (TSnapshot, error)
	readPublication       func(TPublication) []TPublication
	applySnapshot         func(TSnapshot, []TPublication)
	applyLivePublications func([]TPublication)
	applyDrained          func([]TPublication)
	onReconnect           func()
	onSnapshotRefresh     func()
	onError               func(error)
	maxBuffered           int

	mu          sync.Mutex
	ready       bool
	disposed    bool
	generation  int
	pending     []TPublication
	lastErr     error
	failure     error // what failed the stream closed, if anything did
	cancel      context.CancelFunc
	done        chan struct{}
	connected   chan error
	connectOnce sync.Once
	refreshRun  bool
	refreshNext bool
	// refreshWorker counts the worker RequestSnapshotRefresh starts and the
	// initial refresh Start runs: run waits for them before done closes.
	// refreshCancel ends the worker's context when the stream is disposed;
	// the run's own cancel ends Start's.
	refreshWorker sync.WaitGroup
	refreshCancel context.CancelFunc
	// refreshSem serializes refreshes; see the lock order above.
	refreshSem chan struct{}
	// gapRefreshDone, while a gap's refresh runs, closes once it is done,
	// its retry included.
	gapRefreshDone chan struct{}
	// stopped closes when the stream is disposed: stopped or failed closed.
	stopped chan struct{}
	// after starts the wait before a refresh's retry: time.After when nil,
	// which tests replace.
	after func(time.Duration) <-chan time.Time
	// retryWait holds the failure a refresh is waiting to retry, while it
	// waits: a buffer overflow meanwhile wraps it. Guarded by mu.
	retryWait *refreshFailure
}

// refreshFailure is a failed refresh's error, held while it waits to retry.
type refreshFailure struct{ err error }

// SnapshotThenStreamConfig configures snapshot-then-stream behavior.
type SnapshotThenStreamConfig[TSnapshot any, TPublication any] struct {
	Client  *Client
	Channel string
	Decode  func([]byte) (TPublication, error)
	// FetchSnapshot fetches the snapshot. It must return once ctx ends: the
	// stream ends ctx when it stops or fails. Start waits for the first
	// fetch, and Close for a refresh fetch in flight.
	FetchSnapshot         func(context.Context) (TSnapshot, error)
	ReadPublication       func(TPublication) []TPublication
	ApplySnapshot         func(TSnapshot, []TPublication)
	ApplyLivePublications func([]TPublication)
	// ApplyDrainedPublications, when set, receives the publications that
	// arrive while ApplySnapshot runs: they are drained before the stream is
	// marked ready, as part of that snapshot's merge, and may predate it as
	// the buffered ones passed to ApplySnapshot may. The coordinator decides
	// under its lock which path a publication takes, so a publication handed
	// to ApplyLivePublications was dispatched live even if a refresh starts
	// before the callback runs. Nil sends them to ApplyLivePublications.
	ApplyDrainedPublications func([]TPublication)
	// OnReconnect is called each time the channel subscription resumes after
	// a lost connection, before the snapshot refresh a gap needs. A resume
	// that recovered every missed publication refreshes nothing.
	OnReconnect func()
	// OnSnapshotRefresh is called after a successful snapshot rebuild.
	OnSnapshotRefresh func()
	// OnError is called when snapshot or stream processing fails.
	OnError     func(error)
	MaxBuffered int
}

func snapshotCallbackError(name string, recovered any) error {
	return &sdkerrors.RealtimeError{Msg: fmt.Sprintf("%s callback panicked: %v", name, recovered)}
}

func callSnapshotFetch[TSnapshot any](
	ctx context.Context,
	callback func(context.Context) (TSnapshot, error),
) (value TSnapshot, err error) {
	defer func() {
		if recovered := recover(); recovered != nil {
			err = snapshotCallbackError("fetch_snapshot", recovered)
		}
	}()
	return callback(ctx)
}

func callSnapshotRead[TPublication any](
	callback func(TPublication) []TPublication,
	publication TPublication,
) (items []TPublication, err error) {
	defer func() {
		if recovered := recover(); recovered != nil {
			err = snapshotCallbackError("read_publication", recovered)
		}
	}()
	return callback(publication), nil
}

func callSnapshotApply[TSnapshot, TPublication any](
	callback func(TSnapshot, []TPublication),
	snapshot TSnapshot,
	publications []TPublication,
) (err error) {
	defer func() {
		if recovered := recover(); recovered != nil {
			err = snapshotCallbackError("apply_snapshot", recovered)
		}
	}()
	callback(snapshot, publications)
	return nil
}

func callSnapshotApplyLive[TPublication any](
	callback func([]TPublication),
	publications []TPublication,
) (err error) {
	defer func() {
		if recovered := recover(); recovered != nil {
			err = snapshotCallbackError("apply_live_publications", recovered)
		}
	}()
	callback(publications)
	return nil
}

func callSnapshotNotification(callback func()) {
	if callback == nil {
		return
	}
	defer func() { _ = recover() }()
	callback()
}

// NewSnapshotThenStream creates a snapshot-then-stream coordinator.
func NewSnapshotThenStream[TSnapshot any, TPublication any](cfg SnapshotThenStreamConfig[TSnapshot, TPublication]) *SnapshotThenStream[TSnapshot, TPublication] {
	maxBuffered := cfg.MaxBuffered
	if maxBuffered <= 0 {
		maxBuffered = 200
	}
	return &SnapshotThenStream[TSnapshot, TPublication]{
		client:                cfg.Client,
		channel:               cfg.Channel,
		decode:                cfg.Decode,
		fetchSnapshot:         cfg.FetchSnapshot,
		readPublication:       cfg.ReadPublication,
		applySnapshot:         cfg.ApplySnapshot,
		applyLivePublications: cfg.ApplyLivePublications,
		applyDrained:          cfg.ApplyDrainedPublications,
		onReconnect:           cfg.OnReconnect,
		onSnapshotRefresh:     cfg.OnSnapshotRefresh,
		onError:               cfg.OnError,
		maxBuffered:           maxBuffered,
		done:                  make(chan struct{}),
		connected:             make(chan error, 1),
		refreshSem:            make(chan struct{}, 1),
		stopped:               make(chan struct{}),
	}
}

// Start begins websocket streaming and performs the initial snapshot refresh.
func (s *SnapshotThenStream[TSnapshot, TPublication]) Start(ctx context.Context) error {
	s.mu.Lock()
	if s.cancel != nil {
		s.mu.Unlock()
		return nil
	}
	untrack, err := s.track()
	if err != nil {
		// The client closed before this start: the stream stops without
		// running, as one the close stopped would, and a later Start or
		// Close finds it stopped.
		s.disposeLocked()
		s.cancel = func() {}
		close(s.done)
		s.mu.Unlock()
		return err
	}
	runCtx, cancel := context.WithCancel(ctx)
	s.cancel = cancel
	s.mu.Unlock()

	go s.run(runCtx, untrack)
	select {
	case err := <-s.connected:
		if err != nil {
			return s.failStart(ctx, err)
		}
	case <-s.stopped:
		// Stopped, by Client.Close say, before the worker connected.
		return s.failStart(ctx, nil)
	case <-ctx.Done():
		s.Close()
		return ctx.Err()
	}
	// The run's context: the caller's cancellation and the stream's own stop
	// both end the initial fetch. The run waits for this refresh, as for a
	// requested one, so done never closes while one of its callbacks runs;
	// it is let go before failStart, whose Close waits for done.
	s.mu.Lock()
	counted := !s.disposed
	if counted {
		s.refreshWorker.Add(1)
	}
	s.mu.Unlock()
	err = s.refreshUntilApplied(runCtx, ctx)
	if counted {
		s.refreshWorker.Done()
	}
	if err == nil && !s.isStopped() {
		return nil
	}
	return s.failStart(ctx, err)
}

// refreshUntilApplied refreshes the snapshot until one is applied: when a
// newer refresh, such as a gap's, supersedes this one, it waits for the
// refreshes in flight and returns once the stream is ready with a newer
// snapshot, or refreshes again. It fetches under ctx; when the stream stops,
// it returns stopResult(callerCtx), the caller's own context deciding
// precedence (Start fetches under its run's context, which the stop itself
// cancels); otherwise the failed refresh's error.
func (s *SnapshotThenStream[TSnapshot, TPublication]) refreshUntilApplied(ctx, callerCtx context.Context) error {
	for {
		applied, err := s.refresh(ctx, nil)
		if err != nil || applied {
			return err
		}
		if s.isStopped() {
			return s.stopResult(callerCtx)
		}
		if err := s.awaitRefreshes(ctx); err != nil && !s.isStopped() {
			return err
		}
		if s.isStopped() {
			return s.stopResult(callerCtx)
		}
		if s.IsReady() {
			return nil
		}
	}
}

// stopResult is what a refresh the stream's stop overtook returns: the
// caller's cancellation first, then ErrClientClosed when the client closed,
// then the failure that stopped the stream closed; nil when a Close of the
// stream stopped it.
func (s *SnapshotThenStream[TSnapshot, TPublication]) stopResult(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if s.clientClosed() {
		return ErrClientClosed
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.failure
}

// awaitRefreshes waits until no refresh is running, a gap's with its retry
// included, the stream stops or ctx ends.
func (s *SnapshotThenStream[TSnapshot, TPublication]) awaitRefreshes(ctx context.Context) error {
	s.mu.Lock()
	gapDone := s.gapRefreshDone
	s.mu.Unlock()
	if gapDone != nil {
		select {
		case <-gapDone:
		case <-s.stopped:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	select {
	case s.refreshSem <- struct{}{}:
		<-s.refreshSem
		return nil
	case <-s.stopped:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// failStart stops a stream whose Start failed and says why: the caller's
// cancellation, ErrClientClosed when the client closed, what failed the
// stream closed, or err.
func (s *SnapshotThenStream[TSnapshot, TPublication]) failStart(ctx context.Context, err error) error {
	clientClosed := s.clientClosed()
	s.Close()
	s.mu.Lock()
	failure := s.failure
	s.mu.Unlock()
	switch {
	case ctx.Err() != nil:
		return ctx.Err()
	case clientClosed:
		return ErrClientClosed
	case failure != nil:
		// The failure ended the fetch, which may report only that.
		return failure
	case err != nil:
		return err
	default:
		return &sdkerrors.RealtimeError{Msg: "snapshot-then-stream closed during start"}
	}
}

func (s *SnapshotThenStream[TSnapshot, TPublication]) isStopped() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.disposed
}

func (s *SnapshotThenStream[TSnapshot, TPublication]) clientClosed() bool {
	c := s.client
	if c == nil {
		return false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.closed
}

func (s *SnapshotThenStream[TSnapshot, TPublication]) signalInitialConnection(err error) {
	s.connectOnce.Do(func() {
		s.connected <- err
	})
}

// track registers the stream with its client, so Client.Close stops it as
// Close does: disposed first, so nothing its cancellation interrupts is
// reported, then cancelled, during a reconnect's handshake or refresh too. A
// closed client starts none. The returned untrack runs when the worker exits.
func (s *SnapshotThenStream[TSnapshot, TPublication]) track() (untrack func(), err error) {
	c := s.client
	if c == nil {
		return func() {}, nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return nil, ErrClientClosed
	}
	return c.trackSubscriptionLocked(s.Close), nil
}

// testHookSnapshotRunStarting, when set by a test, runs when a
// SnapshotThenStream's worker starts, before its loop.
var testHookSnapshotRunStarting func()

func (s *SnapshotThenStream[TSnapshot, TPublication]) run(ctx context.Context, untrack func()) {
	defer close(s.done)
	// Before done closes: a stopped stream leaves its client.
	defer untrack()
	defer s.endRefreshes()
	if testHookSnapshotRunStarting != nil {
		testHookSnapshotRunStarting()
	}
	// The decoder runs on the raw subscription's goroutine, which this worker
	// waits for: run it as a callback of this stream too, so a Close from it,
	// Client.Close's included, returns rather than waiting on itself.
	decode := func(b []byte) (publication TPublication, err error) {
		s.runCallback(func() { publication, err = s.decode(b) })
		return publication, err
	}
	first := true
	var backoff reconnectBackoff
	for {
		if ctx.Err() != nil {
			return
		}
		s.mu.Lock()
		disposed := s.disposed
		s.mu.Unlock()
		if disposed {
			return
		}

		sub, err := SubscribeProto(ctx, s.client, s.channel, decode)
		if err != nil {
			if ctx.Err() != nil {
				s.signalInitialConnection(ctx.Err())
				return
			}
			if errors.Is(err, ErrClientClosed) {
				// The client closed: nothing can reconnect, and its own
				// close is not an error to report. Stopping ends the
				// subscription's readers.
				s.signalInitialConnection(err)
				return
			}
			s.setErr(err)
			if first {
				s.signalInitialConnection(err)
				return
			}
			select {
			case <-ctx.Done():
				return
			case <-time.After(backoff.next()):
				continue
			}
		}
		backoff.reset()
		if first {
			s.signalInitialConnection(nil)
		} else {
			// A new subscription after one that ended starts with a gap.
			s.notifyReconnect()
			if !s.refreshWhileDraining(ctx, sub) {
				return
			}
		}
		first = false

		// The subscription reconnects by itself: a resume that recovered
		// every missed publication continues as is, and only a gap
		// refreshes the snapshot.
		stopped := func() bool {
			defer sub.Close()
			for {
				select {
				case <-ctx.Done():
					return false
				case <-sub.Done():
					return false
				case event, ok := <-sub.Messages():
					if !ok {
						return false
					}
					switch event.Kind {
					case EventPublication:
						s.handlePublication(event.Publication)
					case EventDisconnected:
						s.noteErr(event.Err)
					case EventResumed:
						s.notifyReconnect()
						if event.Recovered {
							s.clearErrIfReady()
						} else if !s.refreshWhileDraining(ctx, sub) {
							return true
						}
					}
				}
			}
		}()
		if stopped {
			return
		}
		if err := sub.Err(); err != nil {
			if endsStream(err) {
				s.failClosed(err)
				return
			}
			s.setErr(err)
		}

		if ctx.Err() != nil {
			return
		}
		s.mu.Lock()
		disposed = s.disposed
		s.mu.Unlock()
		if disposed {
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(backoff.next()):
		}
	}
}

// endsStream reports whether err, which ended the stream's subscription, ends
// the stream: a failure, the server ending the channel, a token request
// redirected (which the SDK refuses), or a refusal by Centrifugo or the token
// API. Retrying cannot change any of them. These are every error a
// subscription ends with once it was up, so the stream never subscribes
// again after one.
func endsStream(err error) bool {
	var terminal *terminalRealtimeError
	var overflow *sdkerrors.QueueOverflowError
	var ended *sdkerrors.SubscriptionEndedError
	var redirected *sdkerrors.RedirectRefusedError
	return errors.As(err, &terminal) || errors.As(err, &overflow) || errors.As(err, &ended) ||
		errors.As(err, &redirected) || isRefusal(err)
}

// notifyReconnect calls OnReconnect, if set.
func (s *SnapshotThenStream[TSnapshot, TPublication]) notifyReconnect() {
	if s.onReconnect != nil {
		s.runCallback(func() { callSnapshotNotification(s.onReconnect) })
	}
}

// refreshWhileDraining refreshes the snapshot while it keeps applying sub's
// events, so publications that arrive meanwhile are buffered and merged
// rather than applied as live duplicates after it. A gap reported during the
// refresh discards the snapshot in flight, which predates it, and refreshes
// again; so does the gap that starts it, for a refresh Start or
// RequestSnapshotRefresh began. run owns this refresh: it waits for it on every
// path, so done never closes while one of its callbacks may still run. The
// wait ends promptly once the stream stops (see the lock order). False when
// the stream must stop: it stopped, or the refresh failed (fail-closed).
func (s *SnapshotThenStream[TSnapshot, TPublication]) refreshWhileDraining(ctx context.Context, sub *Subscription[Event[TPublication]]) bool {
	for {
		// Every refresh in flight predates the gap, whoever began it, Start
		// or RequestSnapshotRefresh included: its snapshot is discarded.
		s.supersedeRefreshes()
		// refreshErr is written before refreshDone closes and read only after
		// it has closed.
		var refreshErr error
		refreshDone := make(chan struct{})
		s.mu.Lock()
		s.gapRefreshDone = refreshDone
		s.mu.Unlock()
		go func() {
			defer close(refreshDone)
			refreshErr = s.refreshSnapshotWithRetry(ctx)
		}()
		again := false
	drain:
		for {
			select {
			case <-ctx.Done():
				sub.Close()
				// The stream stopped, so wait for the refresh and drop its
				// result. RefreshSnapshot has already recorded any failed
				// fetch or apply itself, and any other error it returns is
				// this cancellation.
				<-refreshDone
				return false
			case <-refreshDone:
				break drain
			case <-sub.Done():
				s.failIfEnded(sub)
				<-refreshDone
				break drain
			case event, ok := <-sub.Messages():
				if !ok {
					s.failIfEnded(sub)
					<-refreshDone
					break drain
				}
				switch event.Kind {
				case EventPublication:
					s.handlePublication(event.Publication)
				case EventDisconnected:
					s.noteErr(event.Err)
				case EventResumed:
					s.notifyReconnect()
					if !event.Recovered {
						// A further gap: the snapshot in flight predates it.
						// Discard it, and refresh again.
						s.supersedeRefreshes()
						again = true
					}
				}
			}
		}
		if refreshErr != nil {
			s.setErr(refreshErr)
			sub.Close()
			return false
		}
		if !again {
			return true
		}
	}
}

// supersedeRefreshes discards the snapshot of every refresh in flight: it
// returns without applying it. Publications are buffered from now on.
func (s *SnapshotThenStream[TSnapshot, TPublication]) supersedeRefreshes() {
	s.mu.Lock()
	s.generation++
	s.ready = false
	s.mu.Unlock()
}

// failIfEnded fails the stream closed when sub ended with an error that ends
// the stream, which also ends a refresh fetch in flight rather than waiting
// for it.
func (s *SnapshotThenStream[TSnapshot, TPublication]) failIfEnded(sub *Subscription[Event[TPublication]]) {
	if err := sub.Err(); err != nil && endsStream(err) {
		s.failClosed(err)
	}
}

func (s *SnapshotThenStream[TSnapshot, TPublication]) handlePublication(msg TPublication) {
	s.mu.Lock()
	if s.disposed {
		s.mu.Unlock()
		return
	}
	s.mu.Unlock()

	var items []TPublication
	var err error
	s.runCallback(func() { items, err = callSnapshotRead(s.readPublication, msg) })
	if err != nil {
		s.failClosed(err)
		return
	}
	if len(items) == 0 {
		return
	}

	s.mu.Lock()
	if s.disposed {
		s.mu.Unlock()
		return
	}
	if !s.ready {
		if len(s.pending)+len(items) > s.maxBuffered {
			err := &sdkerrors.QueueOverflowError{Msg: "snapshot recovery buffer full; recreate the subscription"}
			if s.retryWait != nil {
				// A refresh waits to retry: keep why, and the delay it asked for.
				err.Err = s.retryWait.err
			}
			callback := s.onError
			cancel := s.cancel
			s.pending = nil
			s.ready = false
			s.disposeLocked()
			s.generation++
			s.lastErr = err
			s.failure = err
			s.mu.Unlock()
			s.runCallback(func() { callErrorCallback(callback, err) })
			if cancel != nil {
				cancel()
			}
			return
		}
		s.pending = append(s.pending, items...)
		s.mu.Unlock()
		return
	}
	s.mu.Unlock()
	if err := s.applyLive(items); err != nil {
		s.failClosed(err)
	}
}

// applyLive applies live publications as a callback.
func (s *SnapshotThenStream[TSnapshot, TPublication]) applyLive(items []TPublication) (err error) {
	s.runCallback(func() { err = callSnapshotApplyLive(s.applyLivePublications, items) })
	return err
}

// RefreshSnapshot fetches a REST snapshot and merges buffered publications.
// On failure the stream is marked not-ready and Err() is set. Success clears Err().
//
// A gap the stream reports meanwhile discards this refresh's snapshot, which
// predates it: RefreshSnapshot then waits for the gap's refresh and returns
// nil once the stream is ready with that newer snapshot.
//
// The wait lasts while gaps keep coming: bound it with ctx, a deadline say.
// A ctx that ends during its own fetch leaves the stream not ready, with
// Err() set, until the next refresh, as a failed fetch does.
//
// Refreshes run one at a time. A refresh whose own fetch fails returns that
// error. One the stream's stop overtakes, during its own fetch or while it
// waits, returns, in this order: ctx's error when ctx ended, ErrClientClosed
// when the client closed, the failure that stopped the stream, and nil
// after a Close of the stream.
//
// It runs on the caller's goroutine, and so do the callbacks it calls
// (FetchSnapshot, ApplySnapshot, OnSnapshotRefresh, OnError), all before it
// returns: Close does not wait for a RefreshSnapshot you call yourself.
func (s *SnapshotThenStream[TSnapshot, TPublication]) RefreshSnapshot(ctx context.Context) error {
	return s.refreshUntilApplied(ctx, ctx)
}

// refresh is RefreshSnapshot, telling whether it applied its snapshot: a
// refresh that stopped, or that a newer one superseded, such as a gap's,
// applies none and returns no error.
//
// A failed fetch that final reports as the refresh's last attempt (nil:
// none is) fails the stream closed while the refresh still holds the refresh
// lock, so no queued refresh applies a snapshot in between; one refused
// because a client closed stops the stream instead.
func (s *SnapshotThenStream[TSnapshot, TPublication]) refresh(ctx context.Context, final func(err error) bool) (bool, error) {
	select {
	case s.refreshSem <- struct{}{}:
	case <-s.stopped:
		return false, nil
	case <-ctx.Done():
		return false, ctx.Err()
	}
	defer func() { <-s.refreshSem }()
	s.mu.Lock()
	if s.disposed {
		s.mu.Unlock()
		return false, nil
	}
	generation := s.generation + 1
	s.generation = generation
	s.ready = false
	// Retain publications buffered during a failed attempt so a successful
	// retry merges them exactly once.
	s.mu.Unlock()

	var snapshot TSnapshot
	var err error
	s.runCallback(func() { snapshot, err = callSnapshotFetch(ctx, s.fetchSnapshot) })
	if err != nil {
		switch {
		case final == nil || !final(err):
			s.setErr(err)
		case errors.Is(err, sdkerrors.ErrClientClosed) || errors.Is(err, ErrClientClosed):
			s.Stop()
		default:
			s.failClosed(err)
		}
		return false, err
	}

	s.mu.Lock()
	if s.disposed || generation != s.generation {
		s.mu.Unlock()
		return false, nil
	}
	buffered := s.pending
	s.pending = nil
	s.mu.Unlock()
	s.runCallback(func() { err = callSnapshotApply(s.applySnapshot, snapshot, buffered) })
	if err != nil {
		s.failClosed(err)
		return false, err
	}

	// Drain publications that arrived after pending was taken but before the
	// snapshot callback completed. Marking ready is atomic with observing an
	// empty pending queue, so no publication can be stranded pre-ready.
	for {
		s.mu.Lock()
		if s.disposed || generation != s.generation {
			s.mu.Unlock()
			return false, nil
		}
		buffered = s.pending
		s.pending = nil
		if len(buffered) == 0 {
			s.ready = true
			s.lastErr = nil
			onRefresh := s.onSnapshotRefresh
			s.mu.Unlock()
			s.runCallback(func() { callSnapshotNotification(onRefresh) })
			return true, nil
		}
		s.mu.Unlock()
		if err := s.applyDrainedPublications(buffered); err != nil {
			s.failClosed(err)
			return false, err
		}
	}
}

// applyDrainedPublications applies publications drained after the snapshot
// callback, before the stream is ready: to ApplyDrainedPublications when set,
// else to ApplyLivePublications.
func (s *SnapshotThenStream[TSnapshot, TPublication]) applyDrainedPublications(items []TPublication) (err error) {
	if s.applyDrained == nil {
		return s.applyLive(items)
	}
	s.runCallback(func() { err = callSnapshotApplyLive(s.applyDrained, items) })
	return err
}

// RequestSnapshotRefresh coalesces sequence-gap refresh requests into one
// bounded single-flight worker. A refresh whose fetch fails is tried once
// more, after 200 ms or the longer delay the failure asked for with
// Retry-After (errors.RetryAfter); a failed retry fails the stream closed.
// A failure asking for more than 30 s fails it closed at once, with that
// failure, so Err and OnError carry the delay. A recovery buffer that fills
// while a refresh waits to retry fails the stream closed with a
// *errors.QueueOverflowError wrapping the failure it waits on, so
// errors.RetryAfter and errors.As still reach it.
func (s *SnapshotThenStream[TSnapshot, TPublication]) RequestSnapshotRefresh(ctx context.Context) {
	s.mu.Lock()
	if s.disposed {
		s.mu.Unlock()
		return
	}
	s.refreshNext = true
	if s.refreshRun {
		s.mu.Unlock()
		return
	}
	s.refreshRun = true
	// The stream's stop ends the worker's fetches as it does the run's, so
	// run can wait for the worker.
	ctx, cancel := context.WithCancel(ctx)
	s.refreshCancel = cancel
	s.refreshWorker.Add(1)
	s.mu.Unlock()

	go func() {
		defer s.refreshWorker.Done()
		defer cancel()
		for {
			s.mu.Lock()
			if s.disposed || !s.refreshNext {
				s.refreshRun = false
				s.mu.Unlock()
				return
			}
			s.refreshNext = false
			s.mu.Unlock()
			if err := s.refreshSnapshotWithRetry(ctx); err != nil {
				s.failClosed(err)
				return
			}
		}
	}()
}

const (
	// refreshRetryBackoff is the least a failed refresh waits before its retry.
	refreshRetryBackoff = 200 * time.Millisecond
	// refreshRetryMaxWait is the longest a failed refresh waits, for the
	// Retry-After its failure asked for, before its retry.
	refreshRetryMaxWait = 30 * time.Second
)

// refreshRetryWait is how long a refresh that failed with err waits before
// its retry: refreshRetryBackoff, or longer when the answer behind err asked
// for more with Retry-After (errors.RetryAfter). Past refreshRetryMaxWait
// the refresh does not wait: it fails the stream closed with err.
func refreshRetryWait(err error) time.Duration {
	return retrywait.Delay(err, refreshRetryBackoff)
}

// refreshSnapshotWithRetry refreshes the snapshot, and when its fetch fails,
// once more after refreshRetryWait; a second failure fails the stream
// closed. A failure asking for longer than refreshRetryMaxWait fails it
// closed at once, with that failure, which carries the delay.
func (s *SnapshotThenStream[TSnapshot, TPublication]) refreshSnapshotWithRetry(ctx context.Context) error {
	tooLong := func(err error) bool { return refreshRetryWait(err) > refreshRetryMaxWait }
	_, err := s.refresh(ctx, tooLong)
	if err == nil {
		return nil
	}
	if tooLong(err) {
		return err
	}
	after := s.after
	if after == nil {
		after = time.After
	}
	endWait := s.waitToRetry(err)
	select {
	case <-ctx.Done():
		endWait()
		return ctx.Err()
	case <-s.stopped:
		endWait()
		// A stopped stream refreshes no more, as the retry would find.
		return nil
	case <-after(refreshRetryWait(err)):
		endWait()
	}
	_, err = s.refresh(ctx, func(error) bool { return true })
	return err
}

// waitToRetry holds err, a failed refresh's error, as the failure a buffer
// overflow wraps until the returned endWait, called when the wait before
// its retry ends.
func (s *SnapshotThenStream[TSnapshot, TPublication]) waitToRetry(err error) (endWait func()) {
	waiting := &refreshFailure{err: err}
	s.mu.Lock()
	s.retryWait = waiting
	s.mu.Unlock()
	return func() {
		s.mu.Lock()
		if s.retryWait == waiting {
			s.retryWait = nil
		}
		s.mu.Unlock()
	}
}

func (s *SnapshotThenStream[TSnapshot, TPublication]) setErr(err error) {
	if errors.Is(err, sdkerrors.ErrClientClosed) {
		// A call refused because the client is closing, before its close
		// reached this stream: that is the close itself, not a failure.
		return
	}
	s.mu.Lock()
	if s.disposed {
		// Stopped or failed closed: what fails now is the shutdown itself,
		// and no callback may start after Close returns.
		s.mu.Unlock()
		return
	}
	s.lastErr = err
	s.ready = false
	callback := s.onError
	s.mu.Unlock()
	s.runCallback(func() { callErrorCallback(callback, err) })
}

// noteErr records and reports an error of a stream that continues: its
// readiness stays as it is, as a dropped connection that will resume.
func (s *SnapshotThenStream[TSnapshot, TPublication]) noteErr(err error) {
	if err == nil || errors.Is(err, sdkerrors.ErrClientClosed) {
		return
	}
	s.mu.Lock()
	if s.disposed {
		s.mu.Unlock()
		return
	}
	s.lastErr = err
	callback := s.onError
	s.mu.Unlock()
	s.runCallback(func() { callErrorCallback(callback, err) })
}

// clearErrIfReady clears Err once a resume recovered every missed
// publication, unless the stream is waiting on a snapshot refresh.
func (s *SnapshotThenStream[TSnapshot, TPublication]) clearErrIfReady() {
	s.mu.Lock()
	if !s.disposed && s.ready {
		s.lastErr = nil
	}
	s.mu.Unlock()
}

func (s *SnapshotThenStream[TSnapshot, TPublication]) failClosed(err error) {
	s.mu.Lock()
	if s.disposed {
		s.mu.Unlock()
		return
	}
	s.lastErr = err
	s.failure = err
	s.ready = false
	s.disposeLocked()
	s.generation++
	s.pending = nil
	callback := s.onError
	cancel := s.cancel
	s.mu.Unlock()
	s.runCallback(func() { callErrorCallback(callback, err) })
	if cancel != nil {
		cancel()
	}
}

// Err returns the last snapshot/stream error, if any.
func (s *SnapshotThenStream[TSnapshot, TPublication]) Err() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.lastErr
}

// SetOnError installs a callback for transport, decode, snapshot, and terminal
// buffering errors. Callback panics are isolated from the stream worker.
func (s *SnapshotThenStream[TSnapshot, TPublication]) SetOnError(callback func(error)) {
	s.mu.Lock()
	s.onError = callback
	err := s.lastErr
	s.mu.Unlock()
	s.runCallback(func() { callErrorCallback(callback, err) })
}

// Stop requests shutdown without waiting for the worker. It is safe to call
// from any callback.
func (s *SnapshotThenStream[TSnapshot, TPublication]) Stop() {
	s.mu.Lock()
	s.disposeLocked()
	s.generation++
	s.pending = nil
	cancel := s.cancel
	s.mu.Unlock()
	if cancel != nil {
		cancel()
	}
}

// disposeLocked marks the stream disposed and releases every refresh waiting
// for refreshSem. s.mu must be held.
func (s *SnapshotThenStream[TSnapshot, TPublication]) disposeLocked() {
	if !s.disposed {
		s.disposed = true
		close(s.stopped)
		if s.refreshCancel != nil {
			s.refreshCancel()
		}
	}
}

// endRefreshes disposes of the stream, whose run is ending, ends the run's
// context, which Start's initial refresh fetches under, and waits for that
// refresh and the worker RequestSnapshotRefresh started, so done never closes
// while one of their callbacks may still run. Once disposed, neither starts.
func (s *SnapshotThenStream[TSnapshot, TPublication]) endRefreshes() {
	s.mu.Lock()
	s.disposeLocked()
	cancel := s.cancel
	s.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	s.refreshWorker.Wait()
}

// Close stops the stream and waits for its worker to exit.
//
// Called from a callback of this stream, it only signals shutdown and
// returns: the callback may be running on the worker, on a refresh the worker
// waits for, or while holding the refresh lock another refresh waits for, so
// waiting could never end. The worker exits once the callback returns. Every
// other Close waits for the worker, which waits for Start's initial refresh
// and for a refresh RequestSnapshotRefresh started; on a stream never
// started, Close waits for the latter itself.
func (s *SnapshotThenStream[TSnapshot, TPublication]) Close() {
	s.Stop()
	s.mu.Lock()
	started := s.cancel != nil
	s.mu.Unlock()
	if s.inCallback() {
		return
	}
	if !started {
		s.refreshWorker.Wait()
		return
	}
	<-s.done
}

// runCallback runs fn on the calling goroutine as a callback of this stream:
// a Close called from inside fn signals shutdown and returns without waiting.
func (s *SnapshotThenStream[TSnapshot, TPublication]) runCallback(fn func()) {
	callbackmark.Run(s, fn)
}

// inCallback reports whether the calling goroutine is running a callback of
// this stream.
func (s *SnapshotThenStream[TSnapshot, TPublication]) inCallback() bool {
	return callbackmark.Active(s)
}

// Done closes when the stream worker has permanently stopped.
func (s *SnapshotThenStream[TSnapshot, TPublication]) Done() <-chan struct{} { return s.done }

// IsReady reports whether the initial snapshot has been applied.
func (s *SnapshotThenStream[TSnapshot, TPublication]) IsReady() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.ready
}

// IsDisposed reports whether the coordinator has stopped permanently.
func (s *SnapshotThenStream[TSnapshot, TPublication]) IsDisposed() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.disposed
}
