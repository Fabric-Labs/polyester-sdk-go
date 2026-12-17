package polyester

import (
	"context"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"connectrpc.com/connect"
	systemv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/system/v1"
	"github.com/Fabric-Labs/polyester-sdk-go/gen/system/v1/systemv1connect"
	"github.com/Fabric-Labs/polyester-sdk-go/internal/hardening"
	"github.com/Fabric-Labs/polyester-sdk-go/models"
	"github.com/Fabric-Labs/polyester-sdk-go/useragent"
)

type sdkListSystem struct {
	systemv1connect.UnimplementedSystemServiceHandler
	reply *systemv1.GetVersionResponse
}

func (s sdkListSystem) GetVersion(context.Context, *connect.Request[systemv1.GetVersionRequest]) (*connect.Response[systemv1.GetVersionResponse], error) {
	return connect.NewResponse(s.reply), nil
}

func getVersionFrom(t *testing.T, reply *systemv1.GetVersionResponse) models.ServerVersion {
	t.Helper()
	mux := http.NewServeMux()
	path, handler := systemv1connect.NewSystemServiceHandler(sdkListSystem{reply: reply})
	mux.Handle(path, handler)
	srv := hardening.NewTestServer(mux)
	t.Cleanup(srv.Close)
	client, err := New(Config{APIURL: srv.URL, SkipCatalogHydration: true})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = client.Close() })
	got, err := client.GetVersion(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return got
}

// GetVersion reads every SDK entry the environment checks, in the order the
// server sends them, with an empty minimum or latest kept empty. The reply
// has the shape devnet answers with: python without a minimum, typescript
// with neither version.
func TestGetVersionReadsTheSDKList(t *testing.T) {
	got := getVersionFrom(t, &systemv1.GetVersionResponse{
		Version:     "0.94.10-9-ga61d0d5bcede",
		Commit:      "a61d0d5bcedef9934fda84bd0238d823aa136806",
		Environment: "devnet",
		Sdks: []*systemv1.SDKVersion{
			{Language: "go", Minimum: "v0.36.0", Latest: "v0.36.1"},
			{Language: "python", Latest: "0.35.0"},
			{Language: "rust", Minimum: "0.34.0", Latest: "0.34.1"},
			{Language: "typescript"},
		},
	})
	want := []models.SDKVersion{
		{Language: "go", Minimum: "v0.36.0", Latest: "v0.36.1"},
		{Language: "python", Latest: "0.35.0"},
		{Language: "rust", Minimum: "0.34.0", Latest: "0.34.1"},
		{Language: "typescript"},
	}
	if !reflect.DeepEqual(got.SDKs, want) {
		t.Fatalf("SDKs = %+v, want %+v", got.SDKs, want)
	}
	own, ok := got.ThisSDK()
	if !ok || own != want[0] {
		t.Fatalf("ThisSDK() = %+v, %v, want %+v, true", own, ok, want[0])
	}
}

func TestGetVersionReadsAnEmptySDKList(t *testing.T) {
	got := getVersionFrom(t, &systemv1.GetVersionResponse{Version: "1.2.3", Commit: strings.Repeat("a", 40), Environment: "local"})
	if len(got.SDKs) != 0 {
		t.Fatalf("SDKs = %+v, want none", got.SDKs)
	}
	if own, ok := got.ThisSDK(); ok {
		t.Fatalf("ThisSDK() = %+v, true, want false", own)
	}
}

// ThisSDK picks the entry of the language this SDK names in its
// Polyester-SDK header.
func TestThisSDKMatchesTheSDKHeaderLanguage(t *testing.T) {
	language, _, _ := strings.Cut(useragent.SDK(), "/")
	v := models.ServerVersion{SDKs: []models.SDKVersion{{Language: "python"}, {Language: language, Minimum: "v0.1.0"}}}
	if own, ok := v.ThisSDK(); !ok || own != (models.SDKVersion{Language: language, Minimum: "v0.1.0"}) {
		t.Fatalf("ThisSDK() = %+v, %v", own, ok)
	}
}
