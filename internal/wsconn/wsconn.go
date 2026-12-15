// Package wsconn is the SDK's WebSocket connection: github.com/coder/websocket
// behind the small surface the streams and their tests use, with read and
// write deadlines, close frames bounded by a deadline, and the errors the
// streams read (CloseError, ErrReadLimit, ErrBadHandshake, a timeout).
//
// A Conn owns its TCP connection, unless a caller's RoundTripper other than
// an *http.Transport dialed it: Close ends it at once, whatever the
// connection is doing, and WriteClose waits for no answer from the peer.
package wsconn

import (
	"bufio"
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Fabric-Labs/polyester-sdk-go/useragent"
	"github.com/coder/websocket"
)

// Message types, as RFC 6455 numbers them.
const (
	TextMessage   = int(websocket.MessageText)
	BinaryMessage = int(websocket.MessageBinary)
)

// Close codes (RFC 6455 section 7.4.1) the SDK and its tests use.
const (
	CloseNormalClosure   = 1000
	CloseGoingAway       = 1001
	CloseAbnormalClosure = 1006
	CloseMessageTooBig   = 1009
	CloseTryAgainLater   = 1013
)

var (
	// ErrReadLimit is a read of a message longer than SetReadLimit allows.
	// The connection is closed with CloseMessageTooBig.
	ErrReadLimit = errors.New("websocket: read limit exceeded")
	// ErrBadHandshake is a dial the server answered with no upgrade; Dial
	// returns its response.
	ErrBadHandshake = errors.New("websocket: bad handshake")
)

// CloseError is a connection the peer closed with Code and Text, or, with
// CloseAbnormalClosure, one that ended without a close frame.
type CloseError struct {
	Code int
	Text string
}

// closeNames are the names CloseError's message gives the codes RFC 6455
// defines.
var closeNames = map[int]string{
	1000: "normal",
	1001: "going away",
	1002: "protocol error",
	1003: "unsupported data",
	1005: "no status",
	1006: "abnormal closure",
	1007: "invalid payload data",
	1008: "policy violation",
	1009: "message too big",
	1010: "mandatory extension missing",
	1011: "internal server error",
	1015: "TLS handshake error",
}

func (e *CloseError) Error() string {
	s := "websocket: close " + strconv.Itoa(e.Code)
	if name, ok := closeNames[e.Code]; ok {
		s += " (" + name + ")"
	}
	if e.Text != "" {
		s += ": " + e.Text
	}
	return s
}

// IsCloseError reports whether err is a *CloseError with one of codes.
func IsCloseError(err error, codes ...int) bool {
	var closeErr *CloseError
	if !errors.As(err, &closeErr) {
		return false
	}
	for _, code := range codes {
		if closeErr.Code == code {
			return true
		}
	}
	return false
}

// timeoutError is a read or write past its deadline. It is a net.Error whose
// Timeout is true.
type timeoutError struct{ op string }

func (e timeoutError) Error() string   { return "websocket: " + e.op + ": i/o timeout" }
func (e timeoutError) Timeout() bool   { return true }
func (e timeoutError) Temporary() bool { return true }

// Conn is one WebSocket connection. Reads come from one goroutine at a
// time; writes may come from several.
type Conn struct {
	ws *websocket.Conn
	// raw is the connection's TCP (or proxy tunnel) connection, nil when a
	// caller's RoundTripper, not an *http.Transport, dialed it.
	raw *ownedConn
	// closing is set once a close frame is on its way (closeWithin).
	closing atomic.Bool
	// writeLock is held by each WriteMessage and by a close, which so knows
	// that the first write on raw once it starts is its own frame.
	writeLock chan struct{}

	mu            sync.Mutex
	readDeadline  time.Time
	writeDeadline time.Time
	timeoutClose  *timeoutClose
}

// timeoutClose is the close frame a read past its deadline sends, and how
// long the frame may take before the connection is cut.
type timeoutClose struct {
	code  int
	text  string
	grace time.Duration
}

// Subprotocol is the subprotocol the server chose, "" for none.
func (c *Conn) Subprotocol() string { return c.ws.Subprotocol() }

// SetReadLimit refuses a message longer than limit bytes: the read returns
// ErrReadLimit and the connection is closed with CloseMessageTooBig.
func (c *Conn) SetReadLimit(limit int64) { c.ws.SetReadLimit(limit) }

// SetReadDeadline bounds the reads that start from here on; the zero time
// removes the bound. A read past it returns a timeout (a net.Error whose
// Timeout is true) and closes the connection, as SetReadTimeoutClose says.
func (c *Conn) SetReadDeadline(t time.Time) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.readDeadline = t
	return nil
}

