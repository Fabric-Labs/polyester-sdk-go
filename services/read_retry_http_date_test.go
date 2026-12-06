package services

import (
	"context"
	"net/http"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"connectrpc.com/connect"
	sdkerrors "github.com/Fabric-Labs/polyester-sdk-go/errors"
	triggerv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/triggers/v1"
	"github.com/Fabric-Labs/polyester-sdk-go/gen/triggers/v1/triggersv1connect"
	answerclock "github.com/Fabric-Labs/polyester-sdk-go/internal/clock"
	"github.com/Fabric-Labs/polyester-sdk-go/internal/hardening"
	"github.com/Fabric-Labs/polyester-sdk-go/transport"
)

// A Retry-After HTTP date counts toward a read's retry exactly as the same
// delay in seconds does: within the budget the retry waits until the date,
// past it the read returns the error at once with the delay on it, and a
// date already passed waits only the retry's own first delay. The budget
// and which answers are retried do not change.
func TestRetryUnavailableHonoursRetryAfterHTTPDate(t *testing.T) {
	start := time.Date(2026, time.December, 6, 15, 10, 0, 0, time.UTC)
	for _, tc := range []struct {
		name       string
		retryAfter string
		wantCalls  int32
		wantWaits  []time.Duration
		wantDelay  float64
	}{
		{"within the budget", "Sun, 06 Dec 2026 15:10:01 GMT", 2, []time.Duration{time.Second}, 0},
		{"past the budget", "Sun, 06 Dec 2026 15:10:30 GMT", 1, nil, 30},
		{"already passed", "Sun, 06 Dec 2026 15:09:00 GMT", 2, []time.Duration{triggerReadRetry.first}, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			clock := useFakeClock(t)
			clock.now = start
			// The answer's date counts from the same time the retry reads.
			t.Cleanup(answerclock.Set(clock.Now))
			var calls atomic.Int32
			srv := hardening.NewTestServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				if calls.Add(1) == 1 {
					w.Header().Set("Content-Type", "application/problem+json")
					w.Header().Set("Retry-After", tc.retryAfter)
					w.WriteHeader(http.StatusServiceUnavailable)
					_, _ = w.Write([]byte(`{"code":"UPSTREAM_ERROR","status":503}`))
					return
				}
				w.Header().Set("Content-Type", "application/proto")
				_, _ = w.Write(nil)
			}))
			t.Cleanup(srv.Close)
			factory := transport.NewFactory(transport.Config{APIURL: srv.URL, Timeout: 10 * time.Second}, nil, nil)
			client := triggersv1connect.NewTriggersServiceClient(factory.HTTP, srv.URL, factory.ConnectOptions(false)...)
			_, err := retryUnavailable(triggerReadRetry, client.GetTrigger)(context.Background(), connect.NewRequest(&triggerv1.GetTriggerRequest{}))
			if waits := clock.Waits(); calls.Load() != tc.wantCalls || !slices.Equal(waits, tc.wantWaits) {
				t.Fatalf("calls=%d waits=%v err=%v, want %d calls after %v", calls.Load(), waits, err, tc.wantCalls, tc.wantWaits)
			}
			if tc.wantCalls == 1 {
				if mapped := transport.MapError(err); sdkerrors.RetryAfter(mapped) == nil || *sdkerrors.RetryAfter(mapped) != tc.wantDelay {
					t.Fatalf("err=%T %+v, want RetryAfter %v", mapped, mapped, tc.wantDelay)
				}
			} else if err != nil {
				t.Fatalf("second attempt: %v", err)
			}
		})
	}
}
