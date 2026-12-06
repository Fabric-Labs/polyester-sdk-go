package polyester

import (
	"context"
	stderrors "errors"
	"net/http"
	"testing"
	"time"

	"connectrpc.com/connect"
	sdkerrors "github.com/Fabric-Labs/polyester-sdk-go/errors"
	systemv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/system/v1"
	"github.com/Fabric-Labs/polyester-sdk-go/gen/system/v1/systemv1connect"
	"github.com/Fabric-Labs/polyester-sdk-go/internal/clock"
	"github.com/Fabric-Labs/polyester-sdk-go/internal/hardening"
)

// retryAfterNow is the time the client reads while these tests run, so an
// HTTP-date Retry-After turns into the same delay whenever they run.
var retryAfterNow = time.Date(2026, time.December, 6, 15, 10, 0, 0, time.UTC)

// retryAfterForms are the Retry-After headers an answer can send, and the
// delay in seconds the error must carry: nil when it names none.
var retryAfterForms = []struct {
	name   string
	header string
	want   *float64
}{
	{"delta seconds", "30", new(30.0)},
	{"future HTTP date", "Sun, 06 Dec 2026 15:10:30 GMT", new(30.0)},
	{"past HTTP date", "Sun, 06 Dec 2026 15:09:00 GMT", new(0.0)},
	{"no header", "", nil},
}

// retryAfterClient is a client of srv that reads retryAfterNow as the time.
func retryAfterClient(t *testing.T, handler http.Handler) *Client {
	t.Helper()
	t.Cleanup(clock.Set(func() time.Time { return retryAfterNow }))
	srv := hardening.NewTestServer(handler)
	t.Cleanup(srv.Close)
	client, err := New(Config{APIURL: srv.URL, SkipCatalogHydration: true})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = client.Close() })
	return client
}

func checkRetryAfter(t *testing.T, err error, status int, want *float64) {
	t.Helper()
	if err == nil {
		t.Fatal("expected an error")
	}
	if got := sdkerrors.AnswerStatus(err); got != status {
		t.Fatalf("status=%d, want %d: %T %v", got, status, err, err)
	}
	got := sdkerrors.RetryAfter(err)
	switch {
	case want == nil && got != nil:
		t.Fatalf("RetryAfter=%v, want nil: %T %v", *got, err, err)
	case want != nil && got == nil:
		t.Fatalf("RetryAfter=nil, want %v: %T %v", *want, err, err)
	case want != nil && *got != *want:
		t.Fatalf("RetryAfter=%v, want %v: %T %v", *got, *want, err, err)
	}
}

// A REST answer's Retry-After gives the error its delay in either form RFC
// 9110 allows: delta seconds, or an HTTP date, which counts from now and is
// zero once passed.
func TestRESTAnswerRetryAfterTakesBothForms(t *testing.T) {
	for _, answer := range []struct {
		name        string
		status      int
		contentType string
		body        string
		rateLimit   bool
	}{
		{"429 RATE_LIMIT_EXCEEDED", http.StatusTooManyRequests, "application/problem+json",
			`{"title":"Too Many Requests","status":429,"detail":"slow down","code":"RATE_LIMIT_EXCEEDED"}`, true},
		{"generic 503", http.StatusServiceUnavailable, "text/plain", "service unavailable", false},
	} {
		for _, form := range retryAfterForms {
			t.Run(answer.name+"/"+form.name, func(t *testing.T) {
				client := retryAfterClient(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					w.Header().Set("Content-Type", answer.contentType)
					if form.header != "" {
						w.Header().Set("Retry-After", form.header)
					}
					w.WriteHeader(answer.status)
					_, _ = w.Write([]byte(answer.body))
				}))
				_, err := client.GetVersion(context.Background())
				checkRetryAfter(t, err, answer.status, form.want)
				var rate *sdkerrors.RateLimitError
				if stderrors.As(err, &rate) != answer.rateLimit {
					t.Fatalf("err=%T %v, want a rate-limit error: %v", err, err, answer.rateLimit)
				}
			})
		}
	}
}

// retryAfterSystem answers GetVersion with err.
type retryAfterSystem struct {
	systemv1connect.UnimplementedSystemServiceHandler
	err func() *connect.Error
}

func (s retryAfterSystem) GetVersion(context.Context, *connect.Request[systemv1.GetVersionRequest]) (*connect.Response[systemv1.GetVersionResponse], error) {
	return nil, s.err()
}

// A ConnectRPC error answer's Retry-After metadata gives the error its delay
// in either form, as a REST answer's header does.
func TestConnectAnswerRetryAfterTakesBothForms(t *testing.T) {
	for _, answer := range []struct {
		name      string
		status    int
		code      connect.Code
		message   string
		rateLimit bool
	}{
		{"429 RATE_LIMIT_EXCEEDED", http.StatusTooManyRequests, connect.CodeResourceExhausted, "RATE_LIMIT_EXCEEDED", true},
		{"generic 503", http.StatusServiceUnavailable, connect.CodeUnavailable, "service unavailable", false},
	} {
		for _, form := range retryAfterForms {
			t.Run(answer.name+"/"+form.name, func(t *testing.T) {
				mux := http.NewServeMux()
				mux.Handle(systemv1connect.NewSystemServiceHandler(retryAfterSystem{err: func() *connect.Error {
					err := connect.NewError(answer.code, stderrors.New(answer.message))
					if form.header != "" {
						err.Meta().Set("Retry-After", form.header)
					}
					return err
				}}))
				client := retryAfterClient(t, mux)
				_, err := client.GetVersion(context.Background())
				checkRetryAfter(t, err, answer.status, form.want)
				var rate *sdkerrors.RateLimitError
				if stderrors.As(err, &rate) != answer.rateLimit {
					t.Fatalf("err=%T %v, want a rate-limit error: %v", err, err, answer.rateLimit)
				}
			})
		}
	}
}
