package realtime

import (
	"context"
	"net/http"
	"net/url"
	"testing"
	"time"

	"github.com/Fabric-Labs/polyester-sdk-go/internal/hardening"
	"github.com/Fabric-Labs/polyester-sdk-go/publicid"
)

// The HTTP client NewClient is given does the WebSocket handshakes too: a
// Centrifugo subscription's and the private order stream's go through the
// proxy its Transport names. The hosts do not resolve, so a handshake that
// skipped the proxy reaches nothing.
func TestHandshakesUseTheClientsHTTPClientProxy(t *testing.T) {
	proxy := hardening.SpawnRecordingServer(t)
	proxyURL, err := url.Parse(proxy.URL)
	if err != nil {
		t.Fatal(err)
	}
	httpClient := &http.Client{Transport: &http.Transport{Proxy: http.ProxyURL(proxyURL)}}
	c := NewClient("ws://ws.invalid", "http://api.invalid", testCreds(t), httpClient, 16)
	t.Cleanup(c.Close)

	t.Run("subscription", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		sub, err := SubscribeProto(ctx, c, "public:spot:market:trades:1:proto", func(b []byte) ([]byte, error) { return b, nil })
		if err == nil {
			sub.Close()
		}
		if !proxy.WaitForUpgrade("ws.invalid/connection/websocket", 5*time.Second) {
			t.Fatal("the subscription's handshake did not go through the client's proxy")
		}
	})
	t.Run("order stream", func(t *testing.T) {
		sub, err := c.SubscribeOrders(context.Background(), publicid.Format(publicid.Account, 42))
		if err != nil {
			t.Fatal(err)
		}
		defer sub.Close()
		if !proxy.WaitForUpgrade("api.invalid/v1/ws/private", 5*time.Second) {
			t.Fatal("the order stream's handshake did not go through the client's proxy")
		}
	})
}
