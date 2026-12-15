package polyester

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Fabric-Labs/polyester-sdk-go/auth"
	"github.com/Fabric-Labs/polyester-sdk-go/internal/hardening"
	"github.com/Fabric-Labs/polyester-sdk-go/publicid"
	"github.com/Fabric-Labs/polyester-sdk-go/realtime"
)

// newProxyTestClient is a client with one spot pair and a default account,
// on cfg's URLs or environment.
func newProxyTestClient(t *testing.T, cfg Config) *Client {
	t.Helper()
	account := publicid.Format(publicid.Account, 42)
	cfg.APIKeyID = "ak_proxy"
	cfg.APIPrivateKey = auth.GenerateEd25519Keypair().SecretKeyHex
	cfg.DefaultAccountID = &account
	cfg.SkipCatalogHydration = true
	client, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = client.Close() })
	if err := client.Catalogs.HydrateSpotConfig(map[string]any{"pairs": []any{
		map[string]any{"symbol": "BTC-USDT", "symbol_id": float64(1), "base_quantity_scale": float64(8), "quote_quantity_scale": float64(6)},
	}}); err != nil {
		t.Fatal(err)
	}
	return client
}

// subscribeTradesOnce subscribes to a pair's market trades and closes the
// subscription, which the test proxy refuses.
func subscribeTradesOnce(t *testing.T, client *Client) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	symbol := "BTC-USDT"
	sub, err := client.MarketData.SubscribeTrades(ctx, &symbol, nil)
	if err != nil {
		t.Logf("market trades: %v", err)
		return
	}
	sub.Close()
}

