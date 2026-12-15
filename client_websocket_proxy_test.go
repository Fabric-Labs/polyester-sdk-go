package polyester

import (
	"context"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Fabric-Labs/polyester-sdk-go/auth"
	"github.com/Fabric-Labs/polyester-sdk-go/codecs"
	"github.com/Fabric-Labs/polyester-sdk-go/internal/hardening"
	"github.com/Fabric-Labs/polyester-sdk-go/realtime"
)

// newProxyTestClient is a client with one spot pair and a default account,
// on cfg's URLs or environment.
func newProxyTestClient(t *testing.T, cfg Config) *Client {
	t.Helper()
	account := codecs.FormatID(42)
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
	timeout := time.After(10 * time.Second)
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
	proxy := hardening.SpawnRecordingProxy(t)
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

// envProxyChild runs TestRealtimeHandshakesUseTheEnvironmentProxy's
// subscriptions in a process of its own, whose environment names the proxy:
// http.ProxyFromEnvironment reads the environment once per process.
const envProxyChild = "POLYESTER_SDK_TEST_ENV_PROXY_CHILD"

// Without Config.HTTPClient the WebSocket handshakes use the environment's
// proxy (HTTP_PROXY here), except to a host NO_PROXY names. The hosts are
// not loopback ones, which the environment's proxy never serves, and do not
// resolve, so a handshake that skipped the proxy reaches nothing.
func TestRealtimeHandshakesUseTheEnvironmentProxy(t *testing.T) {
	if os.Getenv(envProxyChild) == "1" {
		runEnvProxyChild(t)
		return
	}
	proxy := hardening.SpawnRecordingProxy(t)
	wantProxied := []string{"ws.invalid/connection/websocket", "api.invalid/v1/ws/private"}
	for _, tc := range []struct {
		name    string
		noProxy string
		want    []string
	}{
		{name: "proxied", want: wantProxied},
		{name: "NO_PROXY", noProxy: "api.invalid,ws.invalid"},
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
			cmd.Env = append(cmd.Env, envProxyChild+"=1", "HTTP_PROXY="+proxy.URL, "NO_PROXY="+tc.noProxy)
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("child: %v\n%s", err, out)
			}
			got := proxy.Upgrades()
			for _, want := range tc.want {
				if !slices.Contains(got, want) {
					t.Errorf("no handshake to %s went through the environment's proxy; the proxy saw %q", want, got)
				}
			}
			if len(tc.want) == 0 && len(got) != 0 {
				t.Errorf("handshakes to NO_PROXY hosts went through the proxy: %q", got)
			}
		})
	}
}

func runEnvProxyChild(t *testing.T) {
	params := plaintextVPCParams(true)
	params.APIURL = "http://api.invalid"
	params.WebsocketURL = "ws://ws.invalid"
	env, err := CreateEnvironment(params)
	if err != nil {
		t.Fatal(err)
	}
	client := newProxyTestClient(t, Config{Environment: &env})
	subscribeTradesOnce(t, client)
	subscribeOrdersUntilError(t, client)
}