// SetWriteDeadline bounds the writes that start from here on; the zero time
// removes the bound. A write past it returns a timeout and closes the
// connection.
func (c *Conn) SetWriteDeadline(t time.Time) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.writeDeadline = t
	return nil
}

// SetReadTimeoutClose makes a read past its deadline send a close frame with
// code and text before the connection is closed, as WriteClose does, within
// grace. Without it, the connection is closed at once.
func (c *Conn) SetReadTimeoutClose(code int, text string, grace time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.timeoutClose = &timeoutClose{code: code, text: text, grace: grace}
}

// ReadMessage reads the next text or binary message, answering the peer's
// pings and close frame on the way.
func (c *Conn) ReadMessage() (messageType int, data []byte, err error) {
	c.mu.Lock()
	deadline, onTimeout := c.readDeadline, c.timeoutClose
	c.mu.Unlock()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var timedOut chan struct{}
	if !deadline.IsZero() {
		timedOut = make(chan struct{})
		timer := time.AfterFunc(time.Until(deadline), func() {
			close(timedOut)
			if onTimeout == nil {
				cancel()
				return
			}
			go func() {
				_ = c.closeWithin(onTimeout.code, onTimeout.text, onTimeout.grace)
				cancel()
			}()
		})
		defer timer.Stop()
	}
	typ, data, err := c.ws.Read(ctx)
	if err != nil {
		if timedOut != nil {
			select {
			case <-timedOut:
				return 0, nil, timeoutError{op: "read"}
			default:
			}
		}
		return 0, nil, readError(err)
	}
	return int(typ), data, nil
}

// readError is the error a failed read returns: a *CloseError for a close
// frame or a connection that ended without one, ErrReadLimit for a message
// too long, else err.
func readError(err error) error {
	var closeErr websocket.CloseError
	switch {
	case errors.As(err, &closeErr):
		return &CloseError{Code: int(closeErr.Code), Text: closeErr.Reason}
	case errors.Is(err, websocket.ErrMessageTooBig):
		return ErrReadLimit
	case errors.Is(err, io.EOF), errors.Is(err, io.ErrUnexpectedEOF):
		return &CloseError{Code: CloseAbnormalClosure, Text: io.ErrUnexpectedEOF.Error()}
	}
	return err
}

// WriteMessage writes one text or binary message. It waits for a write or
// a close in progress, up to the write deadline.
func (c *Conn) WriteMessage(messageType int, data []byte) error {
	c.mu.Lock()
	deadline := c.writeDeadline
	c.mu.Unlock()
	if !c.lockWrites(deadline) {
		return timeoutError{op: "write"}
	}
	defer c.unlockWrites()
	ctx := context.Background()
	if !deadline.IsZero() {
		if !time.Now().Before(deadline) {
			return timeoutError{op: "write"}
		}
		var cancel context.CancelFunc
		ctx, cancel = context.WithDeadline(ctx, deadline)
		defer cancel()
	}
	err := c.ws.Write(ctx, websocket.MessageType(messageType), data)
	if err != nil && ctx.Err() != nil {
		return timeoutError{op: "write"}
	}
	return err
}

// WriteClose writes a close frame with code and text, then closes the
// connection, waiting for no answer: as soon as the frame is written, or by
// deadline if the write takes that long. A Conn whose connection a caller's
// RoundTripper dialed (not an *http.Transport) cannot tell when its frame is
// written: it closes once the peer answers, or at deadline.
//
// The close waits for a WriteMessage in progress (up to deadline), and later
// ones wait for it, then fail on the closed connection: the frame is the
// first write once the close starts, after the messages written before it.
// Only a pong the connection answers a ping with at that instant can be
// taken for it: the connection is then cut without its close frame, as a
// dropped one would be.
func (c *Conn) WriteClose(code int, text string, deadline time.Time) error {
	return c.closeWithin(code, text, time.Until(deadline))
}

func (c *Conn) closeWithin(code int, text string, grace time.Duration) error {
	timer := time.NewTimer(grace)
	defer timer.Stop()
	select {
	case c.writeLock <- struct{}{}:
		defer c.unlockWrites()
	case <-timer.C:
		c.cut()
		return timeoutError{op: "close"}
	}
	var written <-chan struct{}
	if c.raw != nil {
		written = c.raw.awaitWrite()
	}
	c.closing.Store(true)
	done := make(chan error, 1)
	finished := make(chan struct{})
	go func() {
		defer close(finished)
		done <- c.ws.Close(websocket.StatusCode(code), text)
	}()
	var err error
	select {
	case err = <-done:
		return err
	case <-written:
	case <-timer.C:
		err = timeoutError{op: "close"}
	}
	c.cut()
	if c.raw != nil {
		// With its connection closed, the close handshake ends at once.
		<-finished
	}
	return err
}

