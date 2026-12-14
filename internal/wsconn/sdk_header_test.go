package wsconn_test

import (
	"context"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Fabric-Labs/polyester-sdk-go/internal/hardening"
	"github.com/Fabric-Labs/polyester-sdk-go/internal/wsconn"
	"github.com/Fabric-Labs/polyester-sdk-go/useragent"
)

// handshakeServer accepts WebSocket handshakes, records their SDK headers,
// and answers with Polyester-SDK-Latest set to latest when it is not empty.
func handshakeServer(t *testing.T, latest string) (string, func() []http.Header) {
	t.Helper()
	var mu sync.Mutex
	var seen []http.Header
	srv := hardening.NewTestServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		seen = append(seen, r.Header.Clone())
		mu.Unlock()
		answer := http.Header{}
		if latest != "" {
			answer.Set("Polyester-SDK-Latest", latest)
		}
		conn, err := wsconn.Upgrader{}.Upgrade(w, r, answer)
		if err != nil {
			return
		}
		_ = conn.Close()
	}))
	t.Cleanup(srv.Close)
	return "ws" + strings.TrimPrefix(srv.URL, "http"), func() []http.Header {
		mu.Lock()
		defer mu.Unlock()
		return append([]http.Header(nil), seen...)
	}
}

func dial(t *testing.T, url string, opts wsconn.DialOptions) {
	t.Helper()
	opts.HandshakeTimeout = 5 * time.Second
	conn, _, err := wsconn.Dial(context.Background(), url, opts)
	if err != nil {
		t.Fatal(err)
	}
	_ = conn.Close()
}

func TestEveryHandshakeNamesTheSDK(t *testing.T) {
	hardening.CaptureUpdateWarnings(t)
	url, seen := handshakeServer(t, "")
	dial(t, url, wsconn.DialOptions{})
	// A caller's own headers are kept, its User-Agent included, and the
	// SDK's added to them.
	dial(t, url, wsconn.DialOptions{Header: http.Header{"X-Probe": {"1"}, "User-Agent": {"mine"}}})
	got := seen()
	if len(got) != 2 {
		t.Fatalf("%d handshakes", len(got))
	}
	for i, header := range got {
		if header.Get("Polyester-SDK") != "go/"+useragent.Version() {
			t.Fatalf("handshake %d: Polyester-SDK %q", i, header.Get("Polyester-SDK"))
		}
	}
	// The User-Agent is what it was: net/http's default when the caller
	// sets none, never the SDK's.
	if agent := got[0].Get("User-Agent"); agent == "" || strings.HasPrefix(agent, "polyester-sdk-go") {
		t.Fatalf("handshake 0: User-Agent %q, want net/http's default", agent)
	}
	if got[1].Get("X-Probe") != "1" || got[1].Get("User-Agent") != "mine" {
		t.Fatalf("the caller's headers were changed: %v", got[1])
	}
}

func TestAHandshakeAnswerWarnsOncePerProcess(t *testing.T) {
	warnings := hardening.CaptureUpdateWarnings(t)
	url, _ := handshakeServer(t, "v9.9.9")
	for range 4 {
		dial(t, url, wsconn.DialOptions{})
	}
	if got := warnings(); len(got) != 1 || !strings.Contains(got[0], "is outdated: v9.9.9 is available") {
		t.Fatalf("warnings %q, want one", got)
	}
}

func TestNoUpdateWarningLeavesTheHandshakeAnswerUnread(t *testing.T) {
	warnings := hardening.CaptureUpdateWarnings(t)
	url, _ := handshakeServer(t, "v9.9.9")
	dial(t, url, wsconn.DialOptions{NoUpdateWarning: true})
	if got := warnings(); len(got) != 0 {
		t.Fatalf("warnings %q", got)
	}
	plain, _ := handshakeServer(t, "")
	dial(t, plain, wsconn.DialOptions{})
	if got := warnings(); len(got) != 0 {
		t.Fatalf("warnings without the header: %q", got)
	}
}
