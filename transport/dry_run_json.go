package transport

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"strings"

	"connectrpc.com/connect"
	"github.com/Fabric-Labs/polyester-sdk-go/connectx"
	sdkerrors "github.com/Fabric-Labs/polyester-sdk-go/errors"
	"github.com/Fabric-Labs/polyester-sdk-go/wire"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
)

// dryRunField is the request field that asks for a dry run.
const dryRunField protoreflect.Name = "dry_run"

// requestWireFormat is the format msg is sent in by a client configured for
// configured: JSON for a dry run, else the configured one.
//
// A backend that does not know a request's dry_run field drops it from a
// binary message, as protobuf does with any unknown field, and makes the
// write. It refuses the same unknown field in JSON, so only JSON keeps a dry
// run from changing anything there.
func requestWireFormat(msg proto.Message, configured connectx.WireFormat) connectx.WireFormat {
	if isDryRun(msg) {
		return connectx.WireJSON
	}
	return configured
}

// isDryRun reports whether msg has a dry_run field that is true. It reads
// the message's own descriptor, so a request added later needs no entry
// anywhere.
func isDryRun(msg proto.Message) bool {
	reflected := msg.ProtoReflect()
	field := reflected.Descriptor().Fields().ByName(dryRunField)
	return field != nil && field.Kind() == protoreflect.BoolKind && !field.IsList() && reflected.Get(field).Bool()
}

// jsonOverBinaryKey marks the context of a JSON call made through a client
// whose codec is binary.
type jsonOverBinaryKey struct{}

// dryRunInterceptor sends a dry run as JSON through a client of any wire
// format, and names a backend's refusal of the field. connect-go fixes a
// client's codec when it is built, so three parts work together for a binary
// client: this interceptor names the JSON content type and marks the call,
// dryRunReplyRoundTripper marks its JSON reply, and dryRunCodec writes the
// body and reads the reply.
type dryRunInterceptor struct{ wire connectx.WireFormat }

func (i dryRunInterceptor) WrapUnary(next connect.UnaryFunc) connect.UnaryFunc {
	return func(ctx context.Context, req connect.AnyRequest) (connect.AnyResponse, error) {
		msg, ok := req.Any().(proto.Message)
		if !ok || !isDryRun(msg) {
			return next(ctx, req)
		}
		if i.wire != connectx.WireJSON {
			req.Header().Set("Content-Type", connectx.JSONContentType)
			// Uncompressed, for the reply's mark to be the first byte read.
			req.Header().Set("Accept-Encoding", "identity")
			ctx = context.WithValue(ctx, jsonOverBinaryKey{}, true)
		}
		resp, err := next(ctx, req)
		if err != nil {
			return resp, dryRunNotAccepted(ctx, err)
		}
		return resp, nil
	}
}

func (dryRunInterceptor) WrapStreamingClient(next connect.StreamingClientFunc) connect.StreamingClientFunc {
	return next
}

func (dryRunInterceptor) WrapStreamingHandler(next connect.StreamingHandlerFunc) connect.StreamingHandlerFunc {
	return next
}

// unknownFieldText is how a backend's JSON decoder starts to name a field it
// does not know, up to the quoted name: unknown field "dryRun".
const unknownFieldText = `unknown field "`

// dryRunNotAccepted returns err, the error of a dry run, saying that nothing
// was applied when the backend refused the request for a field it does not
// know: an HTTP 400 with the JSON decoder's own text, in a ConnectRPC error or
// any other body. The request was never decoded, so it is a definite refusal
// that is not retryable. A service's refusal keeps its code and message, one
// that speaks of an unknown field included.
func dryRunNotAccepted(ctx context.Context, err error) error {
	if !answerRecordOf(ctx).has(http.StatusBadRequest) {
		return err
	}
	message := wire.MapConnectError(err).Error()
	if !strings.Contains(message, unknownFieldText) {
		return err
	}
	return connect.NewError(connect.CodeInvalidArgument, &sdkerrors.ValidationError{
		Msg:  "the backend did not accept the dry run, and nothing was applied: " + message,
		Code: connect.CodeInvalidArgument.String(),
	})
}

// jsonReplyMark is the byte put before a JSON reply for dryRunCodec to tell
// it from a binary one. No binary message starts with it: it would be a tag
// of field number 0, which protobuf does not allow.
const jsonReplyMark = 0

// dryRunCodec is connect-go's binary protobuf codec, except that it writes a
// dry run as JSON and reads a marked reply as JSON. It keeps the binary
// codec's name, which connect-go puts in the content type of every other
// request.
type dryRunCodec struct{}

func (dryRunCodec) Name() string { return "proto" }

func (dryRunCodec) Marshal(message any) ([]byte, error) {
	msg, err := asProto(message)
	if err != nil {
		return nil, err
	}
	return encodeWireBody(msg, connectx.WireBinary)
}

// MarshalStable and IsBinary let connect-go send an unsigned call as a GET
// (connect.WithHTTPGet), as its own binary codec does.
func (dryRunCodec) MarshalStable(message any) ([]byte, error) {
	msg, err := asProto(message)
	if err != nil {
		return nil, err
	}
	if isDryRun(msg) {
		return encodeWireBody(msg, connectx.WireBinary)
	}
	return proto.MarshalOptions{Deterministic: true}.Marshal(msg)
}

func (dryRunCodec) IsBinary() bool { return true }

func (dryRunCodec) Unmarshal(data []byte, message any) error {
	msg, err := asProto(message)
	if err != nil {
		return err
	}
	if len(data) > 0 && data[0] == jsonReplyMark {
		// As connect-go's JSON codec: a newer backend may add reply fields.
		err = protojson.UnmarshalOptions{DiscardUnknown: true}.Unmarshal(data[1:], msg)
	} else {
		err = proto.Unmarshal(data, msg)
	}
	if err != nil {
		return fmt.Errorf("unmarshal into %T: %w", message, err)
	}
	return nil
}

func asProto(message any) (proto.Message, error) {
	msg, ok := message.(proto.Message)
	if !ok {
		return nil, fmt.Errorf("%T doesn't implement proto.Message", message)
	}
	return msg, nil
}

// dryRunReplyRoundTripper hands connect-go the JSON reply to a dry run sent
// through a binary client: marked (see jsonReplyMark), under the content type
// connect-go requires of that client's replies. A failed answer is JSON for
// every client and is left as it is, as is a reply compressed unasked, which
// connect-go then refuses for its content type.
type dryRunReplyRoundTripper struct {
	base http.RoundTripper
}

func (rt dryRunReplyRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	base := rt.base
	if base == nil {
		base = http.DefaultTransport
	}
	resp, err := base.RoundTrip(req)
	if err != nil || resp.StatusCode != http.StatusOK || req.Context().Value(jsonOverBinaryKey{}) == nil {
		return resp, err
	}
	encoding := resp.Header.Get("Content-Encoding")
	if isJSONContentType(resp.Header.Get("Content-Type")) && (encoding == "" || encoding == "identity") {
		resp.Header.Set("Content-Type", connectx.ProtoContentType)
		resp.Header.Del("Content-Length")
		resp.ContentLength = -1
		resp.Body = prefixedBody{Reader: io.MultiReader(bytes.NewReader([]byte{jsonReplyMark}), resp.Body), Closer: resp.Body}
	}
	return resp, nil
}
