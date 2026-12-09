package transport

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"connectrpc.com/connect"
	sdkerrors "github.com/Fabric-Labs/polyester-sdk-go/errors"
	orderv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/orders/v1"
	"github.com/Fabric-Labs/polyester-sdk-go/internal/hardening"
	"google.golang.org/protobuf/types/known/emptypb"
)

// redirectStatuses are the 3xx answers net/http hands back unfollowed: every
// one without a Location, and those it never follows.
var redirectStatuses = []int{300, 301, 302, 303, 304, 305, 307, 308}

// redirectProblem says how err falls short of an unfollowed redirect, or "":
// a *errors.ServerError with an unknown outcome, not retryable, carrying the
// answer's status and nothing of its body, as the Rust SDK reads it.
func redirectProblem(err error, status int) string {
	var serverErr *sdkerrors.ServerError
	if !errors.As(err, &serverErr) {
		return fmt.Sprintf("%T %v, want *errors.ServerError", err, err)
	}
	want := fmt.Sprintf("HTTP %d: redirect not followed", status)
	switch {
	case serverErr.Msg != want:
		return fmt.Sprintf("message %q, want %q", serverErr.Msg, want)
	case serverErr.Code != "":
		return fmt.Sprintf("code %q read from the body, want none", serverErr.Code)
	case !sdkerrors.MutationOutcomeUnknown(err):
		return "a known outcome, want an unknown one"
	case sdkerrors.IsRetryable(err):
		return "retryable, want not"
	case sdkerrors.AnswerStatus(err) != status:
		return fmt.Sprintf("status %d, want %d", sdkerrors.AnswerStatus(err), status)
	}
	return ""
}

// A 3xx the client does not follow is a server error with an unknown
// outcome, and nothing in its body is read: neither a ConnectRPC error with
// a typed detail under the exact ConnectRPC content type, nor a REST
// problem's code, nor an outcome-unknown or final order code. The request
// was not processed where it was sent, and the Location is never quoted.
func TestUnfollowedRedirectIsAServerErrorWithAnUnknownOutcome(t *testing.T) {
	server := newScriptedServer(t)
	badPrice := &orderv1.ErrorDetail{Code: orderv1.ErrorCode_ERROR_CODE_BAD_PRICE}
	final := &orderv1.ErrorDetail{Code: orderv1.ErrorCode_ERROR_CODE_ORDER_SEQUENCE_EXHAUSTED}
	outcome := &orderv1.ErrorDetail{Code: orderv1.ErrorCode_ERROR_CODE_ORDER_CREATE_OUTCOME_UNKNOWN}
	bodies := []struct {
		name        string
		contentType string
		body        string
	}{
		{"ConnectRPC refusal", "application/json", connectErrorBody(t, connect.CodeFailedPrecondition, badPrice)},
		{"ConnectRPC refusal, charset", "application/json; charset=utf-8", connectErrorBody(t, connect.CodeFailedPrecondition, badPrice)},
		{"ConnectRPC unavailable", "application/json", connectErrorBody(t, connect.CodeUnavailable)},
		{"ConnectRPC final order code", "application/json", connectErrorBody(t, connect.CodeResourceExhausted, final)},
		{"ConnectRPC outcome unknown", "application/json", connectErrorBody(t, connect.CodeUnavailable, outcome)},
		{"REST refusal", "application/problem+json", restProblem(302, "BAD_PRICE", true, false)},
		{"REST final order code", "application/problem+json", restProblem(302, "ORDER_SEQUENCE_EXHAUSTED", false, false)},
		{"REST rate limit", "application/problem+json", restProblem(302, "RATE_LIMIT_EXCEEDED", false, true)},
		{"no body", "text/plain", ""},
	}
	for _, procedure := range []string{ordersWrite, ordersRead, withdrawWrite, transferWrite} {
		for _, status := range redirectStatuses {
			for _, body := range bodies {
				err := server.call(t, procedure, scriptedAnswer{status: status, contentType: body.contentType, body: body.body})
				if problem := redirectProblem(err, status); problem != "" {
					t.Errorf("%s %d %s: %s", procedure, status, body.name, problem)
				}
			}
		}
	}
}

// The delay the redirect asked for is kept.
func TestUnfollowedRedirectKeepsItsRetryAfter(t *testing.T) {
	server := newScriptedServer(t)
	err := server.call(t, ordersWrite, scriptedAnswer{
		status: http.StatusFound, contentType: "application/json",
		body: connectErrorBody(t, connect.CodeUnavailable), headers: map[string]string{"Retry-After": "7"},
	})
	if problem := redirectProblem(err, http.StatusFound); problem != "" {
		t.Fatal(problem)
	}
	if delay := sdkerrors.RetryAfter(err); delay == nil || *delay != 7 {
		t.Fatalf("Retry-After %v, want 7", delay)
	}
}

