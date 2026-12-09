package realtime

import (
	"context"
	"errors"
	"testing"
	"time"

	sdkerrors "github.com/Fabric-Labs/polyester-sdk-go/errors"
)

// overflow buffers one publication more than the stream holds while it is
// not ready, which fails it closed with QueueOverflowError.
func overflow(r *retryStream) {
	for i := 0; i <= r.sts.maxBuffered; i++ {
		r.sts.handlePublication(i)
	}
}

// A recovery buffer that fills while a refresh waits for its refusal's
// Retry-After ends the stream with a QueueOverflowError that wraps the
// refusal, so the delay it asked for still reaches the caller.
func TestRefreshRetryWaitOverflowKeepsTheRefusal(t *testing.T) {
	for _, refusal := range []error{rateLimited(20), unavailable(5)} {
		r := newRetryStream(t, true, refusal)
		r.sts.maxBuffered = 2
		done := make(chan error, 1)
		go func() { done <- r.sts.refreshSnapshotWithRetry(context.Background()) }()
		select {
		case <-r.waiting:
		case <-time.After(5 * time.Second):
			t.Fatal("the retry never started waiting")
		}
		overflow(r)
		select {
		case err := <-done:
			if err != nil {
				t.Fatalf("error %v after the stream failed closed, want nil", err)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("the wait outlived the overflow")
		}

		err := r.sts.Err()
		var overflowErr *sdkerrors.QueueOverflowError
		if !errors.As(err, &overflowErr) {
			t.Fatalf("Err %v, want a QueueOverflowError", err)
		}
		if !errors.Is(err, refusal) {
			t.Fatalf("Err %v does not wrap the refusal %v", err, refusal)
		}
		if got, want := sdkerrors.RetryAfter(err), sdkerrors.RetryAfter(refusal); got == nil || *got != *want {
			t.Fatalf("Err's Retry-After %v, want the refusal's %v", got, *want)
		}
		if calls, _ := r.result(); calls != 1 {
			t.Fatalf("calls %d, want 1: an overflowed stream does not retry", calls)
		}
	}
}

// Once a refresh is no longer waiting, an overflow carries no earlier refusal.
func TestRefreshOverflowAfterTheWaitCarriesNoRefusal(t *testing.T) {
	r := newRetryStream(t, false, rateLimited(2))
	r.sts.maxBuffered = 2
	if err := r.sts.refreshSnapshotWithRetry(context.Background()); err != nil {
		t.Fatalf("retry failed: %v", err)
	}
	r.sts.supersedeRefreshes()
	overflow(r)

	var overflowErr *sdkerrors.QueueOverflowError
	if err := r.sts.Err(); !errors.As(err, &overflowErr) || errors.Unwrap(overflowErr) != nil {
		t.Fatalf("Err %v, want a QueueOverflowError wrapping nothing", err)
	}
	if got := sdkerrors.RetryAfter(r.sts.Err()); got != nil {
		t.Fatalf("Err's Retry-After %v, want none", *got)
	}
}
