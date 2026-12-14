package realtime

import (
	"context"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Fabric-Labs/polyester-sdk-go/internal/hardening"
	"github.com/Fabric-Labs/polyester-sdk-go/internal/wsconn"
)

// outdatedServer accepts the realtime WebSocket, answering its handshake
// with Polyester-SDK-Latest, counts the handshakes, and keeps the SDK header
// of the last one.
func outdatedServer(t *testing.T) (string, *atomic.Int32, *atomic.Value) {
	t.Helper()
	var handshakes atomic.Int32
	var sdk atomic.Value
	upgrader := wsconn.Upgrader{Subprotocols: []string{centrifugoProtobufSubprotocol}}
	srv := hardening.NewTestServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sdk.Store(r.Header.Get("Polyester-SDK"))
		conn, err := upgrader.Upgrade(w, r, http.Header{"Polyester-Sdk-Latest": {"v9.9.9"}})
		handshakes.Add(1)
		if err != nil {
			return
		}
		defer func() { _ = conn.Close() }()
		for {
			if _, _, err := conn.ReadMessage(); err != nil {
				return
			}
		}
	}))
	t.Cleanup(srv.Close)
	return "ws" + strings.TrimPrefix(srv.URL, "http"), &handshakes, &sdk
}

// subscribeUntilHandshake subscribes to a public channel until the server
// saw a handshake.
func subscribeUntilHandshake(t *testing.T, client *Client, handshakes *atomic.Int32) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	go func() {
		sub, _ := SubscribeProto(ctx, client, "public:spot:trades:1", func(data []byte) ([]byte, error) { return data, nil })
		if sub != nil {
			sub.Close()
		}
	}()
	hardening.WaitUntil(t, func() bool { return handshakes.Load() > 0 }, 5*time.Second)
}

func TestRealtimeHandshakesNameTheSDKAndWarnOnce(t *testing.T) {
	warnings := hardening.CaptureUpdateWarnings(t)
	url, handshakes, sdk := outdatedServer(t)
	client := NewClient(url, "http://127.0.0.1:1", nil, nil, 200)
	t.Cleanup(client.Close)
	subscribeUntilHandshake(t, client, handshakes)
	if got, _ := sdk.Load().(string); !strings.HasPrefix(got, "go/") {
		t.Fatalf("Polyester-SDK %q", got)
	}
	hardening.WaitUntil(t, func() bool { return len(warnings()) == 1 }, 5*time.Second)
}

func TestARealtimeClientWithoutTheUpdateWarningStaysQuiet(t *testing.T) {
	warnings := hardening.CaptureUpdateWarnings(t)
	url, handshakes, _ := outdatedServer(t)
	client := NewClient(url, "http://127.0.0.1:1", nil, nil, 200)
	client.DisableUpdateWarning()
	t.Cleanup(client.Close)
	subscribeUntilHandshake(t, client, handshakes)
	// The handshake's answer has been read by the time the subscription
	// sends anything; give it a moment past the handshake.
	time.Sleep(100 * time.Millisecond)
	if got := warnings(); len(got) != 0 {
		t.Fatalf("warnings %q", got)
	}
}
