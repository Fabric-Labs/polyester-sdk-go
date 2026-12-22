package transport

import (
	"compress/gzip"
	"context"
	"crypto/ed25519"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"connectrpc.com/connect"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protodesc"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/reflect/protoregistry"
	"google.golang.org/protobuf/types/descriptorpb"
	"google.golang.org/protobuf/types/dynamicpb"
	"google.golang.org/protobuf/types/known/wrapperspb"

	"github.com/Fabric-Labs/polyester-sdk-go/auth"
	"github.com/Fabric-Labs/polyester-sdk-go/connectx"
	sdkerrors "github.com/Fabric-Labs/polyester-sdk-go/errors"
	_ "github.com/Fabric-Labs/polyester-sdk-go/gen/orders/v1"
	_ "github.com/Fabric-Labs/polyester-sdk-go/gen/triggers/v1"
	"github.com/Fabric-Labs/polyester-sdk-go/internal/hardening"
)

const dryRunProcedure = "/orders.v1.OrdersService/CancelOrder"

// dryRunServer records the request it receives and answers it in the
// request's own format, or with answer when set.
type dryRunServer struct {
	factory   *Factory
	url       string
	public    ed25519.PublicKey
	answer    http.HandlerFunc
	requests  int
	header    http.Header
	path      string
	body      []byte
	replyText string
}

func newDryRunServer(t *testing.T) *dryRunServer {
	t.Helper()
	s := &dryRunServer{replyText: "checked"}
	srv := hardening.NewTestServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.requests++
		s.header, s.path = r.Header.Clone(), r.URL.Path
		s.body, _ = io.ReadAll(r.Body)
		if s.answer != nil {
			s.answer(w, r)
			return
		}
		w.Header().Set("Content-Type", r.Header.Get("Content-Type"))
		if r.Header.Get("Content-Type") == "application/json" {
			_ = json.NewEncoder(w).Encode(s.replyText)
			return
		}
		out, _ := proto.Marshal(wrapperspb.String(s.replyText))
		_, _ = w.Write(out)
	}))
	t.Cleanup(srv.Close)
	public, private, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	s.url, s.public = srv.URL, public
	s.factory = NewFactory(Config{APIURL: srv.URL, Timeout: 2 * time.Second, WireFormat: connectx.WireBinary}, testCredentials(t, "ak_test", private), nil)
	return s
}

func (s *dryRunServer) call(msg *dynamicpb.Message, authenticated bool) (string, error) {
	client := connect.NewClient[dynamicpb.Message, wrapperspb.StringValue](s.factory.HTTP, s.url+dryRunProcedure, s.factory.ConnectOptions(authenticated)...)
	resp, err := client.CallUnary(context.Background(), connect.NewRequest(msg))
	if err != nil {
		return "", MapError(err)
	}
	return resp.Msg.GetValue(), nil
}

func (s *dryRunServer) signatureVerifies(t *testing.T) bool {
	t.Helper()
	canonical, err := auth.CanonicalSigningString(s.header.Get("X-API-TIMESTAMP"), http.MethodPost, auth.RequestURL(s.url, s.path), s.body)
	if err != nil {
		t.Fatal(err)
	}
	signature, err := hex.DecodeString(s.header.Get("X-API-SIGNATURE"))
	if err != nil {
		t.Fatal(err)
	}
	return ed25519.Verify(s.public, []byte(canonical), signature)
}

// contractDryRunRequests are the request messages of the contract's unary
// methods that have a dry_run field.
func contractDryRunRequests() []protoreflect.MessageDescriptor {
	var found []protoreflect.MessageDescriptor
	protoregistry.GlobalFiles.RangeFiles(func(file protoreflect.FileDescriptor) bool {
		for i := range file.Services().Len() {
			methods := file.Services().Get(i).Methods()
			for j := range methods.Len() {
				if input := methods.Get(j).Input(); input.Fields().ByName("dry_run") != nil {
					found = append(found, input)
				}
			}
		}
		return true
	})
	return found
}

