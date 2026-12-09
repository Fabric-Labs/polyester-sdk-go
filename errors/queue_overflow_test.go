package errors

import (
	"errors"
	"fmt"
	"net/http"
	"testing"
)

// A stream that overflowed is disposed: the overflow itself is never
// retryable, whatever refusal it waited on, while RetryAfter and AnswerStatus
// still report that refusal.
func TestQueueOverflowIsNeverRetryableButReportsTheRefusal(t *testing.T) {
	retryAfter := 20.0
	refusals := []error{
		&RateLimitError{Msg: "rate limited", Status: http.StatusTooManyRequests, Code: "RATE_LIMIT_EXCEEDED", RetryAfter: &retryAfter},
		&ServerError{Msg: "unavailable", Status: http.StatusServiceUnavailable, AdmissionRefused: true, RetryAfter: &retryAfter},
	}
	for _, refusal := range refusals {
		if !IsRetryable(refusal) {
			t.Fatalf("IsRetryable(%T) = false; the bare refusal is retryable", refusal)
		}
		overflow := &QueueOverflowError{Msg: "snapshot recovery buffer full; recreate the subscription", Err: refusal}
		for name, err := range map[string]error{
			"bare":    overflow,
			"wrapped": fmt.Errorf("orderbook: %w", overflow),
		} {
			if IsRetryable(err) {
				t.Errorf("IsRetryable(%s overflow over %T) = true; the stream must be recreated", name, refusal)
			}
			if got, want := AnswerStatus(err), AnswerStatus(refusal); got != want {
				t.Errorf("AnswerStatus(%s overflow over %T) = %d, want %d", name, refusal, got, want)
			}
			if got := RetryAfter(err); got == nil || *got != retryAfter {
				t.Errorf("RetryAfter(%s overflow over %T) = %v, want %v", name, refusal, got, retryAfter)
			}
			if !errors.Is(err, refusal) || !errors.Is(err, ErrPolyester) {
				t.Errorf("errors.Is(%s overflow, %T) = false", name, refusal)
			}
			target := &QueueOverflowError{}
			if !errors.As(err, &target) || target != overflow {
				t.Errorf("errors.As(%s overflow) did not find the *QueueOverflowError", name)
			}
		}
	}
}
