package transport

import (
	"context"
	"crypto/ed25519"
	"encoding/hex"
	stderrors "errors"
	"io"
	"net/http"
	"sync"
	"testing"
	"time"

	"connectrpc.com/connect"
	"github.com/Fabric-Labs/polyester-sdk-go/auth"
	"github.com/Fabric-Labs/polyester-sdk-go/connectx"
	sdkerrors "github.com/Fabric-Labs/polyester-sdk-go/errors"
	marketdatav1 "github.com/Fabric-Labs/polyester-sdk-go/gen/marketdata/v1"
	"github.com/Fabric-Labs/polyester-sdk-go/gen/marketdata/v1/marketdatav1connect"
	strategiesv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/strategies/v1"
	"github.com/Fabric-Labs/polyester-sdk-go/gen/strategies/v1/strategiesv1connect"
	"github.com/Fabric-Labs/polyester-sdk-go/internal/hardening"
	"google.golang.org/protobuf/proto"
)

// seenRequest is what the test server received.
type seenRequest struct {
	method, path, query string
	header              http.Header
	body                []byte
}

// recordingServer answers every request with reply's bytes and records it.
func recordingServer(t *testing.T, reply proto.Message) (string, func() []seenRequest) {
	t.Helper()
	var mu sync.Mutex
	var seen []seenRequest
	srv := hardening.NewTestServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		seen = append(seen, seenRequest{r.Method, r.URL.Path, r.URL.RawQuery, r.Header.Clone(), body})
		mu.Unlock()
		out, _ := proto.Marshal(reply)
		w.Header().Set("Content-Type", "application/proto")
		w.Header().Set("Connect-Protocol-Version", connectx.ProtocolVersion)
		_, _ = w.Write(out)
	}))
	t.Cleanup(srv.Close)
	return srv.URL, func() []seenRequest {
		mu.Lock()
		defer mu.Unlock()
		return append([]seenRequest(nil), seen...)
	}
}

func signedFactory(t *testing.T, url string) (*Factory, ed25519.PublicKey) {
	t.Helper()
	public, private, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	return NewFactory(Config{APIURL: url, Timeout: 2 * time.Second, WireFormat: connectx.WireBinary}, testCredentials(t, "ak_test", private), nil), public
}

// A signed call is signed as POST: an authenticated client built with
// connect.WithHTTPGet() is refused before anything is sent, with the SDK's
// validation error, instead of reaching the API with a signature that can't
// verify.
func TestASignedConnectGETIsRefusedBeforeSending(t *testing.T) {
	url, seen := recordingServer(t, &strategiesv1.GetStrategyResponse{})
	factory, _ := signedFactory(t, url)
	opts := append(factory.ConnectOptions(true), connect.WithHTTPGet())
	client := strategiesv1connect.NewStrategiesServiceClient(factory.HTTP, factory.Config.APIURL, opts...)
	_, err := client.GetStrategy(context.Background(), connect.NewRequest(&strategiesv1.GetStrategyRequest{}))
	mapped := MapError(err)
	var validation *sdkerrors.ValidationError
	if !stderrors.As(mapped, &validation) ||
		validation.Code != "ERROR_CODE_INVALID_REQUEST" ||
		validation.Msg != "signed calls are sent as POST: remove connect.WithHTTPGet() from authenticated clients" {
		t.Fatalf("err = %T %v, want the signed GET refusal", mapped, mapped)
	}
	if sdkerrors.IsRetryable(mapped) || sdkerrors.MutationOutcomeUnknown(mapped) {
		t.Fatalf("the refusal must be final: %v", mapped)
	}
	if got := seen(); len(got) != 0 {
		t.Fatalf("sent %d requests, want none: %+v", len(got), got)
	}
}

// The same call over POST is sent and signed as before.
func TestASignedConnectPOSTIsSignedAsBefore(t *testing.T) {
	url, seen := recordingServer(t, &strategiesv1.GetStrategyResponse{})
	factory, public := signedFactory(t, url)
	client := strategiesv1connect.NewStrategiesServiceClient(factory.HTTP, factory.Config.APIURL, factory.ConnectOptions(true)...)
	if _, err := client.GetStrategy(context.Background(), connect.NewRequest(&strategiesv1.GetStrategyRequest{})); err != nil {
		t.Fatal(err)
	}
	got := seen()
	if len(got) != 1 || got[0].method != http.MethodPost {
		t.Fatalf("requests %+v, want one POST", got)
	}
	r := got[0]
	canonical, err := auth.CanonicalSigningString(r.header.Get("X-API-TIMESTAMP"), r.method, auth.RequestURL(url, r.path), r.body)
	if err != nil {
		t.Fatal(err)
	}
	signature, err := hex.DecodeString(r.header.Get("X-API-SIGNATURE"))
	if err != nil || !ed25519.Verify(public, []byte(canonical), signature) {
		t.Fatalf("the POST's signature does not verify over its method, URL and body")
	}
}

// An unsigned call, such as a public market data read, still goes out as GET.
func TestAnUnsignedConnectGETIsSent(t *testing.T) {
	url, seen := recordingServer(t, &marketdatav1.ListAssetInfoResponse{})
	factory, _ := signedFactory(t, url)
	opts := append(factory.ConnectOptions(false), connect.WithHTTPGet())
	client := marketdatav1connect.NewMarketDataServiceClient(factory.HTTP, factory.Config.APIURL, opts...)
	if _, err := client.ListAssetInfo(context.Background(), connect.NewRequest(&marketdatav1.ListAssetInfoRequest{})); err != nil {
		t.Fatal(err)
	}
	got := seen()
	if len(got) != 1 || got[0].method != http.MethodGet || got[0].header.Get("X-API-SIGNATURE") != "" {
		t.Fatalf("requests %+v, want one unsigned GET", got)
	}
}
