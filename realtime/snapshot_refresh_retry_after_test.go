package realtime

import (
	"context"
	"errors"
	"net/http"
	"sync"
	"testing"
	"time"

	sdkerrors "github.com/Fabric-Labs/polyester-sdk-go/errors"
)

// retryStream is a SnapshotThenStream whose fetches fail with errs, one per
// attempt, then succeed, and whose retry waits are recorded instead of
// waited: each ends at once, or never when block is set.
type retryStream struct {
	sts   *SnapshotThenStream[string, int]
	mu    sync.Mutex
	calls int
	waits []time.Duration
	// waiting receives once a retry's wait starts.
	waiting chan struct{}
}

func newRetryStream(t *testing.T, block bool, errs ...error) *retryStream {
	t.Helper()
	r := &retryStream{waiting: make(chan struct{}, 8)}
	r.sts = NewSnapshotThenStream[string, int](SnapshotThenStreamConfig[string, int]{
		FetchSnapshot: func(context.Context) (string, error) {
			r.mu.Lock()
			defer r.mu.Unlock()
			r.calls++
			if r.calls <= len(errs) {
				return "", errs[r.calls-1]
			}
			return "ok", nil
		},
		ApplySnapshot:         func(string, []int) {},
		ApplyLivePublications: func([]int) {},
		ReadPublication:       func(p int) []int { return []int{p} },
		Decode:                func([]byte) (int, error) { return 0, nil },
	})
	r.sts.after = func(d time.Duration) <-chan time.Time {
		r.mu.Lock()
		r.waits = append(r.waits, d)
		r.mu.Unlock()
		r.waiting <- struct{}{}
		fired := make(chan time.Time, 1)
		if !block {
			fired <- time.Time{}
		}
		return fired
	}
	return r
}

func (r *retryStream) result() (int, []time.Duration) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.calls, append([]time.Duration(nil), r.waits...)
}

func secondsPtr(v float64) *float64 { return &v }

func rateLimited(seconds float64) error {
	return &sdkerrors.RateLimitError{Msg: "rate limited", RetryAfter: secondsPtr(seconds)}
}

func unavailable(seconds float64) error {
	return &sdkerrors.ServerError{Msg: "unavailable", Status: http.StatusServiceUnavailable, RetryAfter: secondsPtr(seconds)}
}

// A failed snapshot refresh is tried once more after the longer of its
// 200 ms backoff and the Retry-After the refusal carries, up to 30 s.
func TestRefreshRetryWaitsForRetryAfter(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
		want time.Duration
	}{
		{"no Retry-After", errors.New("down"), 200 * time.Millisecond},
		{"429 asking for 2 s", rateLimited(2), 2 * time.Second},
		{"503 asking for 5 s", unavailable(5), 5 * time.Second},
		{"Retry-After under the backoff", rateLimited(0.05), 200 * time.Millisecond},
		{"Retry-After of exactly 30 s", unavailable(30), 30 * time.Second},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newRetryStream(t, false, tc.err)
			if err := r.sts.refreshSnapshotWithRetry(context.Background()); err != nil {
				t.Fatalf("retry failed: %v", err)
			}
			calls, waits := r.result()
			if calls != 2 || len(waits) != 1 || waits[0] != tc.want {
				t.Fatalf("calls %d, waits %v; want 2 calls after one wait of %v", calls, waits, tc.want)
			}
			if !r.sts.IsReady() || r.sts.Err() != nil {
				t.Fatalf("ready %v, Err %v after the retry applied a snapshot", r.sts.IsReady(), r.sts.Err())
			}
		})
	}
}

// A refusal asking for longer than a refresh waits fails the stream closed
// at once with that refusal, its Retry-After intact, without a second fetch.
func TestRefreshRetryFailsClosedOnALongRetryAfter(t *testing.T) {
	for _, refusal := range []error{rateLimited(31), unavailable(3600)} {
		r := newRetryStream(t, false, refusal)
		err := r.sts.refreshSnapshotWithRetry(context.Background())
		if !errors.Is(err, refusal) {
			t.Fatalf("error %v, want the refusal %v", err, refusal)
		}
		calls, waits := r.result()
		if calls != 1 || len(waits) != 0 {
			t.Fatalf("calls %d, waits %v; want one call and no wait", calls, waits)
		}
		if !r.sts.isStopped() {
			t.Fatal("stream still running after a refusal it will not wait for")
		}
		if got := r.sts.Err(); !errors.Is(got, refusal) {
			t.Fatalf("Err %v, want the refusal", got)
		}
		if got := sdkerrors.RetryAfter(r.sts.Err()); got == nil || *got != *sdkerrors.RetryAfter(refusal) {
			t.Fatalf("Err's Retry-After %v, want the refusal's", got)
		}
	}
}

// A retry that fails again still fails the stream closed, with the second
// failure, as before.
func TestRefreshRetryFailsClosedAfterTheSecondFailure(t *testing.T) {
	second := unavailable(1)
	r := newRetryStream(t, false, rateLimited(2), second)
	if err := r.sts.refreshSnapshotWithRetry(context.Background()); !errors.Is(err, second) {
		t.Fatalf("error %v, want the second failure", err)
	}
	if calls, waits := r.result(); calls != 2 || len(waits) != 1 || waits[0] != 2*time.Second {
		t.Fatalf("calls %d, waits %v", calls, waits)
	}
	if !r.sts.isStopped() || !errors.Is(r.sts.Err(), second) {
		t.Fatalf("stopped %v, Err %v", r.sts.isStopped(), r.sts.Err())
	}
}

// Cancelling ctx ends the wait for a Retry-After at once, without a retry.
func TestRefreshRetryWaitEndsWithCtx(t *testing.T) {
	r := newRetryStream(t, true, rateLimited(20))
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- r.sts.refreshSnapshotWithRetry(ctx) }()
	select {
	case <-r.waiting:
	case <-time.After(5 * time.Second):
		t.Fatal("the retry never started waiting")
	}
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("error %v, want context.Canceled", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the wait outlived ctx")
	}
	if calls, waits := r.result(); calls != 1 || waits[0] != 20*time.Second {
		t.Fatalf("calls %d, waits %v", calls, waits)
	}
}

// Stopping the stream ends the wait for a Retry-After at once, without a
// retry, also when the refresh runs under a ctx the stop does not end, as
// RequestSnapshotRefresh's can.
func TestRefreshRetryWaitEndsWithTheStream(t *testing.T) {
	r := newRetryStream(t, true, unavailable(20))
	done := make(chan error, 1)
	go func() { done <- r.sts.refreshSnapshotWithRetry(context.Background()) }()
	select {
	case <-r.waiting:
	case <-time.After(5 * time.Second):
		t.Fatal("the retry never started waiting")
	}
	r.sts.Stop()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("error %v after the stream stopped, want nil", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the wait outlived the stream")
	}
	if calls, _ := r.result(); calls != 1 {
		t.Fatalf("calls %d, want 1", calls)
	}
}
