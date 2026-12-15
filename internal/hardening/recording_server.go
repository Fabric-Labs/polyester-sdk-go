package hardening

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// RecordingServer stands for the API and WebSocket hosts, reached directly
// or as an HTTP forward proxy for plaintext requests, and reaches no other
// server: it answers the realtime token requests itself and refuses every
// WebSocket upgrade with 502, recording the host and path of each upgrade
// it was asked for.
type RecordingServer struct {
	*httptest.Server
	upgrades chan string
}

// SpawnRecordingServer starts a RecordingServer; the test closes it.
func SpawnRecordingServer(t testing.TB) *RecordingServer {
	t.Helper()
	p := &RecordingServer{upgrades: make(chan string, 64)}
	p.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.EqualFold(r.Header.Get("Upgrade"), "websocket") {
			// A proxy request names its host in its URL, a direct one in
			// its Host header.
			host := r.URL.Host
			if host == "" {
				host = r.Host
			}
			select {
			case p.upgrades <- host + r.URL.Path:
			default:
			}
			http.Error(w, "upgrade refused by the test proxy", http.StatusBadGateway)
			return
		}
		switch r.URL.Path {
		case "/v1/rt/token", "/v1/rt/subscribe":
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"token":"proxied"}`)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(p.Close)
	return p
}

// WaitForUpgrade waits up to timeout for an upgrade request to hostPath
// ("host:port/path"), skipping others, and reports whether one came.
func (p *RecordingServer) WaitForUpgrade(hostPath string, timeout time.Duration) bool {
	deadline := time.After(timeout)
	for {
		select {
		case got := <-p.upgrades:
			if got == hostPath {
				return true
			}
		case <-deadline:
			return false
		}
	}
}

// Upgrades returns the upgrade requests recorded and not yet read.
func (p *RecordingServer) Upgrades() []string {
	var got []string
	for {
		select {
		case u := <-p.upgrades:
			got = append(got, u)
		default:
			return got
		}
	}
}
