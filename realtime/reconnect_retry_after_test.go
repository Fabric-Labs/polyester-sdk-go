package realtime

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	sdkerrors "github.com/Fabric-Labs/polyester-sdk-go/errors"
	"github.com/Fabric-Labs/polyester-sdk-go/internal/wsconn"
)

const retryAfterDay = 24 * time.Hour

// retryAfterCases are a refusal's Retry-After header ("" sends none) and the
// wait it sets after a backoff of at most limit: the delay it asked for, at
// most 24 hours, or the backoff when it asked for none.
var retryAfterCases = []struct {
	name       string
	retryAfter string
	want       time.Duration
}{
	{"30 s", "30", 30 * time.Second},
	{"two days, capped at one", "172800", retryAfterDay},
	{"none", "", 0},
}

// recordWaits replaces waitReconnect: every wait is recorded and ends at
// once, so no test waits a real Retry-After.
func recordWaits(t *testing.T) func() []time.Duration {
	t.Helper()
	var mu sync.Mutex
	var waits []time.Duration
	previous := waitReconnect
	waitReconnect = func(ctx context.Context, d time.Duration) bool {
		mu.Lock()
		waits = append(waits, d)
		mu.Unlock()
		return ctx.Err() == nil
	}
	t.Cleanup(func() { waitReconnect = previous })
	return func() []time.Duration {
		mu.Lock()
		defer mu.Unlock()
		return append([]time.Duration(nil), waits...)
	}
}

// checkWait fails unless got is want, or, for want 0 (no Retry-After), a
// backoff no longer than limit.
func checkWait(t *testing.T, got, want, limit time.Duration) {
	t.Helper()
	if want == 0 {
		if got <= 0 || got > limit {
			t.Fatalf("waited %v, want the backoff (at most %v)", got, limit)
		}
		return
	}
	if got != want {
		t.Fatalf("waited %v, want %v", got, want)
	}
}

// A reconnect waits the longer of its backoff and the Retry-After of the
// refusal behind it, at most 24 hours. A failure with no answer, a close
// with 1013 (try again later) included, waits the backoff.
func TestReconnectWaitIsTheLongerOfBackoffAndRetryAfter(t *testing.T) {
	seconds := func(v float64) *float64 { return &v }
	backoff := 400 * time.Millisecond
	for _, tc := range []struct {
		name string
		err  error
		want time.Duration
	}{
		{"no error", nil, backoff},
		{"no answer", errors.New("connection reset"), backoff},
		{"a 1013 close", &sdkerrors.RealtimeError{Msg: "websocket: close 1013 (try again later)"}, backoff},
		{"503 asking for 30 s", &sdkerrors.RealtimeError{Msg: "refused", Status: 503, RetryAfter: seconds(30)}, 30 * time.Second},
		{"503 asking for less than the backoff", &sdkerrors.RealtimeError{Msg: "refused", Status: 503, RetryAfter: seconds(0.1)}, backoff},
		{"503 asking for two days", &sdkerrors.RealtimeError{Msg: "refused", Status: 503, RetryAfter: seconds(172800)}, retryAfterDay},
		{"a token's 503 asking for 5 s", &sdkerrors.ServerError{Msg: "unavailable", Status: 503, RetryAfter: seconds(5)}, 5 * time.Second},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := reconnectWait(backoff, tc.err); got != tc.want {
				t.Fatalf("reconnectWait = %v, want %v", got, tc.want)
			}
		})
	}
}

// refuseNextUpgrade puts a WebSocket server in front of s that refuses the
// second upgrade with 503 and retryAfter ("" for no Retry-After) and serves
// every other as s does.
func refuseNextUpgrade(t *testing.T, s *resumeServer, retryAfter string) *atomic.Int64 {
	t.Helper()
	var upgrades atomic.Int64
	upgrader := wsconn.Upgrader{Subprotocols: []string{centrifugoProtobufSubprotocol}}
	s.ws = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if upgrades.Add(1) == 2 {
			if retryAfter != "" {
				w.Header().Set("Retry-After", retryAfter)
			}
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		conn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer func() { _ = conn.Close() }()
		s.serve(conn)
	}))
	t.Cleanup(s.ws.Close)
	return &upgrades
}

// dropConnection closes the server side of channel's latest connection.
func (s *resumeServer) dropConnection(channel string) {
	s.t.Helper()
	s.mu.Lock()
	defer s.mu.Unlock()
	conns := s.conns[channel]
	if len(conns) == 0 {
		s.t.Fatalf("no connection for %s", channel)
	}
	_ = conns[len(conns)-1].Close()
}

// The connection drops; the reconnect's upgrade is refused with 503; the
// next one is up. After the drop the subscription waits its backoff, after
// the refusal the Retry-After it asked for, at most 24 hours.
func TestSubscriptionReconnectWaitsARefusedUpgradesRetryAfter(t *testing.T) {
	for _, tc := range retryAfterCases {
		t.Run(tc.name, func(t *testing.T) {
			waits := recordWaits(t)
			s := newResumeServer(t)
			upgrades := refuseNextUpgrade(t, s, tc.retryAfter)
			channel := "public:spot:market:trades:1:proto"
			sub, err := SubscribeProto(context.Background(), s.client(), channel, identity)
			if err != nil {
				t.Fatal(err)
			}
			defer sub.Close()
			s.awaitSubscribed(channel)
			s.dropConnection(channel)
			s.awaitSubscribed(channel)
			if n := upgrades.Load(); n != 3 {
				t.Fatalf("%d upgrades, want 3: up, refused, up", n)
			}
			got := waits()
			if len(got) != 2 {
				t.Fatalf("waits %v, want two: after the drop and after the refusal", got)
			}
			checkWait(t, got[0], 0, reconnectInitialCap)
			checkWait(t, got[1], tc.want, 2*reconnectInitialCap)
		})
	}
}

