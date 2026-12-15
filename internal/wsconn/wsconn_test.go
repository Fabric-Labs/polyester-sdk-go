package wsconn

import (
	"bytes"
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// serve starts a WebSocket server that runs handle on each connection, and
// returns its ws:// URL.
func serve(t *testing.T, upgrader Upgrader, handle func(*Conn)) string {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer func() { _ = conn.Close() }()
		handle(conn)
	}))
	t.Cleanup(srv.Close)
	return "ws" + strings.TrimPrefix(srv.URL, "http")
}

func dial(t *testing.T, rawURL string, opts DialOptions) *Conn {
	t.Helper()
	conn, _, err := Dial(context.Background(), rawURL, opts)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	return conn
}

func within(t *testing.T, d time.Duration, what string, done <-chan struct{}) {
	t.Helper()
	select {
	case <-done:
	case <-time.After(d):
		t.Fatalf("%s did not happen within %s", what, d)
	}
}

// A message as long as the read limit is read; a longer one is refused with
// ErrReadLimit, and the peer is told 1009 (message too big).
func TestReadLimitTakesTheLimitAndRefusesMore(t *testing.T) {
	peerSaw := make(chan error, 1)
	url := serve(t, Upgrader{}, func(conn *Conn) {
		_ = conn.WriteMessage(BinaryMessage, bytes.Repeat([]byte{1}, 8))
		_ = conn.WriteMessage(BinaryMessage, bytes.Repeat([]byte{2}, 9))
		_, _, err := conn.ReadMessage()
		peerSaw <- err
	})
	conn := dial(t, url, DialOptions{})
	conn.SetReadLimit(8)
	if _, data, err := conn.ReadMessage(); err != nil || len(data) != 8 {
		t.Fatalf("read at the limit: %d bytes, %v", len(data), err)
	}
	if _, _, err := conn.ReadMessage(); !errors.Is(err, ErrReadLimit) {
		t.Fatalf("read past the limit: %v, want ErrReadLimit", err)
	}
	select {
	case err := <-peerSaw:
		if !IsCloseError(err, CloseMessageTooBig) {
			t.Fatalf("peer read %v, want close 1009", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("peer saw no close")
	}
}

// The peer's close frame is a *CloseError with its code and text, worded as
// before; a connection that drops without one is 1006 (abnormal closure).
func TestPeerCloseAndDroppedConnectionAreCloseErrors(t *testing.T) {
	closing := serve(t, Upgrader{}, func(conn *Conn) {
		_ = conn.WriteClose(CloseTryAgainLater, "at capacity", time.Now().Add(time.Second))
	})
	_, _, err := dial(t, closing, DialOptions{}).ReadMessage()
	var closeErr *CloseError
	if !errors.As(err, &closeErr) || closeErr.Code != CloseTryAgainLater || closeErr.Text != "at capacity" {
		t.Fatalf("read %v, want close 1013 at capacity", err)
	}
	if got, want := err.Error(), "websocket: close 1013: at capacity"; got != want {
		t.Fatalf("message %q, want %q", got, want)
	}

	dropping := serve(t, Upgrader{}, func(conn *Conn) { _ = conn.Close() })
	_, _, err = dial(t, dropping, DialOptions{}).ReadMessage()
	if !IsCloseError(err, CloseAbnormalClosure) {
		t.Fatalf("read %v, want close 1006", err)
	}
	if got, want := err.Error(), "websocket: close 1006 (abnormal closure): unexpected EOF"; got != want {
		t.Fatalf("message %q, want %q", got, want)
	}
}

// A read past its deadline is a timeout and ends the connection.
func TestReadPastItsDeadlineTimesOutAndClosesTheConnection(t *testing.T) {
	peerDone := make(chan struct{})
	url := serve(t, Upgrader{}, func(conn *Conn) {
		defer close(peerDone)
		_, _, _ = conn.ReadMessage()
	})
	conn := dial(t, url, DialOptions{})
	_ = conn.SetReadDeadline(time.Now().Add(100 * time.Millisecond))
	start := time.Now()
	_, _, err := conn.ReadMessage()
	var netErr net.Error
	if !errors.As(err, &netErr) || !netErr.Timeout() {
		t.Fatalf("read %v, want a timeout", err)
	}
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Fatalf("timed out after %s", elapsed)
	}
	within(t, 5*time.Second, "the peer seeing the connection end", peerDone)
}

// With SetReadTimeoutClose, a read past its deadline sends its close frame:
// the peer reads it, and the read still returns a timeout. A peer that never
// answers it holds the read no longer than the grace.
func TestReadTimeoutCloseSendsItsFrameWithinTheGrace(t *testing.T) {
	peerSaw := make(chan error, 1)
	url := serve(t, Upgrader{}, func(conn *Conn) {
		_, _, err := conn.ReadMessage()
		peerSaw <- err
	})
	conn := dial(t, url, DialOptions{})
	conn.SetReadTimeoutClose(4000, "heartbeat timeout", time.Second)
	_ = conn.SetReadDeadline(time.Now().Add(100 * time.Millisecond))
	_, _, err := conn.ReadMessage()
	var netErr net.Error
	if !errors.As(err, &netErr) || !netErr.Timeout() {
		t.Fatalf("read %v, want a timeout", err)
	}
	select {
	case err := <-peerSaw:
		var closeErr *CloseError
		if !errors.As(err, &closeErr) || closeErr.Code != 4000 || closeErr.Text != "heartbeat timeout" {
			t.Fatalf("peer read %v, want close 4000 heartbeat timeout", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("peer saw no close")
	}

	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	silent := serve(t, Upgrader{}, func(*Conn) { <-release })
	conn = dial(t, silent, DialOptions{})
	conn.SetReadTimeoutClose(4000, "heartbeat timeout", 200*time.Millisecond)
	_ = conn.SetReadDeadline(time.Now().Add(100 * time.Millisecond))
	start := time.Now()
	if _, _, err := conn.ReadMessage(); !errors.As(err, &netErr) || !netErr.Timeout() {
		t.Fatalf("read %v, want a timeout", err)
	}
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Fatalf("read held %s past a 100ms deadline and a 200ms grace", elapsed)
	}
}

// The peer's pings are answered while the connection reads.
func TestPingsAreAnsweredWhileReading(t *testing.T) {
	pinged := make(chan error, 1)
	url := serve(t, Upgrader{}, func(conn *Conn) {
		go func() { _, _, _ = conn.ReadMessage() }()
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		pinged <- conn.ws.Ping(ctx)
		_ = conn.WriteMessage(BinaryMessage, []byte("done"))
	})
	conn := dial(t, url, DialOptions{})
	if _, data, err := conn.ReadMessage(); err != nil || string(data) != "done" {
		t.Fatalf("read %q, %v", data, err)
	}
	if err := <-pinged; err != nil {
		t.Fatalf("ping: %v", err)
	}
}

// A write past its deadline is a timeout.
func TestWritePastItsDeadlineTimesOut(t *testing.T) {
	url := serve(t, Upgrader{}, func(conn *Conn) { _, _, _ = conn.ReadMessage() })
	conn := dial(t, url, DialOptions{})
	_ = conn.SetWriteDeadline(time.Now().Add(-time.Second))
	err := conn.WriteMessage(BinaryMessage, []byte("late"))
	var netErr net.Error
	if !errors.As(err, &netErr) || !netErr.Timeout() {
		t.Fatalf("write %v, want a timeout", err)
	}
}

// Close ends a read in progress at once, and the peer sees no close frame.
func TestCloseEndsAReadAtOnce(t *testing.T) {
	peerSaw := make(chan error, 1)
	url := serve(t, Upgrader{}, func(conn *Conn) {
		_, _, err := conn.ReadMessage()
		peerSaw <- err
	})
	conn := dial(t, url, DialOptions{})
	read := make(chan struct{})
	go func() {
		defer close(read)
		_, _, _ = conn.ReadMessage()
	}()
	time.Sleep(50 * time.Millisecond)
	_ = conn.Close()
	within(t, time.Second, "the read returning", read)
	select {
	case err := <-peerSaw:
		if !IsCloseError(err, CloseAbnormalClosure) {
			t.Fatalf("peer read %v, want close 1006", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("peer saw nothing")
	}
}

// A refused upgrade is ErrBadHandshake with the answer's status and headers,
// Retry-After included.
func TestRefusedUpgradeKeepsItsStatusAndRetryAfter(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Retry-After", "7")
		w.WriteHeader(http.StatusTooManyRequests)
	}))
	t.Cleanup(srv.Close)
	_, resp, err := Dial(context.Background(), "ws"+strings.TrimPrefix(srv.URL, "http"), DialOptions{})
	if !errors.Is(err, ErrBadHandshake) {
		t.Fatalf("dial %v, want ErrBadHandshake", err)
	}
	if resp == nil || resp.StatusCode != http.StatusTooManyRequests || resp.Header.Get("Retry-After") != "7" {
		t.Fatalf("response %+v, want 429 with Retry-After 7", resp)
	}
}

// A redirect is a refused upgrade, never followed.
func TestRedirectIsARefusedUpgrade(t *testing.T) {
	var followed atomic.Bool
	target := serve(t, Upgrader{}, func(*Conn) { followed.Store(true) })
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "http"+strings.TrimPrefix(target, "ws"), http.StatusFound)
	}))
	t.Cleanup(srv.Close)
	for name, opts := range map[string]DialOptions{"own client": {}, "caller's client": {HTTPClient: &http.Client{}}} {
		_, resp, err := Dial(context.Background(), "ws"+strings.TrimPrefix(srv.URL, "http"), opts)
		if !errors.Is(err, ErrBadHandshake) || resp == nil || resp.StatusCode != http.StatusFound {
			t.Fatalf("%s: dial (%v, %v), want ErrBadHandshake with 302", name, resp, err)
		}
	}
	if followed.Load() {
		t.Fatal("the redirect was followed")
	}
}