// A redirect with a Location that the caller's own redirect policy stops
// (http.ErrUseLastResponse) reaches the SDK unfollowed too. Its Location is
// never quoted.
func TestRedirectTheCallerStoppedIsAServerErrorWithAnUnknownOutcome(t *testing.T) {
	var hits atomic.Int32
	srv := hardening.NewTestServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		w.Header().Set("Location", "https://user:secret@elsewhere.invalid/next?token=t0k3n")
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusTemporaryRedirect)
		_, _ = w.Write([]byte(`{"code":"failed_precondition","message":"refused"}`))
	}))
	t.Cleanup(srv.Close)
	cfg := DefaultConfig()
	cfg.APIURL = srv.URL
	factory := NewFactory(cfg, nil, &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}})
	client := connect.NewClient[emptypb.Empty, emptypb.Empty](factory.HTTP, srv.URL+ordersWrite, factory.ConnectOptions(false)...)
	_, err := client.CallUnary(context.Background(), connect.NewRequest(&emptypb.Empty{}))
	err = MapError(err)
	if problem := redirectProblem(err, http.StatusTemporaryRedirect); problem != "" {
		t.Fatal(problem)
	}
	if hits.Load() != 1 {
		t.Fatalf("%d requests, want 1", hits.Load())
	}
	for _, secret := range []string{"secret", "t0k3n", "elsewhere"} {
		if text := fmt.Sprintf("%v %+v", err, err); strings.Contains(text, secret) {
			t.Fatalf("the error quotes the Location: %s", text)
		}
	}
}

// A read is not retried on an unfollowed redirect, whatever ConnectRPC code
// its body names: the redirect would answer again.
func TestUnfollowedRedirectIsNotRetriedAsUnavailable(t *testing.T) {
	s := newScriptedServer(t)
	s.mu.Lock()
	s.answer = scriptedAnswer{status: http.StatusFound, contentType: "application/json", body: connectErrorBody(t, connect.CodeUnavailable)}
	s.mu.Unlock()
	client := connect.NewClient[emptypb.Empty, emptypb.Empty](s.factory.HTTP, s.url+ordersRead, s.factory.ConnectOptions(false)...)
	_, err := client.CallUnary(context.Background(), connect.NewRequest(&emptypb.Empty{}))
	if code := connect.CodeOf(err); code == connect.CodeUnavailable || code == connect.CodeDeadlineExceeded {
		t.Fatalf("ConnectRPC code %v: a read would retry it", code)
	}
}

// Control: a redirect the client's policy refuses with an error is the
// client's failure and keeps its reading: net/http's limit of 10 redirects
// of an unsigned request here (a signed one's refusal is pinned by the
// package's signed redirect tests).
func TestRedirectThePolicyRefusedKeepsItsError(t *testing.T) {
	var hits atomic.Int32
	srv := hardening.NewTestServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.Header().Set("Location", r.URL.Path)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusFound)
		_, _ = w.Write([]byte(`{"code":"failed_precondition","message":"refused"}`))
	}))
	t.Cleanup(srv.Close)
	cfg := DefaultConfig()
	cfg.APIURL = srv.URL
	factory := NewFactory(cfg, nil, nil)
	client := connect.NewClient[emptypb.Empty, emptypb.Empty](factory.HTTP, srv.URL+ordersRead, factory.ConnectOptions(false)...)
	_, err := client.CallUnary(context.Background(), connect.NewRequest(&emptypb.Empty{}))
	err = MapError(err)
	if !strings.Contains(fmt.Sprint(err), "stopped after 10 redirects") {
		t.Fatalf("%T %v, want the client's own failure", err, err)
	}
	if hits.Load() != 10 {
		t.Fatalf("%d requests, want 10", hits.Load())
	}
}

// Control: net/http uses the last response only for http.ErrUseLastResponse
// itself; the caller's policy returning it wrapped is that policy's error,
// kept as it is.
func TestWrappedUseLastResponseIsThePolicysError(t *testing.T) {
	srv := hardening.NewTestServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Location", r.URL.Path)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusFound)
		_, _ = w.Write([]byte(`{"code":"failed_precondition","message":"refused"}`))
	}))
	t.Cleanup(srv.Close)
	cfg := DefaultConfig()
	cfg.APIURL = srv.URL
	factory := NewFactory(cfg, nil, &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error {
		return fmt.Errorf("caller policy: %w", http.ErrUseLastResponse)
	}})
	client := connect.NewClient[emptypb.Empty, emptypb.Empty](factory.HTTP, srv.URL+ordersWrite, factory.ConnectOptions(false)...)
	_, err := client.CallUnary(context.Background(), connect.NewRequest(&emptypb.Empty{}))
	err = MapError(err)
	if !strings.Contains(fmt.Sprint(err), "caller policy") {
		t.Fatalf("%T %v, want the caller policy's own error", err, err)
	}
}
