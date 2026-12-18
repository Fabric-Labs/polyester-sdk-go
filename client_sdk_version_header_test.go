package polyester

import (
	"context"
	"errors"
	"net/http"
	"reflect"
	"strings"
	"sync"
	"testing"

	sdkerrors "github.com/Fabric-Labs/polyester-sdk-go/errors"
	"github.com/Fabric-Labs/polyester-sdk-go/gen/system/v1/systemv1connect"
	"github.com/Fabric-Labs/polyester-sdk-go/internal/hardening"
	"github.com/Fabric-Labs/polyester-sdk-go/models"
	"github.com/Fabric-Labs/polyester-sdk-go/useragent"
)

// sdkHeaderServer serves the system service, records the SDK headers of
// every request, and answers with Polyester-SDK-Latest set to latest when
// it is not empty.
type sdkHeaderServer struct {
	mu      sync.Mutex
	sdk     []string
	agents  []string
	latest  string
	baseURL string
}

func newSDKHeaderServer(t *testing.T, latest string) *sdkHeaderServer {
	t.Helper()
	s := &sdkHeaderServer{latest: latest}
	mux := http.NewServeMux()
	path, handler := systemv1connect.NewSystemServiceHandler(&fakeSystem{})
	mux.Handle(path, handler)
	srv := hardening.NewTestServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		s.sdk = append(s.sdk, r.Header.Get("Polyester-SDK"))
		s.agents = append(s.agents, r.Header.Get("User-Agent"))
		s.mu.Unlock()
		if s.latest != "" {
			w.Header().Set("Polyester-SDK-Latest", s.latest)
		}
		mux.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	s.baseURL = srv.URL
	return s
}

func (s *sdkHeaderServer) client(t *testing.T, cfg Config) *Client {
	t.Helper()
	cfg.APIURL = s.baseURL
	cfg.SkipCatalogHydration = true
	client, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = client.Close() })
	return client
}

var servedVersion = models.ServerVersion{
	Version:     "0.10.0-12-g4e21a2f09670",
	Commit:      "4e21a2f0967068fc944f5229eead01985df301b9",
	Environment: "staging-eu",
	SDKs:        []models.SDKVersion{},
}

func getVersions(t *testing.T, client *Client, n int) {
	t.Helper()
	for range n {
		got, err := client.GetVersion(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		// The header never changes the answer.
		if !reflect.DeepEqual(got, servedVersion) {
			t.Fatalf("GetVersion = %+v, want %+v", got, servedVersion)
		}
	}
}

func TestEveryConnectRequestNamesTheSDK(t *testing.T) {
	hardening.CaptureUpdateWarnings(t)
	server := newSDKHeaderServer(t, "")
	getVersions(t, server.client(t, Config{}), 2)
	server.mu.Lock()
	defer server.mu.Unlock()
	if len(server.sdk) != 2 {
		t.Fatalf("%d requests", len(server.sdk))
	}
	for i, sdk := range server.sdk {
		if !strings.HasPrefix(sdk, "go/") || sdk != "go/"+useragent.Version() {
			t.Fatalf("request %d: Polyester-SDK %q", i, sdk)
		}
		// The SDK's own identity, never connect-go's default: the edge
		// refuses default library User-Agents.
		if agent := server.agents[i]; !strings.HasPrefix(agent, "polyester-sdk-go") || agent != useragent.String() {
			t.Fatalf("request %d: User-Agent %q, want %q", i, agent, useragent.String())
		}
	}
}

// The SDK has no User-Agent setting of its own; a Transport in
// Config.HTTPClient sees each request after the SDK has named itself, so one
// that sets a User-Agent of its own still sends it.
func TestAUserAgentTheCallersTransportSetsIsSent(t *testing.T) {
	hardening.CaptureUpdateWarnings(t)
	server := newSDKHeaderServer(t, "")
	transport := roundTripperFunc(func(r *http.Request) (*http.Response, error) {
		r = r.Clone(r.Context())
		r.Header.Set("User-Agent", "example-app/1.0")
		return http.DefaultTransport.RoundTrip(r)
	})
	getVersions(t, server.client(t, Config{HTTPClient: &http.Client{Transport: transport}}), 1)
	server.mu.Lock()
	defer server.mu.Unlock()
	if len(server.agents) != 1 || server.agents[0] != "example-app/1.0" {
		t.Fatalf("User-Agents %q, want the transport's", server.agents)
	}
}

func TestAnOutdatedSDKWarnsOncePerProcess(t *testing.T) {
	warnings := hardening.CaptureUpdateWarnings(t)
	server := newSDKHeaderServer(t, "v9.9.9")
	getVersions(t, server.client(t, Config{}), 5)
	// A second client in the same process stays quiet too.
	getVersions(t, server.client(t, Config{}), 3)
	want := "polyester-sdk " + useragent.Version() + " is outdated: v9.9.9 is available. " +
		"Update with: go get github.com/Fabric-Labs/polyester-sdk-go@v9.9.9"
	if got := warnings(); len(got) != 1 || got[0] != want {
		t.Fatalf("warnings %q, want one %q", got, want)
	}
}

func TestNoUpdateWarningWithoutTheHeader(t *testing.T) {
	warnings := hardening.CaptureUpdateWarnings(t)
	getVersions(t, newSDKHeaderServer(t, "").client(t, Config{}), 3)
	if got := warnings(); len(got) != 0 {
		t.Fatalf("warnings %q", got)
	}
}

func TestTheEnvironmentTurnsTheUpdateWarningOff(t *testing.T) {
	for _, value := range []string{"1", "true", "TRUE"} {
		t.Run(value, func(t *testing.T) {
			warnings := hardening.CaptureUpdateWarnings(t)
			t.Setenv(useragent.NoUpdateWarningEnv, value)
			getVersions(t, newSDKHeaderServer(t, "v9.9.9").client(t, Config{}), 3)
			if got := warnings(); len(got) != 0 {
				t.Fatalf("warnings %q", got)
			}
		})
	}
}

func TestDisableUpdateWarningKeepsTheProcessWarningForOtherClients(t *testing.T) {
	warnings := hardening.CaptureUpdateWarnings(t)
	server := newSDKHeaderServer(t, "v9.9.9")
	getVersions(t, server.client(t, Config{DisableUpdateWarning: true}), 3)
	if got := warnings(); len(got) != 0 {
		t.Fatalf("a client with DisableUpdateWarning warned: %q", got)
	}
	// Its answers did not use up the process's warning.
	getVersions(t, server.client(t, Config{}), 1)
	if got := warnings(); len(got) != 1 {
		t.Fatalf("warnings %q, want one", got)
	}
}

func TestAnUnquotableLatestHeaderIsIgnored(t *testing.T) {
	for name, value := range map[string]string{
		"spaces":      "v9 9 9",
		"too long":    "v" + strings.Repeat("9", 64),
		"a tab":       "v9.9.9\tx",
		"non ASCII":   "v9.9.9é",
		"the current": useragent.Version(),
	} {
		t.Run(name, func(t *testing.T) {
			warnings := hardening.CaptureUpdateWarnings(t)
			getVersions(t, newSDKHeaderServer(t, value).client(t, Config{}), 2)
			if got := warnings(); len(got) != 0 {
				t.Fatalf("warnings %q", got)
			}
		})
	}
}

const upgradeMessage = "polyester-sdk-go v0.1.0 is no longer supported on this environment: upgrade to v0.36.0 or later"

func refusedVersion(t *testing.T, handler http.Handler) error {
	t.Helper()
	hardening.CaptureUpdateWarnings(t)
	srv := hardening.NewTestServer(handler)
	t.Cleanup(srv.Close)
	client, err := New(Config{APIURL: srv.URL, SkipCatalogHydration: true})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = client.Close() })
	_, err = client.GetVersion(context.Background())
	if err == nil {
		t.Fatal("the refusal was not returned")
	}
	return err
}