// The handshake offers no compression, and a server's subprotocol choice is
// read back.
func TestHandshakeOffersNoCompressionAndReadsTheSubprotocol(t *testing.T) {
	extensions := make(chan string, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		extensions <- r.Header.Get("Sec-WebSocket-Extensions")
		conn, err := Upgrader{Subprotocols: []string{"b"}}.Upgrade(w, r, nil)
		if err == nil {
			_ = conn.Close()
		}
	}))
	t.Cleanup(srv.Close)
	conn := dial(t, "ws"+strings.TrimPrefix(srv.URL, "http"), DialOptions{Subprotocols: []string{"a", "b"}})
	if got := <-extensions; got != "" {
		t.Fatalf("handshake offered extensions %q, want none", got)
	}
	if got := conn.Subprotocol(); got != "b" {
		t.Fatalf("subprotocol %q, want b", got)
	}
}

// The handshake goes through the proxy Dial's own client is given, or the
// one the caller's client's transport names.
func TestHandshakeUsesTheProxy(t *testing.T) {
	asked := make(chan string, 4)
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked <- r.Host
		w.WriteHeader(http.StatusProxyAuthRequired)
	}))
	t.Cleanup(proxy.Close)
	proxyURL, _ := url.Parse(proxy.URL)
	for name, opts := range map[string]DialOptions{
		"own client":      {Proxy: http.ProxyURL(proxyURL)},
		"caller's client": {HTTPClient: &http.Client{Transport: &http.Transport{Proxy: http.ProxyURL(proxyURL)}}},
	} {
		_, resp, err := Dial(context.Background(), "ws://stream.example:81/ws", opts)
		if !errors.Is(err, ErrBadHandshake) || resp == nil || resp.StatusCode != http.StatusProxyAuthRequired {
			t.Fatalf("%s: dial (%v, %v), want the proxy's 407", name, resp, err)
		}
		if host := <-asked; host != "stream.example:81" {
			t.Fatalf("%s: proxy asked for %q", name, host)
		}
	}
}

