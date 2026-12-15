package polyester

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/Fabric-Labs/polyester-sdk-go/internal/hardening"
	"github.com/Fabric-Labs/polyester-sdk-go/internal/wsconn"
	"github.com/Fabric-Labs/polyester-sdk-go/marketstream"
)

// MarketStream connects to the environment's WebSocket host at the market
// stream's path, without credentials, and Close closes it.
func TestMarketStreamUsesTheClientsWebSocketHostAndClosesWithIt(t *testing.T) {
	paths := make(chan string, 4)
	auth := make(chan string, 4)
	upgrader := wsconn.Upgrader{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		paths <- r.URL.Path
		auth <- r.Header.Get("Authorization")
		ws, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer func() { _ = ws.Close() }()
		for {
			if _, _, err := ws.ReadMessage(); err != nil {
				return
			}
		}
	}))
	defer srv.Close()

	client, err := New(Config{APIURL: srv.URL, WSURL: "ws" + strings.TrimPrefix(srv.URL, "http"), SkipCatalogHydration: true})
	if err != nil {
		t.Fatal(err)
	}
	stream, err := client.MarketStream(context.Background(), marketstream.Config{})
	if err != nil {
		t.Fatal(err)
	}
	if got := <-paths; got != marketstream.Path {
		t.Fatalf("connected to %q, want %q", got, marketstream.Path)
	}
	if got := <-auth; got != "" {
		t.Fatalf("sent Authorization %q to a public stream", got)
	}
	_ = client.Close()
	select {
	case <-stream.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("Close left the market stream open")
	}
	if _, err := client.MarketStream(context.Background(), marketstream.Config{}); !errors.Is(err, marketstream.ErrClosed) {
		t.Fatalf("MarketStream after Close: %v", err)
	}
}

// proxiedHTTPClient is an HTTP client whose Transport sends every request
// through proxy.
func proxiedHTTPClient(t *testing.T, proxy *hardening.RecordingServer) *http.Client {
	t.Helper()
	proxyURL, err := url.Parse(proxy.URL)
	if err != nil {
		t.Fatal(err)
	}
	return &http.Client{Transport: &http.Transport{Proxy: http.ProxyURL(proxyURL)}}
}

// MarketStream does its handshake with Config.HTTPClient when
// marketstream.Config sets no HTTP client, as the realtime streams do, and
// with marketstream.Config.HTTPClient when it sets one. Nothing listens on
// the client's own URLs, so a handshake that skipped the proxy reaches
// nothing, and the test proxy refuses every upgrade.
func TestMarketStreamHandshakeUsesTheConfigHTTPClient(t *testing.T) {
	const handshake = "127.0.0.1:1" + marketstream.Path
	dial := func(t *testing.T, client *Client, cfg marketstream.Config) {
		t.Helper()
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		stream, err := client.MarketStream(ctx, cfg)
		if err == nil {
			stream.Close()
			t.Fatal("the market stream connected through a proxy that refuses every upgrade")
		}
		t.Logf("market stream: %v", err)
	}

	t.Run("inherited", func(t *testing.T) {
		proxy := hardening.SpawnRecordingServer(t)
		client := newProxyTestClient(t, Config{
			APIURL:     "http://127.0.0.1:1",
			WSURL:      "ws://127.0.0.1:1",
			HTTPClient: proxiedHTTPClient(t, proxy),
		})
		dial(t, client, marketstream.Config{})
		if !proxy.WaitForUpgrade(handshake, 5*time.Second) {
			t.Fatal("the market stream handshake did not go through Config.HTTPClient's proxy")
		}
	})
	t.Run("its own", func(t *testing.T) {
		clientProxy := hardening.SpawnRecordingServer(t)
		streamProxy := hardening.SpawnRecordingServer(t)
		client := newProxyTestClient(t, Config{
			APIURL:     "http://127.0.0.1:1",
			WSURL:      "ws://127.0.0.1:1",
			HTTPClient: proxiedHTTPClient(t, clientProxy),
		})
		dial(t, client, marketstream.Config{HTTPClient: proxiedHTTPClient(t, streamProxy)})
		if !streamProxy.WaitForUpgrade(handshake, 5*time.Second) {
			t.Fatal("the market stream handshake did not go through marketstream.Config.HTTPClient's proxy")
		}
		if got := clientProxy.Upgrades(); len(got) != 0 {
			t.Fatalf("Config.HTTPClient's proxy saw %q, though marketstream.Config.HTTPClient was set", got)
		}
	})
}
