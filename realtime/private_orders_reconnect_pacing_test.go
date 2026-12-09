package realtime

import (
	"context"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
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

// refusingConnectTokens is a stream that never connects: each connect token
// it fetches is refused with refusal. It records when each was fetched.
func refusingConnectTokens(timing privateStreamTiming, refusal error) (*privateOrderStream, func() []time.Time) {
	var mu sync.Mutex
	var fetched []time.Time
	p := newPrivateOrderStream(privateStreamConfig{
		url: "ws://127.0.0.1:1/v1/ws/private",
		fetchConnectToken: func(context.Context) (string, error) {
			mu.Lock()
			defer mu.Unlock()
			fetched = append(fetched, time.Now())
			return "", refusal
		},
		fetchSubscribeToken: func(context.Context, string) (string, error) { return "subscribe", nil },
		maxQueue:            100,
		timing:              timing,
	})
	return p, func() []time.Time {
		mu.Lock()
		defer mu.Unlock()
		return append([]time.Time(nil), fetched...)
	}
}

// The reconnect pacing belongs to the stream, not to its consumers: when
// every consumer leaves while the stream waits out a connect token's
// Retry-After, a new subscribe still waits out the rest of it before it
// fetches a token again.
func TestPrivateOrdersResubscribeWaitsOutTheRetryAfter(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		retryAfter := 3600.0
		p, fetched := refusingConnectTokens(testTiming(), &sdkerrors.RealtimeError{Msg: "connect token unavailable", Status: http.StatusServiceUnavailable, RetryAfter: &retryAfter})
		sub := p.subscribe(context.Background(), testAccount)
		synctest.Wait()
		if got := len(fetched()); got != 1 {
			t.Fatalf("%d connect tokens fetched, want 1", got)
		}

		time.Sleep(10 * time.Minute)
		sub.Close()
		sub = p.subscribe(context.Background(), testAccount)
		defer sub.Close()
		time.Sleep(50*time.Minute - time.Nanosecond)
		synctest.Wait()
		if times := fetched(); len(times) != 1 {
			t.Fatalf("fetched a connect token again %v after one refused asking for 1 h", times[1].Sub(times[0]))
		}
		time.Sleep(time.Nanosecond)
		synctest.Wait()
		times := fetched()
		if len(times) != 2 || times[1].Sub(times[0]) != time.Hour {
			t.Fatalf("connect tokens fetched at %v, want a second one 1 h after the first", times)
		}
	})
}

// When every consumer leaves while the stream waits out a backoff, a new
// subscribe waits out the rest of that step, and the backoff then goes on
// from where it was instead of starting again at its first step.
func TestPrivateOrdersResubscribeKeepsTheBackoffStep(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// Steps of 0.5-1 s, 1-2 s, 2-4 s and 4-8 s.
		timing := testTiming()
		timing.backoffBase = 500 * time.Millisecond
		timing.backoffMax = 10 * time.Second
		p, fetched := refusingConnectTokens(timing, &sdkerrors.RealtimeError{Msg: "connect token unavailable", Status: http.StatusServiceUnavailable})
		start := time.Now()
		sub := p.subscribe(context.Background(), testAccount)
		// The second token is fetched within 1 s and refused; the third
		// waits at least 1 s more.
		time.Sleep(1250 * time.Millisecond)
		synctest.Wait()
		if got := len(fetched()); got != 2 {
			t.Fatalf("%d connect tokens fetched in 1.25 s, want 2", got)
		}
		sub.Close()
		sub = p.subscribe(context.Background(), testAccount)
		defer sub.Close()
		// The third token comes within 3 s of the start, the fourth within
		// 7 s, and a fifth no sooner than 7.5 s.
		time.Sleep(7250*time.Millisecond - time.Since(start))
		synctest.Wait()
		times := fetched()
		if len(times) != 4 {
			t.Fatalf("connect tokens fetched at %v after the start, want 4", sinceStart(start, times))
		}
		if gap := times[2].Sub(times[1]); gap < time.Second {
			t.Fatalf("third connect token %v after the second refusal, want the backoff's second step (1-2 s)", gap)
		}
		if gap := times[3].Sub(times[2]); gap < 2*time.Second {
			t.Fatalf("fourth connect token %v after the third refusal, want the backoff's third step (2-4 s)", gap)
		}
	})
}

func sinceStart(start time.Time, times []time.Time) []time.Duration {
	out := make([]time.Duration, len(times))
	for i, at := range times {
		out[i] = at.Sub(start)
	}
	return out
}

// When every consumer leaves a connection, the backoff restarts if the
// connection was up for the stable period, as its close would have restarted
// it, and goes on from its step if it was up less.
func TestPrivateOrdersLeavingAStableConnectionResetsTheBackoff(t *testing.T) {
	for _, tc := range []struct {
		name    string
		up      time.Duration
		attempt int
	}{
		{"up for the stable period", time.Hour, 0},
		{"up less", time.Hour - time.Second, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var ahead atomic.Int64
			t.Cleanup(clock.Set(func() time.Time { return time.Now().Add(time.Duration(ahead.Load())) }))
			f := newFakePrivateServer(t)
			var once sync.Once
			f.mu.Lock()
			f.refuseUpgrade = func(w http.ResponseWriter) bool {
				refused := false
				once.Do(func() {
					w.WriteHeader(http.StatusServiceUnavailable)
					refused = true
				})
				return refused
			}
			f.mu.Unlock()
			// testTiming's stable period is 1 h.
			c := newTestOrderClient(t, f, testTiming())
			sub := subscribeOrders(t, c, testAccount)
			expectEvent[OrderStreamError](t, sub)
			ws := f.accept(t)
			ws.expectAuth(t)
			ws.confirm(t, "s1", ws.expectSubscribe(t))
			expectEvent[OrderStreamConnected](t, sub)

			ahead.Store(int64(tc.up))
			sub.Close()
			c.orders.mu.Lock()
			attempt := c.orders.reconnectAttempt
			c.orders.mu.Unlock()
			if attempt != tc.attempt {
				t.Fatalf("backoff step %d after every consumer left, want %d", attempt, tc.attempt)
			}
		})
	}
}