// lockWrites takes the write lock, waiting until deadline at the latest
// (the zero time: without limit); false when the deadline passed first.
func (c *Conn) lockWrites(deadline time.Time) bool {
	if deadline.IsZero() {
		c.writeLock <- struct{}{}
		return true
	}
	timer := time.NewTimer(time.Until(deadline))
	defer timer.Stop()
	select {
	case c.writeLock <- struct{}{}:
		return true
	case <-timer.C:
		return false
	}
}

func (c *Conn) unlockWrites() { <-c.writeLock }

// newConn is the Conn of ws, owning raw when it is not nil.
func newConn(ws *websocket.Conn, raw *ownedConn) *Conn {
	return &Conn{ws: ws, raw: raw, writeLock: make(chan struct{}, 1)}
}

// Close closes the connection at once, sending no close frame. Reads and
// writes in progress return.
func (c *Conn) Close() error {
	c.cut()
	return nil
}

// cut ends the connection without a close handshake. A Conn that owns its
// TCP connection closes that first, so a close handshake in progress ends
// at once too. One that does not leaves a close handshake in progress to
// end by itself (within its 5-second bounds), so cut never waits for it.
func (c *Conn) cut() {
	if c.raw != nil {
		_ = c.raw.Close()
	} else if c.closing.Load() {
		go func() { _ = c.ws.CloseNow() }()
		return
	}
	_ = c.ws.CloseNow()
}

// ownedConn is the TCP (or proxy tunnel) connection of a Conn: closing it
// ends the WebSocket at once, whatever it is doing, and its writes tell a
// close in progress when its frame has gone out.
type ownedConn struct {
	net.Conn
	mu      sync.Mutex
	written chan struct{}
}

func (o *ownedConn) Write(b []byte) (int, error) {
	n, err := o.Conn.Write(b)
	o.mu.Lock()
	if o.written != nil {
		close(o.written)
		o.written = nil
	}
	o.mu.Unlock()
	return n, err
}

// awaitWrite returns a channel closed when the next write is done.
func (o *ownedConn) awaitWrite() <-chan struct{} {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.written = make(chan struct{})
	return o.written
}

// DialOptions are a Dial's settings.
type DialOptions struct {
	// HTTPClient performs the handshake; its Transport supplies the proxy,
	// the TLS settings and the dialer. nil: a client of its own that uses
	// Proxy. Redirects are never followed: a redirect is a refused upgrade.
	// An *http.Transport (nil Transport: http.DefaultTransport, when that is
	// one) is cloned for each dial, so no connection, a refused upgrade's
	// included, goes back to its pool or comes from it. Any other
	// RoundTripper, a replaced http.DefaultTransport included, is used as it
	// is: its pooling is the caller's.
	HTTPClient *http.Client
	// Proxy chooses the proxy of the client Dial makes when HTTPClient is
	// nil; nil connects directly.
	Proxy func(*http.Request) (*url.URL, error)
	// Header is sent with the handshake, with the SDK's Polyester-SDK
	// header where it does not set one. Its User-Agent, or net/http's
	// default when it sets none, is sent as it is.
	Header http.Header
	// NoUpdateWarning leaves the handshake answer's Polyester-SDK-Latest
	// header unread (see useragent.NoteResponse).
	NoUpdateWarning bool
	// Subprotocols are offered to the server, in order.
	Subprotocols []string
	// HandshakeTimeout bounds the handshake; 0 leaves it to ctx.
	HandshakeTimeout time.Duration
}

// rawSlot keeps the connection the transport of one dial dialed. The
// transport may finish a dial after Dial has returned (its context ended
// first), so the slot is read and written under a lock; the transport closes
// such a late connection itself, as Dial has closed its idle connections.
type rawSlot struct {
	mu   sync.Mutex
	conn *ownedConn
}

// netDial dials the TCP connections of the client Dial makes.
var netDial = (&net.Dialer{}).DialContext

func (s *rawSlot) keep(conn net.Conn) (net.Conn, error) {
	owned := &ownedConn{Conn: conn}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.conn = owned
	return owned, nil
}

// get returns the connection the slot kept, nil for none yet.
func (s *rawSlot) get() *ownedConn {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.conn
}