// A connection token request refused with 503 carries its Retry-After too:
// the reconnect after it waits that long.
func TestSubscriptionReconnectWaitsARefusedConnectionTokensRetryAfter(t *testing.T) {
	waits := recordWaits(t)
	s := newResumeServer(t)
	// A private channel connects with a connection token.
	channel := resumeChannel(testResumeSub)
	sub, err := SubscribeProto(context.Background(), s.client(), channel, identity)
	if err != nil {
		t.Fatal(err)
	}
	defer sub.Close()
	s.awaitSubscribed(channel)
	retryAfter := "30"
	s.refuseConnToken.Store(&retryAfter)
	s.dropConnection(channel)
	s.awaitSubscribed(channel)
	got := waits()
	if len(got) != 2 {
		t.Fatalf("waits %v, want two: after the drop and after the refused token", got)
	}
	checkWait(t, got[0], 0, reconnectInitialCap)
	checkWait(t, got[1], 30*time.Second, 0)
}

// The server ends a sub-account subscription; the list read that decides
// whether it resumes is refused with 503; the next one lists it and the
// subscription is up again. The first wait of the resume is its backoff, the
// one after the refused read the Retry-After it asked for, at most 24 hours.
func TestResumeWaitsARefusedListReadsRetryAfter(t *testing.T) {
	for _, tc := range retryAfterCases {
		t.Run(tc.name, func(t *testing.T) {
			waits := recordWaits(t)
			s := newResumeServer(t)
			channel := resumeChannel(testResumeSub)
			sub, err := SubscribeProto(context.Background(), s.client(), channel, identity)
			if err != nil {
				t.Fatal(err)
			}
			defer sub.Close()
			s.awaitSubscribed(channel)
			if tc.retryAfter != "" {
				s.listRetryAfter.Store(&tc.retryAfter)
			}
			var calls atomic.Int64
			listed := *s.listed.Load()
			respond := func() (int, string) {
				if calls.Add(1) == 1 {
					return http.StatusServiceUnavailable, `{}`
				}
				return listed()
			}
			s.listed.Store(&respond)
			s.endSubscription(channel)
			s.awaitSubscribed(channel)
			if n := calls.Load(); n != 2 {
				t.Fatalf("%d list reads, want 2", n)
			}
			got := waits()
			if len(got) != 2 {
				t.Fatalf("waits %v, want two: the resume's first and the one after the refused read", got)
			}
			checkWait(t, got[0], 0, fastResubscribeTiming.initialBackoff)
			checkWait(t, got[1], tc.want, 2*fastResubscribeTiming.initialBackoff)
		})
	}
}

// The private order stream's subscribe token request is refused with 503:
// it subscribes again after the longer of its backoff and the Retry-After
// the refusal asked for, at most 24 hours.
func TestPrivateResubscribeWaitsARefusedSubscribeTokensRetryAfter(t *testing.T) {
	for _, tc := range retryAfterCases {
		t.Run(tc.name, func(t *testing.T) {
			var mu sync.Mutex
			var delays []time.Duration
			testHookResubscribeDelay = func(d time.Duration) time.Duration {
				mu.Lock()
				delays = append(delays, d)
				mu.Unlock()
				return time.Millisecond
			}
			t.Cleanup(func() { testHookResubscribeDelay = nil })
			f := newFakePrivateServer(t)
			c := newTestOrderClient(t, f, testTiming())
			var fetches atomic.Int64
			c.orders = newPrivateOrderStream(privateStreamConfig{
				url:               strings.Replace(f.srv.URL, "http://", "ws://", 1) + "/v1/ws/private",
				fetchConnectToken: func(context.Context) (string, error) { return "connect", nil },
				fetchSubscribeToken: func(context.Context, string) (string, error) {
					if fetches.Add(1) == 1 {
						refused := &sdkerrors.RealtimeError{Msg: "subscribe token unavailable", Status: http.StatusServiceUnavailable}
						if tc.retryAfter != "" {
							seconds := 0.0
							switch tc.retryAfter {
							case "30":
								seconds = 30
							case "172800":
								seconds = 172800
							}
							refused.RetryAfter = &seconds
						}
						return "", refused
					}
					return "subscribe", nil
				},
				maxQueue: 100,
				timing:   testTiming(),
			})
			sub := subscribeOrders(t, c, testAccount)
			ws := f.accept(t)
			ws.expectAuth(t)
			expectEvent[OrderStreamError](t, sub)
			ws.confirm(t, "s1", ws.expectSubscribe(t))
			expectEvent[OrderStreamConnected](t, sub)
			mu.Lock()
			got := append([]time.Duration(nil), delays...)
			mu.Unlock()
			if len(got) != 1 {
				t.Fatalf("resubscribe delays %v, want one", got)
			}
			checkWait(t, got[0], tc.want, testTiming().backoffMax)
		})
	}
}