// A wss handshake uses the TLS settings of the caller's client: trusted,
// it connects; without them, the server's certificate is refused.
func TestHandshakeUsesTheTLSOfTheCallersClient(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := Upgrader{}.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		_ = conn.WriteMessage(BinaryMessage, []byte("tls"))
		_, _, _ = conn.ReadMessage()
	}))
	t.Cleanup(srv.Close)
	wss := "wss" + strings.TrimPrefix(srv.URL, "https")
	conn := dial(t, wss, DialOptions{HTTPClient: srv.Client()})
	if _, data, err := conn.ReadMessage(); err != nil || string(data) != "tls" {
		t.Fatalf("read %q, %v", data, err)
	}
	if _, _, err := Dial(context.Background(), wss, DialOptions{}); err == nil || !strings.Contains(err.Error(), "certificate") {
		t.Fatalf("dial without the server's certificate: %v, want a certificate error", err)
	}
}

// An upgrade that names a subprotocol the client did not offer fails the
// dial, with no response: it is no refused upgrade.
func TestUnofferedSubprotocolFailsTheDialWithoutAnAnswer(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.Header.Set("Sec-WebSocket-Protocol", "other")
		conn, err := Upgrader{Subprotocols: []string{"other"}}.Upgrade(w, r, nil)
		if err == nil {
			_ = conn.Close()
		}
	}))
	t.Cleanup(srv.Close)
	conn, resp, err := Dial(context.Background(), "ws"+strings.TrimPrefix(srv.URL, "http"), DialOptions{Subprotocols: []string{"mine"}})
	if err == nil {
		_ = conn.Close()
		t.Fatal("dial succeeded with an unoffered subprotocol")
	}
	if resp != nil || errors.Is(err, ErrBadHandshake) {
		t.Fatalf("dial (%v, %v), want a failure with no answer", resp, err)
	}
}