// subscribeOrdersUntilError subscribes to the default account's orders and
// waits for the stream's first error: a refused upgrade or a failed dial.
func subscribeOrdersUntilError(t *testing.T, client *Client) {
	t.Helper()
	sub, err := client.Orders.Subscribe(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer sub.Close()
	// Longer than a token request may take (Config.Timeout, 10s by default).
	timeout := time.After(30 * time.Second)
	for {
		select {
		case event, ok := <-sub.Messages():
			if !ok {
				return
			}
			if e, isErr := event.(realtime.OrderStreamError); isErr {
				t.Logf("orders: %v", e.Err)
				return
			}
		case <-timeout:
			t.Fatal("the order stream reported no error")
		}
	}
}

// The Centrifugo subscriptions and the private order stream do their
// WebSocket handshake with Config.HTTPClient: through the proxy its
// Transport names. Nothing listens on the client's own URLs, so a
// handshake that skipped the proxy reaches nothing.
func TestRealtimeHandshakesUseTheConfigHTTPClientProxy(t *testing.T) {
	proxy := hardening.SpawnRecordingServer(t)
	proxyURL, err := url.Parse(proxy.URL)
	if err != nil {
		t.Fatal(err)
	}
	client := newProxyTestClient(t, Config{
		APIURL:     "http://127.0.0.1:1",
		WSURL:      "ws://127.0.0.1:1",
		HTTPClient: &http.Client{Transport: &http.Transport{Proxy: http.ProxyURL(proxyURL)}},
	})

	t.Run("market trades", func(t *testing.T) {
		subscribeTradesOnce(t, client)
		if !proxy.WaitForUpgrade("127.0.0.1:1/connection/websocket", 5*time.Second) {
			t.Fatal("the market trades handshake did not go through Config.HTTPClient's proxy")
		}
	})
	t.Run("orders", func(t *testing.T) {
		subscribeOrdersUntilError(t, client)
		if !proxy.WaitForUpgrade("127.0.0.1:1/v1/ws/private", 5*time.Second) {
			t.Fatal("the private order stream handshake did not go through Config.HTTPClient's proxy")
		}
	})
}

// An application may have replaced http.DefaultTransport with a
// RoundTripper of its own, such as a tracing wrapper. A Config.HTTPClient
// without a Transport then does the WebSocket handshakes through that
// wrapper as it is. The wrapper here answers every request itself: the
// token requests, and each upgrade with 502. Not parallel: it replaces
// http.DefaultTransport.
func TestRealtimeHandshakesUseAWrappedDefaultTransport(t *testing.T) {
	base := http.DefaultTransport
	t.Cleanup(func() { http.DefaultTransport = base })
	upgrades := make(chan string, 16)
	http.DefaultTransport = roundTripperFunc(func(r *http.Request) (*http.Response, error) {
		answer := func(status int, body string) *http.Response {
			return &http.Response{
				StatusCode: status,
				Header:     http.Header{"Content-Type": {"application/json"}},
				Body:       io.NopCloser(strings.NewReader(body)),
				Request:    r,
			}
		}
		if strings.EqualFold(r.Header.Get("Upgrade"), "websocket") {
			select {
			case upgrades <- r.URL.Path:
			default:
			}
			return answer(http.StatusBadGateway, ""), nil
		}
		if r.URL.Path == "/v1/rt/token" || r.URL.Path == "/v1/rt/subscribe" {
			return answer(http.StatusOK, `{"token":"wrapped"}`), nil
		}
		return answer(http.StatusNotFound, ""), nil
	})
	client := newProxyTestClient(t, Config{
		APIURL:     "http://127.0.0.1:1",
		WSURL:      "ws://127.0.0.1:1",
		HTTPClient: &http.Client{Timeout: 5 * time.Second},
	})
	wait := func(path string) bool {
		deadline := time.After(5 * time.Second)
		for {
			select {
			case got := <-upgrades:
				if got == path {
					return true
				}
			case <-deadline:
				return false
			}
		}
	}

	t.Run("market trades", func(t *testing.T) {
		subscribeTradesOnce(t, client)
		if !wait("/connection/websocket") {
			t.Fatal("the market trades handshake did not go through the wrapped default transport")
		}
	})
	t.Run("orders", func(t *testing.T) {
		subscribeOrdersUntilError(t, client)
		if !wait("/v1/ws/private") {
			t.Fatal("the private order stream handshake did not go through the wrapped default transport")
		}
	})
}

type roundTripperFunc func(*http.Request) (*http.Response, error)

func (f roundTripperFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// envProxyChild runs TestRealtimeHandshakesUseTheEnvironmentProxy's
// subscriptions in a process of its own, whose environment names the proxy:
// http.ProxyFromEnvironment reads the environment once per process.
// envProxyDirectPort is the port of the server a direct connection reaches.
const (
	envProxyChild      = "POLYESTER_SDK_TEST_ENV_PROXY_CHILD"
	envProxyDirectPort = "POLYESTER_SDK_TEST_ENV_PROXY_DIRECT_PORT"
)

// Without Config.HTTPClient the WebSocket handshakes use the environment's
// proxy (HTTP_PROXY here), and connect directly to a host NO_PROXY names.
// The hosts are not loopback ones, which the environment's proxy never
// serves. In the child they resolve, without DNS, to a local server that a
// direct connection reaches, so each case tells which way every handshake
// went: through the proxy, or directly, and never the other way.
func TestRealtimeHandshakesUseTheEnvironmentProxy(t *testing.T) {
	if os.Getenv(envProxyChild) == "1" {
		runEnvProxyChild(t)
		return
	}
	proxy := hardening.SpawnRecordingServer(t)
	direct := hardening.SpawnRecordingServer(t)
	_, port, err := net.SplitHostPort(direct.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	handshakes := []string{"ws.invalid:" + port + "/connection/websocket", "api.invalid:" + port + "/v1/ws/private"}
	for _, tc := range []struct {
		name     string
		noProxy  string
		via, not *hardening.RecordingServer
		way      string
	}{
		{name: "proxied", via: proxy, not: direct, way: "through the environment's proxy"},
		{name: "NO_PROXY", noProxy: "api.invalid,ws.invalid", via: direct, not: proxy, way: "directly"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cmd := exec.Command(os.Args[0], "-test.run=^TestRealtimeHandshakesUseTheEnvironmentProxy$", "-test.count=1", "-test.v")
			for _, kv := range os.Environ() {
				name, _, _ := strings.Cut(kv, "=")
				switch strings.ToUpper(name) {
				case "HTTP_PROXY", "HTTPS_PROXY", "NO_PROXY", "REQUEST_METHOD":
					continue
				}
				cmd.Env = append(cmd.Env, kv)
			}
			cmd.Env = append(cmd.Env, envProxyChild+"=1", envProxyDirectPort+"="+port, "HTTP_PROXY="+proxy.URL, "NO_PROXY="+tc.noProxy)
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("child: %v\n%s", err, out)
			}
			got := tc.via.Upgrades()
			for _, want := range handshakes {
				if !slices.Contains(got, want) {
					t.Errorf("no handshake to %s went %s; saw %q", want, tc.way, got)
				}
			}
			if other := tc.not.Upgrades(); len(other) != 0 {
				t.Errorf("handshakes that should have gone %s went the other way: %q", tc.way, other)
			}
		})
	}
}

func runEnvProxyChild(t *testing.T) {
	port := os.Getenv(envProxyDirectPort)
	hardening.MapHostsToLoopback(t, "api.invalid", "ws.invalid")
	params := plaintextVPCParams(true)
	params.APIURL = "http://api.invalid:" + port
	params.WebsocketURL = "ws://ws.invalid:" + port
	env, err := CreateEnvironment(params)
	if err != nil {
		t.Fatal(err)
	}
	client := newProxyTestClient(t, Config{Environment: &env})
	subscribeTradesOnce(t, client)
	subscribeOrdersUntilError(t, client)
}
