package transport

import (
	"context"
	"net/http"
	"strings"

	"connectrpc.com/connect"
	"github.com/Fabric-Labs/polyester-sdk-go/auth"
	"github.com/Fabric-Labs/polyester-sdk-go/connectx"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
)

// APIKeyInterceptor signs unary Connect requests over the exact body bytes the
// configured wire format will transmit (binary protobuf or ProtoJSON). A
// request whose dry_run is true is always sent, and signed, as ProtoJSON (see
// Factory.ConnectOptions). It refuses a session-only procedure (see
// sessionOnlyProcedures) with a *errors.SessionRequiredError before signing or
// sending it.
type APIKeyInterceptor struct {
	Credentials *auth.Credentials
	BaseURL     string
	WireFormat  connectx.WireFormat
	// RecvWindowMS is each request's receive window in milliseconds, sent as
	// the signed X-API-RECV-WINDOW header; 0 sends none.
	RecvWindowMS int
}

// NewAPIKeyInterceptor constructs an API-key signing interceptor. Use it
// through Factory.ConnectOptions, whose clients send the bytes it signs: a
// binary client built without them sends a dry run as binary under a
// signature over its JSON, which the API refuses.
func NewAPIKeyInterceptor(creds *auth.Credentials, baseURL string, wire connectx.WireFormat) *APIKeyInterceptor {
	return &APIKeyInterceptor{
		Credentials: creds,
		BaseURL:     strings.TrimRight(baseURL, "/"),
		WireFormat:  wire,
	}
}

// WrapUnary implements connect.Interceptor.
func (i *APIKeyInterceptor) WrapUnary(next connect.UnaryFunc) connect.UnaryFunc {
	return func(ctx context.Context, req connect.AnyRequest) (connect.AnyResponse, error) {
		// A session-only method can't be sent with an API key: the API
		// refuses it and does nothing, so it is refused here, after the
		// wrapper's own input checks and before signing or sending.
		if err := refuseSessionOnly(req.Spec().Procedure); err != nil {
			return nil, err
		}
		msg, ok := req.Any().(proto.Message)
		if !ok {
			return next(ctx, req)
		}
		body, err := encodeWireBody(msg, i.WireFormat)
		if err != nil {
			return nil, err
		}
		method := req.HTTPMethod()
		if method == "" {
			method = http.MethodPost
		}
		signURL := auth.RequestURL(i.BaseURL, req.Spec().Procedure)
		headers, err := auth.SignRequestWithRecvWindow(i.Credentials, method, signURL, body, "", i.RecvWindowMS)
		if err != nil {
			return nil, err
		}
		h := req.Header()
		for k, v := range headers {
			h.Set(k, v)
		}
		return next(ctx, req)
	}
}

// encodeWireBody is msg as a client configured for wire sends it: a dry run
// is JSON for every client.
func encodeWireBody(msg proto.Message, wire connectx.WireFormat) ([]byte, error) {
	if requestWireFormat(msg, wire) == connectx.WireJSON {
		// Must match connect.WithProtoJSON() / connect's jsonCodec (default protojson).
		return protojson.MarshalOptions{}.Marshal(msg)
	}
	return proto.Marshal(msg)
}

// WrapStreamingClient is a no-op for client streaming.
func (i *APIKeyInterceptor) WrapStreamingClient(next connect.StreamingClientFunc) connect.StreamingClientFunc {
	return next
}

// WrapStreamingHandler is a no-op on clients.
func (i *APIKeyInterceptor) WrapStreamingHandler(next connect.StreamingHandlerFunc) connect.StreamingHandlerFunc {
	return next
}

var _ connect.Interceptor = (*APIKeyInterceptor)(nil)
