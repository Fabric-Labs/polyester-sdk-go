package transport

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"sync"

	"connectrpc.com/connect"

	sdkerrors "github.com/Fabric-Labs/polyester-sdk-go/errors"
	"github.com/Fabric-Labs/polyester-sdk-go/wire"
)

// answerRecord holds the status and delay of the answer to a call's latest
// round trip, read from its headers as they arrive. connect-go reports a
// failure it meets later on that answer, a body cut short, longer than it
// reads or past its deadline, a redirect it cannot follow, or the client's
// timeout, without the answer's headers; answerInterceptor gives that error
// the recorded ones.
type answerRecord struct {
	// procedure is the called one, set when the record is made.
	procedure string

	mu     sync.Mutex
	status int
	header http.Header
	// refused is set when the client's redirect policy refused to follow
	// the recorded redirect: the call's error is the client's own then.
	refused bool
}

type answerRecordKey struct{}

// answerRecordOf returns the record of the call ctx belongs to, or nil.
func answerRecordOf(ctx context.Context) *answerRecord {
	record, _ := ctx.Value(answerRecordKey{}).(*answerRecord)
	return record
}

// clear forgets an earlier round trip's answer, such as a redirect that was
// followed.
func (r *answerRecord) clear() {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.status, r.header, r.refused = 0, nil, false
}

// refuse records that the client's redirect policy refused to follow the
// recorded redirect.
func (r *answerRecord) refuse() {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.refused = true
}

// set records a failed answer's status and the headers that name its delay.
func (r *answerRecord) set(resp *http.Response) {
	if r == nil {
		return
	}
	header := http.Header{}
	for _, name := range []string{"Retry-After", "Retry-After-Ms"} {
		if values := resp.Header.Values(name); len(values) > 0 {
			header[name] = values
		}
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.status, r.header = resp.StatusCode, header
}

// has reports whether the recorded answer has status.
func (r *answerRecord) has(status int) bool {
	if r == nil {
		return false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.status == status
}

// attach gives err the recorded answer: its delay headers where the error
// lacks them, and its status and procedure in a *wire.AnswerError wrapping
// err, so wire.MapConnectError reads them whatever error it maps to and
// never from what the answer sent.
func (r *answerRecord) attach(err error) error {
	var connectErr *connect.Error
	if r == nil || !errors.As(err, &connectErr) {
		return err
	}
	r.mu.Lock()
	status, header, refused := r.status, r.header, r.refused
	r.mu.Unlock()
	if status == 0 {
		return err
	}
	if status >= 300 && status < 400 && !refused && !errors.Is(err, context.Canceled) && !errors.Is(err, context.DeadlineExceeded) {
		return redirectNotFollowed(status, header)
	}
	meta := connectErr.Meta()
	if meta.Get("Retry-After") == "" && meta.Get("Retry-After-Ms") == "" {
		for name, values := range header {
			meta[name] = values
		}
	}
	return &wire.AnswerError{Err: err, Status: status, Procedure: r.procedure}
}

// redirectNotFollowed is the error of a 3xx the client handed back without
// following it: one with nothing to follow, or one the caller's redirect
// policy stopped with http.ErrUseLastResponse. A redirect the policy refused
// with an error, a signed request's included, keeps that error, as does the
// caller's cancellation or deadline. The request was not processed where it
// was sent, and what the origin did before redirecting is unknown, so it is
// a server error with an unknown outcome. Nothing in its body counts, neither
// a ConnectRPC error nor a REST code nor a typed detail, and its Location is
// never quoted. Its ConnectRPC code is internal, so a read does not retry
// it: the redirect would answer again.
func redirectNotFollowed(status int, header http.Header) error {
	serverErr := &sdkerrors.ServerError{
		Msg:            fmt.Sprintf("HTTP %d: redirect not followed", status),
		Status:         status,
		OutcomeUnknown: true,
		RetryAfter:     sdkerrors.RetryAfterHeader(header),
	}
	connectErr := connect.NewError(connect.CodeInternal, serverErr)
	for name, values := range header {
		connectErr.Meta()[name] = values
	}
	return &wire.AnswerError{Err: connectErr, Status: status}
}

// recordRefusedRedirects returns next, a client's redirect policy, recording
// on the call's answer each redirect it refuses to follow with an error. A
// nil policy stays nil: the transport always installs one (see
// auth.RefuseSignedRedirects).
func recordRefusedRedirects(next func(*http.Request, []*http.Request) error) func(*http.Request, []*http.Request) error {
	if next == nil {
		return nil
	}
	return func(req *http.Request, via []*http.Request) error {
		err := next(req, via)
		// net/http hands back the last response only for
		// http.ErrUseLastResponse itself: wrapped, it is the policy's error.
		if err != nil && err != http.ErrUseLastResponse {
			answerRecordOf(req.Context()).refuse()
		}
		return err
	}
}

// answerInterceptor gives every call a record of its answer, which the
// transport fills when the answer's headers arrive, and attaches it to the
// call's error. An error with no answer behind it, such as a refused
// connection, gets none.
type answerInterceptor struct{}

func (answerInterceptor) WrapUnary(next connect.UnaryFunc) connect.UnaryFunc {
	return func(ctx context.Context, req connect.AnyRequest) (connect.AnyResponse, error) {
		record := &answerRecord{procedure: req.Spec().Procedure}
		resp, err := next(context.WithValue(ctx, answerRecordKey{}, record), req)
		if err != nil {
			err = record.attach(err)
		}
		return resp, err
	}
}

func (answerInterceptor) WrapStreamingClient(next connect.StreamingClientFunc) connect.StreamingClientFunc {
	return next
}

func (answerInterceptor) WrapStreamingHandler(next connect.StreamingHandlerFunc) connect.StreamingHandlerFunc {
	return next
}