// Dial connects to the WebSocket at rawURL. A server that answers with no
// upgrade is refused with ErrBadHandshake and its response, whose status and
// headers (such as Retry-After) are those of the answer; any other failure
// returns no response. Compression is not negotiated.
func Dial(ctx context.Context, rawURL string, opts DialOptions) (*Conn, *http.Response, error) {
	if opts.HandshakeTimeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, opts.HandshakeTimeout)
		defer cancel()
	}
	slot := &rawSlot{}
	var client http.Client
	if opts.HTTPClient != nil {
		client = *opts.HTTPClient
	}
	if transport := dialTransport(client.Transport, opts.HTTPClient == nil, opts.Proxy, slot); transport != nil {
		// A transport of this dial's own: a connection it dials is never
		// pooled for another dial, so the one dialed is the one owned.
		defer transport.CloseIdleConnections()
		client.Transport = transport
	}
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	header := opts.Header.Clone()
	if header == nil {
		header = http.Header{}
	}
	if header.Get(useragent.SDKHeader) == "" {
		header.Set(useragent.SDKHeader, useragent.SDK())
	}
	ws, resp, err := websocket.Dial(ctx, rawURL, &websocket.DialOptions{
		HTTPClient:   &client,
		HTTPHeader:   header,
		Subprotocols: opts.Subprotocols,
	})
	if resp != nil && !opts.NoUpdateWarning {
		useragent.NoteResponse(resp.Header)
	}
	raw := slot.get()
	if err != nil {
		if raw != nil {
			_ = raw.Close()
		}
		if resp != nil && resp.StatusCode != http.StatusSwitchingProtocols {
			return nil, resp, ErrBadHandshake
		}
		var urlErr *url.Error
		if errors.As(err, &urlErr) {
			// The request's own failure, without the URL it names.
			err = urlErr.Err
		}
		// An upgrade the server accepted but that breaks the protocol (an
		// unoffered subprotocol, a wrong accept key) is no refusal: it has
		// no answer to report.
		return nil, nil, err
	}
	return newConn(ws, raw), resp, nil
}

// dialTransport is the transport of one dial whose connection slot keeps:
// without a caller's client, a new one that uses proxy; else a clone of base
// (http.DefaultTransport when nil) when it is an *http.Transport. Any other
// RoundTripper, a replaced http.DefaultTransport included, gives nil: it is
// used as it is.
func dialTransport(base http.RoundTripper, own bool, proxy func(*http.Request) (*url.URL, error), slot *rawSlot) *http.Transport {
	var transport *http.Transport
	if base == nil && own {
		transport = &http.Transport{Proxy: proxy}
	} else {
		if base == nil {
			base = http.DefaultTransport
		}
		t, ok := base.(*http.Transport)
		if !ok {
			return nil
		}
		transport = t.Clone()
	}
	dial := transport.DialContext
	if legacy := transport.Dial; dial == nil && legacy != nil { //nolint:staticcheck // a caller's Transport may set only the deprecated Dial
		dial = func(_ context.Context, network, addr string) (net.Conn, error) { return legacy(network, addr) }
	}
	if dial == nil {
		dial = netDial
	}
	transport.DialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
		conn, err := dial(ctx, network, addr)
		if err != nil {
			return nil, err
		}
		return slot.keep(conn)
	}
	if dialTLS := transport.DialTLSContext; dialTLS != nil {
		transport.DialTLSContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
			conn, err := dialTLS(ctx, network, addr)
			if err != nil {
				return nil, err
			}
			return slot.keep(conn)
		}
	}
	return transport
}

// Upgrader accepts WebSocket upgrades, for the SDK's test servers.
type Upgrader struct {
	// Subprotocols are those the server speaks, in order of preference.
	Subprotocols []string
}

// Upgrade upgrades r to a WebSocket connection, adding responseHeader to the
// answer. It accepts any origin and does not negotiate compression.
func (u Upgrader) Upgrade(w http.ResponseWriter, r *http.Request, responseHeader http.Header) (*Conn, error) {
	for name, values := range responseHeader {
		w.Header()[name] = values
	}
	hijacker, ok := w.(http.Hijacker)
	if !ok {
		http.Error(w, "websocket: response does not support hijacking", http.StatusInternalServerError)
		return nil, errors.New("websocket: response does not support hijacking")
	}
	captured := &hijackCapture{ResponseWriter: w, hijacker: hijacker}
	ws, err := websocket.Accept(captured, r, &websocket.AcceptOptions{
		Subprotocols:       u.Subprotocols,
		InsecureSkipVerify: true,
	})
	if err != nil {
		return nil, err
	}
	return newConn(ws, captured.conn), nil
}

// hijackCapture is a ResponseWriter that keeps the connection it hands over.
type hijackCapture struct {
	http.ResponseWriter
	hijacker http.Hijacker
	conn     *ownedConn
}

func (h *hijackCapture) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	conn, rw, err := h.hijacker.Hijack()
	if err != nil {
		return conn, rw, err
	}
	h.conn = &ownedConn{Conn: conn}
	if rw.Writer.Buffered() == 0 {
		// Writes go through the owned connection, so a close can tell when
		// its frame is written.
		rw.Writer = bufio.NewWriterSize(h.conn, rw.Writer.Size())
	}
	return h.conn, rw, nil
}