// A dial the transport finishes after the handshake was abandoned (its
// context ended first) races nothing Dial reads, and the connection it made
// is closed: none is left open.
func TestADialFinishedAfterTheHandshakeEndedIsClosed(t *testing.T) {
	dialed := make(chan net.Conn, 1)
	defer func(orig func(context.Context, string, string) (net.Conn, error)) { netDial = orig }(netDial)
	netDial = func(context.Context, string, string) (net.Conn, error) {
		// Nothing orders this dial's end after Dial's return but time.
		time.Sleep(200 * time.Millisecond)
		client, server := net.Pipe()
		dialed <- server
		return client, nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if _, _, err := Dial(ctx, "ws://stream.example/ws", DialOptions{}); err == nil {
		t.Fatal("dial succeeded")
	}
	server := <-dialed
	_ = server.SetReadDeadline(time.Now().Add(5 * time.Second))
	if _, err := server.Read(make([]byte, 1)); err == nil || errors.Is(err, os.ErrDeadlineExceeded) {
		t.Fatalf("the late connection was not closed: %v", err)
	}
}

// WriteClose writes its close frame and cuts the connection without waiting
// for the peer's answer: a peer that stopped reading holds it no longer than
// the write, and finds the frame once it reads again. No goroutine is left.
func TestWriteCloseDoesNotWaitForAPeerThatStoppedReading(t *testing.T) {
	release := make(chan struct{})
	peerSaw := make(chan error, 1)
	url := serve(t, Upgrader{}, func(conn *Conn) {
		<-release
		_, _, err := conn.ReadMessage()
		peerSaw <- err
	})
	conn := dial(t, url, DialOptions{})
	// A read in progress, as a stream's reader always has.
	read := make(chan struct{})
	go func() {
		defer close(read)
		_, _, _ = conn.ReadMessage()
	}()
	time.Sleep(20 * time.Millisecond)
	before := runtime.NumGoroutine()
	start := time.Now()
	_ = conn.WriteClose(CloseNormalClosure, "", time.Now().Add(5*time.Second))
	if took := time.Since(start); took > time.Second {
		t.Fatalf("WriteClose took %v with a peer that stopped reading", took)
	}
	within(t, time.Second, "the read returning", read)
	close(release)
	select {
	case err := <-peerSaw:
		if !IsCloseError(err, CloseNormalClosure) {
			t.Fatalf("peer read %v, want close 1000", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("peer saw nothing")
	}
	deadline := time.Now().Add(2 * time.Second)
	for runtime.NumGoroutine() >= before && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if n := runtime.NumGoroutine(); n >= before {
		t.Fatalf("%d goroutines after WriteClose, %d before it", n, before)
	}
}

// A caller's *http.Transport (or a client with none, which means
// http.DefaultTransport) is cloned for each dial: a refused upgrade's
// keep-alive connection is not pooled for the next upgrade, which dials its
// own, and the Conn owns it.
func TestDialNeverPoolsTheConnectionOfACallersTransport(t *testing.T) {
	var connections atomic.Int64
	var requests atomic.Int64
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if requests.Add(1) == 1 {
			w.Header().Set("Retry-After", "1")
			w.WriteHeader(http.StatusTooManyRequests)
			return
		}
		conn, err := Upgrader{}.Upgrade(w, r, nil)
		if err == nil {
			_, _, _ = conn.ReadMessage()
		}
	}))
	srv.Config.ConnState = func(_ net.Conn, state http.ConnState) {
		if state == http.StateNew {
			connections.Add(1)
		}
	}
	srv.Start()
	t.Cleanup(srv.Close)
	url := "ws" + strings.TrimPrefix(srv.URL, "http")
	for name, client := range map[string]*http.Client{
		"caller's transport": {Transport: &http.Transport{}},
		"no transport":       {},
	} {
		connections.Store(0)
		requests.Store(0)
		if _, _, err := Dial(context.Background(), url, DialOptions{HTTPClient: client}); !errors.Is(err, ErrBadHandshake) {
			t.Fatalf("%s: first dial %v, want the 429", name, err)
		}
		conn := dial(t, url, DialOptions{HTTPClient: client})
		if got := connections.Load(); got != 2 {
			t.Fatalf("%s: %d TCP connections for a refused and an accepted upgrade, want 2", name, got)
		}
		if conn.raw == nil {
			t.Fatalf("%s: the Conn does not own its connection", name)
		}
		_ = conn.Close()
	}
}