// An environment that no longer accepts this SDK refuses it as an API error
// whose code and message reach the caller as the server wrote them.
func TestAnUnsupportedSDKRefusalOverRESTKeepsItsCodeAndMessage(t *testing.T) {
	err := refusedVersion(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/problem+json")
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"status":400,"code":"SDK_VERSION_UNSUPPORTED","detail":"` + upgradeMessage + `"}`))
	}))
	var apiErr *sdkerrors.APIError
	if !errors.As(err, &apiErr) {
		t.Fatalf("want *errors.APIError, got %T %v", err, err)
	}
	if apiErr.Code != "SDK_VERSION_UNSUPPORTED" || apiErr.Msg != upgradeMessage || apiErr.Status != http.StatusBadRequest {
		t.Fatalf("code %q, status %d, message %q", apiErr.Code, apiErr.Status, apiErr.Msg)
	}
}

// The refusal as devnet answers it over ConnectRPC: failed_precondition with
// a RequestErrorDetail whose code is SDK_VERSION_UNSUPPORTED.
const devnetUnsupportedMessage = "this SDK version is no longer supported in this environment, upgrade to 0.34.0-devnet.20261216071307 or later"

// Over ConnectRPC the refusal's RequestErrorDetail names it: the error is the
// same *errors.APIError as over REST, with the code SDK_VERSION_UNSUPPORTED
// and the server's message.
func TestAnUnsupportedSDKRefusalOverConnectReadsAsItsCode(t *testing.T) {
	err := refusedVersion(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"code":"failed_precondition","message":"` + devnetUnsupportedMessage + `","details":[{"type":"polyester.api.v1.RequestErrorDetail","value":"CAI","debug":{"code":"SDK_VERSION_UNSUPPORTED"}}]}`))
	}))
	var apiErr *sdkerrors.APIError
	if !errors.As(err, &apiErr) {
		t.Fatalf("want *errors.APIError, got %T %v", err, err)
	}
	if apiErr.Code != "SDK_VERSION_UNSUPPORTED" || apiErr.Msg != devnetUnsupportedMessage {
		t.Fatalf("code %q, message %q", apiErr.Code, apiErr.Msg)
	}
}

// Over ConnectRPC the refusal is failed_precondition: the error reads as the
// server's message, unchanged.
func TestAnUnsupportedSDKRefusalOverConnectKeepsItsMessage(t *testing.T) {
	err := refusedVersion(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"code":"failed_precondition","message":"` + upgradeMessage + `"}`))
	}))
	if err.Error() != upgradeMessage {
		t.Fatalf("error %T %q, want the server's message", err, err.Error())
	}
}
