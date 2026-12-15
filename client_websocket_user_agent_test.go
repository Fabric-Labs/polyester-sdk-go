package polyester

import (
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/Fabric-Labs/polyester-sdk-go/internal/hardening"
	"github.com/Fabric-Labs/polyester-sdk-go/useragent"
)

// handshakeAgents serves the client's API and WebSocket hosts at the
// returned URL: it answers the realtime token requests, refuses every
// upgrade with 502, and reports each upgrade's path and User-Agent on the
// returned channel.
func handshakeAgents(t *testing.T) (string, chan [2]string) {
	t.Helper()
	upgrades := make(chan [2]string, 64)
	srv := hardening.NewTestServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.EqualFold(r.Header.Get("Upgrade"), "websocket") {
			select {
			case upgrades <- [2]string{r.URL.Path, r.Header.Get("User-Agent")}:
			default:
			}
			http.Error(w, "upgrade refused by the test server", http.StatusBadGateway)
			return
		}
		switch r.URL.Path {
		case "/v1/rt/token", "/v1/rt/subscribe":
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"token":"recorded"}`)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return srv.URL, upgrades
}

// waitForAgent waits for an upgrade to path and returns its User-Agent.
func waitForAgent(t *testing.T, upgrades chan [2]string, path string) string {
	t.Helper()
	deadline := time.After(5 * time.Second)
	for {
		select {
		case got := <-upgrades:
			if got[0] == path {
				return got[1]
			}
		case <-deadline:
			t.Fatalf("no handshake to %s", path)
			return ""
		}
	}
}

// The Centrifugo subscriptions and the private order stream name the SDK in
// their handshake's User-Agent, as the market stream does: the edge refuses
// default library User-Agents. A Transport in Config.HTTPClient sees the
// handshake after the SDK has named itself, so one that sets a User-Agent of
// its own still sends it.
func TestRealtimeHandshakesSendTheSDKUserAgent(t *testing.T) {
	setAgent := roundTripperFunc(func(r *http.Request) (*http.Response, error) {
		r = r.Clone(r.Context())
		r.Header.Set("User-Agent", "example-app/1.0")
		return http.DefaultTransport.RoundTrip(r)
	})
	for _, tc := range []struct {
		name       string
		httpClient *http.Client
		want       string
	}{
		// useragent.String() is polyester-sdk-go[/version].
		{name: "the SDK's", want: useragent.String()},
		{name: "the caller's transport", httpClient: &http.Client{Transport: setAgent}, want: "example-app/1.0"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			apiURL, upgrades := handshakeAgents(t)
			client := newProxyTestClient(t, Config{
				APIURL:     apiURL,
				WSURL:      "ws" + strings.TrimPrefix(apiURL, "http"),
				HTTPClient: tc.httpClient,
			})

			subscribeTradesOnce(t, client)
			if got := waitForAgent(t, upgrades, "/connection/websocket"); got != tc.want {
				t.Errorf("market trades handshake: User-Agent %q, want %q", got, tc.want)
			}
			subscribeOrdersUntilError(t, client)
			if got := waitForAgent(t, upgrades, "/v1/ws/private"); got != tc.want {
				t.Errorf("private order stream handshake: User-Agent %q, want %q", got, tc.want)
			}
		})
	}
}