// futureDryRunRequest is a request this SDK version has no code for.
func futureDryRunRequest(t *testing.T) protoreflect.MessageDescriptor {
	t.Helper()
	file, err := protodesc.NewFile(&descriptorpb.FileDescriptorProto{
		Name: proto.String("future.proto"), Package: proto.String("future.v1"), Syntax: proto.String("proto3"),
		MessageType: []*descriptorpb.DescriptorProto{{
			Name: proto.String("FutureRequest"),
			Field: []*descriptorpb.FieldDescriptorProto{{
				Name: proto.String("dry_run"), JsonName: proto.String("dryRun"), Number: proto.Int32(7),
				Type: descriptorpb.FieldDescriptorProto_TYPE_BOOL.Enum(), Label: descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL.Enum(),
			}},
		}},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	return file.Messages().Get(0)
}

func dryRunMessage(descriptor protoreflect.MessageDescriptor, dryRun bool) *dynamicpb.Message {
	msg := dynamicpb.NewMessage(descriptor)
	msg.Set(descriptor.Fields().ByName("dry_run"), protoreflect.ValueOfBool(dryRun))
	return msg
}

// Any request message whose dry_run is true goes out as JSON through a
// client configured for binary, with no list of them: every one in the
// contract, and one this SDK does not know. Without dry_run it stays binary.
func TestEveryDryRunRequestIsSentAsJSON(t *testing.T) {
	descriptors := contractDryRunRequests()
	if len(descriptors) < 10 {
		t.Fatalf("found %d dry run requests in the contract, want at least 10", len(descriptors))
	}
	for _, descriptor := range append(descriptors, futureDryRunRequest(t)) {
		t.Run(string(descriptor.FullName()), func(t *testing.T) {
			s := newDryRunServer(t)
			for _, authenticated := range []bool{true, false} {
				got, err := s.call(dryRunMessage(descriptor, true), authenticated)
				if err != nil || got != "checked" {
					t.Fatalf("reply %q, err %v", got, err)
				}
				if contentType := s.header.Get("Content-Type"); contentType != "application/json" {
					t.Fatalf("content type %q, want application/json", contentType)
				}
				var body map[string]any
				if err := json.Unmarshal(s.body, &body); err != nil || body["dryRun"] != true {
					t.Fatalf("body %q (%v), want JSON with dryRun true", s.body, err)
				}
				if authenticated && !s.signatureVerifies(t) {
					t.Fatal("the signature does not cover the JSON body that was sent")
				}
			}
			for name, msg := range map[string]*dynamicpb.Message{"false": dryRunMessage(descriptor, false), "unset": dynamicpb.NewMessage(descriptor)} {
				got, err := s.call(msg, true)
				if err != nil || got != "checked" {
					t.Fatalf("dry_run %s: reply %q, err %v", name, got, err)
				}
				if contentType := s.header.Get("Content-Type"); contentType != "application/proto" {
					t.Fatalf("dry_run %s: content type %q, want application/proto", name, contentType)
				}
				if !s.signatureVerifies(t) {
					t.Fatalf("dry_run %s: the signature does not cover the body that was sent", name)
				}
			}
		})
	}
}

// A dry run's JSON reply decodes as JSON does under the json wire format:
// with a charset, whitespace first, fields this SDK does not know, and from
// a server that compresses for a client that asks it to. Any well-known type
// reads too: the tests above answer a JSON string.
func TestADryRunsJSONReplyIsDecoded(t *testing.T) {
	descriptor := futureDryRunRequest(t)
	for name, answer := range map[string]http.HandlerFunc{
		"charset": func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json; charset=utf-8")
			_, _ = io.WriteString(w, `{"dryRun":true}`)
		},
		"unknown field": func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"dryRun":true,"addedLater":{"a":[1]}}`)
		},
		"leading whitespace": func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, "\n {\"dryRun\":true}")
		},
		"gzip when asked": func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			if !strings.Contains(r.Header.Get("Accept-Encoding"), "gzip") {
				_, _ = io.WriteString(w, `{"dryRun":true}`)
				return
			}
			w.Header().Set("Content-Encoding", "gzip")
			zipped := gzip.NewWriter(w)
			_, _ = io.WriteString(zipped, `{"dryRun":true}`)
			_ = zipped.Close()
		},
	} {
		t.Run(name, func(t *testing.T) {
			s := newDryRunServer(t)
			s.answer = answer
			options := append(s.factory.ConnectOptions(true), connect.WithResponseInitializer(func(_ connect.Spec, msg any) error {
				*msg.(*dynamicpb.Message) = *dynamicpb.NewMessage(descriptor)
				return nil
			}))
			client := connect.NewClient[dynamicpb.Message, dynamicpb.Message](s.factory.HTTP, s.url+dryRunProcedure, options...)
			resp, err := client.CallUnary(context.Background(), connect.NewRequest(dryRunMessage(descriptor, true)))
			if err != nil {
				t.Fatal(MapError(err))
			}
			if !resp.Msg.Get(descriptor.Fields().ByName("dry_run")).Bool() {
				t.Fatalf("reply %v was not decoded", resp.Msg)
			}
		})
	}
}

// A 400 naming an unknown field, in any body a backend or its gateway
// writes, is a final refusal of the dry run that applied nothing. Another
// 400, and the same one to a request that is no dry run, read as before.
func TestAnUnknownFieldRefusesTheDryRun(t *testing.T) {
	answer := func(contentType, body string) http.HandlerFunc {
		return func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", contentType)
			w.WriteHeader(http.StatusBadRequest)
			_, _ = io.WriteString(w, body)
		}
	}
	const prefix = "the backend did not accept the dry run, and nothing was applied: "
	connectBody := `{"code":"invalid_argument","message":"unmarshal message: unknown field \"dryRun\""}`
	descriptor := futureDryRunRequest(t)
	for name, tc := range map[string]struct {
		dryRun  bool
		answer  http.HandlerFunc
		message string
	}{
		"connect":           {true, answer("application/json", connectBody), prefix + `unmarshal message: unknown field "dryRun"`},
		"problem":           {true, answer("application/problem+json", `{"status":400,"title":"Bad Request","detail":"unknown field \"dryRun\""}`), prefix + `unknown field "dryRun"`},
		"another refusal":   {true, answer("application/json", `{"code":"invalid_argument","message":"order_id is required"}`), "order_id is required"},
		"without a dry run": {false, answer("application/json", connectBody), `unmarshal message: unknown field "dryRun"`},
	} {
		t.Run(name, func(t *testing.T) {
			s := newDryRunServer(t)
			s.answer = tc.answer
			_, err := s.call(dryRunMessage(descriptor, tc.dryRun), true)
			var refused *sdkerrors.ValidationError
			if !errors.As(err, &refused) {
				t.Fatalf("err %T %v, want a ValidationError", err, err)
			}
			if refused.Msg != tc.message || refused.Status != http.StatusBadRequest || refused.Code != "invalid_argument" {
				t.Fatalf("refusal %q, HTTP %d, code %q; want %q", refused.Msg, refused.Status, refused.Code, tc.message)
			}
			if sdkerrors.IsRetryable(err) || sdkerrors.MutationOutcomeUnknown(err) {
				t.Fatal("want a definite, final refusal")
			}
			if s.requests != 1 {
				t.Fatalf("sent %d requests, want 1", s.requests)
			}
		})
	}
}

// A service refusal whose message happens to speak of an unknown field is no
// refusal of the dry run: it keeps its own code and message.
func TestATriggerPatchRefusalOfADryRunKeepsItsCode(t *testing.T) {
	const message = "The trigger modification names an unknown field."
	s := newDryRunServer(t)
	s.answer = func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		// The detail is an orders.v1.ErrorDetail with code 260.
		_, _ = io.WriteString(w, `{"code":"invalid_argument","message":"`+message+`","details":[{"type":"orders.v1.ErrorDetail","value":"CIQC"}]}`)
	}
	_, err := s.call(dryRunMessage(futureDryRunRequest(t), true), true)
	var refused *sdkerrors.APIError
	if !errors.As(err, &refused) {
		t.Fatalf("err %T %v, want an APIError", err, err)
	}
	if refused.Code != "ERROR_CODE_TRIGGER_PATCH_FIELD_UNKNOWN" || refused.Msg != message || refused.Status != http.StatusBadRequest {
		t.Fatalf("refusal %q, HTTP %d, code %q; want its own code and message", refused.Msg, refused.Status, refused.Code)
	}
}
