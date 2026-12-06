package errors

import (
	"net/http"
	"testing"
	"time"

	"github.com/Fabric-Labs/polyester-sdk-go/internal/clock"
)

// RetryAfterHeader reads Retry-After in both forms RFC 9110 allows. An HTTP
// date in any of the three formats counts from now, and one that has come
// gives zero, retry now, which is not the nil of no delay. A Retry-After that
// is neither form names no delay, so the next header is read, as before.
func TestRetryAfterHeaderReadsDeltaSecondsAndHTTPDates(t *testing.T) {
	now := time.Date(2026, time.December, 6, 15, 10, 0, 0, time.UTC)
	t.Cleanup(clock.Set(func() time.Time { return now }))
	for _, tc := range []struct {
		name    string
		headers map[string]string
		want    *float64
	}{
		{"delta seconds", map[string]string{"Retry-After": "30"}, new(30.0)},
		{"fractional delta seconds", map[string]string{"Retry-After": "1.25"}, new(1.25)},
		{"IMF-fixdate", map[string]string{"Retry-After": "Sun, 06 Dec 2026 15:10:30 GMT"}, new(30.0)},
		{"obsolete RFC 850 date", map[string]string{"Retry-After": "Sunday, 06-Dec-26 15:11:00 GMT"}, new(60.0)},
		{"obsolete asctime date", map[string]string{"Retry-After": "Sun Dec  6 15:10:05 2026"}, new(5.0)},
		{"date now", map[string]string{"Retry-After": "Sun, 06 Dec 2026 15:10:00 GMT"}, new(0.0)},
		{"past date", map[string]string{"Retry-After": "Sun, 06 Dec 2026 15:09:00 GMT"}, new(0.0)},
		{"past date before Retry-After-Ms", map[string]string{"Retry-After": "Sun, 06 Dec 2026 15:09:00 GMT", "Retry-After-Ms": "500"}, new(0.0)},
		{"date before Retry-After-Ms", map[string]string{"Retry-After": "Sun, 06 Dec 2026 15:10:30 GMT", "Retry-After-Ms": "500"}, new(30.0)},
		{"no header", nil, nil},
		{"blank", map[string]string{"Retry-After": "  "}, nil},
		{"neither form", map[string]string{"Retry-After": "soon"}, nil},
		{"negative", map[string]string{"Retry-After": "-1"}, nil},
		{"neither form falls back to Retry-After-Ms", map[string]string{"Retry-After": "soon", "Retry-After-Ms": "500"}, new(0.5)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			header := http.Header{}
			for k, v := range tc.headers {
				header.Set(k, v)
			}
			got := RetryAfterHeader(header)
			switch {
			case tc.want == nil && got != nil:
				t.Fatalf("RetryAfterHeader=%v, want nil", *got)
			case tc.want != nil && got == nil:
				t.Fatalf("RetryAfterHeader=nil, want %v", *tc.want)
			case tc.want != nil && *got != *tc.want:
				t.Fatalf("RetryAfterHeader=%v, want %v", *got, *tc.want)
			}
		})
	}
}
