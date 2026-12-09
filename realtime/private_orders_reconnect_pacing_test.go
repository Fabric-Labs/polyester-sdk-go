package realtime

import (
	"context"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	sdkerrors "github.com/Fabric-Labs/polyester-sdk-go/errors"
	"github.com/Fabric-Labs/polyester-sdk-go/internal/clock"
	"github.com/Fabric-Labs/polyester-sdk-go/internal/wsconn"
)

// A server at capacity refuses the upgrade with 503 and Retry-After: the
// next dial waits at least that long, whether Retry-After is a number of
// seconds or an HTTP date, though the backoff alone would dial again within
// milliseconds. The stream then resumes as after any reconnect.
func TestPrivateOrdersRefusedUpgradeWaitsForRetryAfter(t *testing.T) {
	now := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name       string
		retryAfter string
	}{
		{"seconds", "2"},
		{"http date", now.Add(2 * time.Second).Format(http.TimeFormat)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// The SDK turns a date into a delay from its clock's now.
			t.Cleanup(clock.Set(func() time.Time { return now }))
			f := newFakePrivateServer(t)
			var once sync.Once
			f.mu.Lock()
			f.refuseUpgrade = func(w http.ResponseWriter) bool {
				refused := false
				once.Do(func() {
					w.Header().Set("Retry-After", tc.retryAfter)
					w.WriteHeader(http.StatusServiceUnavailable)
					refused = true
				})
				return refused
			}
			f.mu.Unlock()
			c := newTestOrderClient(t, f, testTiming())
			sub := subscribeOrders(t, c, testAccount)

			streamErr := expectEvent[OrderStreamError](t, sub)
			if status := sdkerrors.AnswerStatus(streamErr.Err); status != http.StatusServiceUnavailable {
				t.Fatalf("refusal status %d, want 503: %v", status, streamErr.Err)
			}
			if got := sdkerrors.RetryAfter(streamErr.Err); got == nil || *got != 2 {
				t.Fatalf("refusal retry after %v, want 2", got)
			}
			ws := f.accept(t)
			times := f.upgradeTimes()
			if gap := times[1].Sub(times[0]); gap < 2*time.Second {
				t.Fatalf("dialed again %v after a 503 asking for 2 s", gap)
			}
			ws.expectAuth(t)
			ws.confirm(t, "s1", ws.expectSubscribe(t))
			expectEvent[OrderStreamConnected](t, sub)
		})
	}
}

// A connection the server sheds with 1013 (try again later) is dialed again
// after at least a second, though the backoff alone would dial again within
// milliseconds, and resumes from the last applied cursor.
func TestPrivateOrdersClose1013WaitsASecond(t *testing.T) {
	f := newFakePrivateServer(t)
	c := newTestOrderClient(t, f, testTiming())
	sub, ws := connectOrders(t, f, c)
	ws.snapshot(t, "s1", 1, "c1", testOrder(1, 1))
	expectEvent[OrderSnapshot](t, sub)

	closedAt := time.Now()
	ws.closeWith(wsconn.CloseTryAgainLater)
	expectEvent[OrderStreamDisconnected](t, sub)
	second := f.accept(t)
	times := f.upgradeTimes()
	if gap := times[len(times)-1].Sub(closedAt); gap < time.Second {
		t.Fatalf("dialed again %v after a 1013 close", gap)
	}
	second.expectAuth(t)
	request := second.expectSubscribe(t)
	if request.GetCursor() != "c1" {
		t.Fatalf("reconnect cursor %q, want c1", request.GetCursor())
	}
	second.confirm(t, "s2", request)
	expectEvent[OrderStreamConnected](t, sub)
}

// A connect token refused with Retry-After paces the next attempt the same
// way: the stream fetches a token again no sooner than it asked.
func TestPrivateOrdersRefusedConnectTokenWaitsForRetryAfter(t *testing.T) {
	f := newFakePrivateServer(t)
	c := newTestOrderClient(t, f, testTiming())
	var mu sync.Mutex
	var fetched []time.Time
	retryAfter := 1.0
	c.orders = newPrivateOrderStream(privateStreamConfig{
		url: strings.Replace(f.srv.URL, "http://", "ws://", 1) + "/v1/ws/private",
		fetchConnectToken: func(context.Context) (string, error) {
			mu.Lock()
			defer mu.Unlock()
			fetched = append(fetched, time.Now())
			if len(fetched) == 1 {
				return "", &sdkerrors.RealtimeError{Msg: "connect token unavailable", Status: http.StatusServiceUnavailable, RetryAfter: &retryAfter}
			}
			return "connect", nil
		},
		fetchSubscribeToken: func(context.Context, string) (string, error) { return "subscribe", nil },
		maxQueue:            100,
		timing:              testTiming(),
	})
	sub := subscribeOrders(t, c, testAccount)
	expectEvent[OrderStreamError](t, sub)
	ws := f.accept(t)
	mu.Lock()
	gap := fetched[1].Sub(fetched[0])
	mu.Unlock()
	if gap < time.Second {
		t.Fatalf("fetched a connect token again %v after one asking for 1 s", gap)
	}
	ws.expectAuth(t)
	ws.confirm(t, "s1", ws.expectSubscribe(t))
	expectEvent[OrderStreamConnected](t, sub)
}

// The delay before a reconnect, with the backoff's jitter at the least the
// first step can draw (0.5 s): a 1013 close or a Retry-After lengthens it, an
// ordinary close or a refusal naming no delay keeps it, and a delay asked for
// is bounded as the REST retries bound it.
func TestPrivateOrdersReconnectDelay(t *testing.T) {
	least := defaultPrivateStreamTiming.backoffBase
	seconds := func(v float64) *float64 { return &v }
	refused := func(retryAfter *float64) error {
		return &sdkerrors.RealtimeError{Msg: "refused", Status: http.StatusServiceUnavailable, RetryAfter: retryAfter}
	}
	for _, tc := range []struct {
		name    string
		backoff time.Duration
		refused error
		code    int
		want    time.Duration
	}{
		{"going away", least, nil, wsconn.CloseGoingAway, least},
		{"abnormal closure", least, nil, wsconn.CloseAbnormalClosure, least},
		{"heartbeat timeout", least, nil, closeHeartbeatTimeout, least},
		{"try again later", least, nil, wsconn.CloseTryAgainLater, time.Second},
		{"try again later after a longer backoff", 4 * time.Second, nil, wsconn.CloseTryAgainLater, 4 * time.Second},
		{"refused with retry after", least, refused(seconds(2)), 0, 2 * time.Second},
		{"refused with a shorter retry after", least, refused(seconds(0.1)), 0, least},
		{"refused with retry after 0", least, refused(seconds(0)), 0, least},
		{"refused without retry after", least, refused(nil), 0, least},
		{"refused connection", least, &sdkerrors.RealtimeError{Msg: "connection refused"}, 0, least},
		{"absurd retry after", least, refused(seconds(1e300)), 0, 24 * time.Hour},
	} {
		if got := reconnectDelay(tc.backoff, tc.refused, tc.code); got != tc.want {
			t.Errorf("%s: %v, want %v", tc.name, got, tc.want)
		}
	}
	// The first step's draw never reaches a second, so without a 1013 or a
	// Retry-After the first reconnect stays under it.
	p := newPrivateOrderStream(privateStreamConfig{timing: defaultPrivateStreamTiming})
	for range 1000 {
		if d := p.backoff(0); d < least || d > 2*least {
			t.Fatalf("first backoff %v outside [%v, %v]", d, least, 2*least)
		}
	}
}