// Any other RoundTripper is used as it is: its pooling is the caller's, and
// the Conn does not own its connection.
func TestDialUsesAnyOtherRoundTripperAsItIs(t *testing.T) {
	url := serve(t, Upgrader{}, func(conn *Conn) { _, _, _ = conn.ReadMessage() })
	var used atomic.Int64
	client := &http.Client{Transport: roundTripperFunc(func(r *http.Request) (*http.Response, error) {
		used.Add(1)
		return http.DefaultTransport.RoundTrip(r)
	})}
	conn := dial(t, url, DialOptions{HTTPClient: client})
	if used.Load() != 1 || conn.raw != nil {
		t.Fatalf("round trips %d, owned %v: want the caller's RoundTripper, unowned", used.Load(), conn.raw != nil)
	}
}

// A caller's client without a Transport uses http.DefaultTransport. An
// application may have replaced that with a RoundTripper of its own, such as
// a tracing wrapper: it is used as it is, as any other RoundTripper is. Not
// parallel: it replaces http.DefaultTransport.
func TestDialUsesAWrappedDefaultTransportAsItIs(t *testing.T) {
	url := serve(t, Upgrader{}, func(conn *Conn) { _, _, _ = conn.ReadMessage() })
	base := http.DefaultTransport
	t.Cleanup(func() { http.DefaultTransport = base })
	var used atomic.Int64
	http.DefaultTransport = roundTripperFunc(func(r *http.Request) (*http.Response, error) {
		used.Add(1)
		return base.RoundTrip(r)
	})
	conn := dial(t, url, DialOptions{HTTPClient: &http.Client{Timeout: time.Second}})
	if used.Load() != 1 || conn.raw != nil {
		t.Fatalf("round trips %d, owned %v: want the wrapped default transport, unowned", used.Load(), conn.raw != nil)
	}
}

type roundTripperFunc func(*http.Request) (*http.Response, error)

func (f roundTripperFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// A message written while WriteClose runs is never taken for its close
// frame: writes wait for the close, and the peer reads the close code every
// time, after whatever messages came before it.
func TestWriteCloseIsNotCutShortByConcurrentWrites(t *testing.T) {
	for run := range 50 {
		peerSaw := make(chan error, 1)
		url := serve(t, Upgrader{}, func(conn *Conn) {
			for {
				if _, _, err := conn.ReadMessage(); err != nil {
					peerSaw <- err
					return
				}
			}
		})
		conn := dial(t, url, DialOptions{})
		go func() { _, _, _ = conn.ReadMessage() }()
		stop := make(chan struct{})
		var writers sync.WaitGroup
		for range 4 {
			writers.Add(1)
			go func() {
				defer writers.Done()
				payload := make([]byte, 64)
				for {
					select {
					case <-stop:
						return
					default:
					}
					if conn.WriteMessage(BinaryMessage, payload) != nil {
						return
					}
				}
			}()
		}
		time.Sleep(5 * time.Millisecond)
		_ = conn.WriteClose(CloseNormalClosure, "", time.Now().Add(5*time.Second))
		close(stop)
		writers.Wait()
		select {
		case err := <-peerSaw:
			if !IsCloseError(err, CloseNormalClosure) {
				t.Fatalf("run %d: peer read %v, want close 1000", run, err)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("run %d: peer saw nothing", run)
		}
	}
}

// A caller's Transport that sets only the deprecated Dial still dials with
// it, and the Conn owns the connection.
func TestDialUsesTheDeprecatedDialOfACallersTransport(t *testing.T) {
	url := serve(t, Upgrader{}, func(conn *Conn) { _, _, _ = conn.ReadMessage() })
	var dials atomic.Int64
	transport := &http.Transport{}
	transport.Dial = func(network, addr string) (net.Conn, error) { //nolint:staticcheck // the deprecated field is the point
		dials.Add(1)
		return net.Dial(network, addr)
	}
	conn := dial(t, url, DialOptions{HTTPClient: &http.Client{Transport: transport}})
	if got := dials.Load(); got != 1 || conn.raw == nil {
		t.Fatalf("the caller's Dial ran %d times, owned %v: want once, owned", got, conn.raw != nil)
	}
}
