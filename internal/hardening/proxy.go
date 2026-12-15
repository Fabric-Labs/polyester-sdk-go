package hardening

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// RecordingProxy is an HTTP forward proxy for plaintext requests that
// reaches no server: it answers the realtime token requests itself and
// refuses every WebSocket upgrade with 502, recording the host and path of
// each upgrade it was asked for. A request that is not addressed to a proxy
// gets 400.
type RecordingProxy struct {
	*httptest.Server
	upgrades chan string
}

// SpawnRecordingProxy starts a RecordingProxy; the test closes it.
func SpawnRecordingProxy(t testing.TB) *RecordingProxy {
	t.Helper()
	p := &RecordingProxy{upgrades: make(chan string, 64)}
	p.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Host == "" {
			http.Error(w, "not a proxy request", http.StatusBadRequest)
			return
		}
		if strings.EqualFold(r.Header.Get("Upgrade"), "websocket") {
			select {
			case p.upgrades <- r.URL.Host + r.URL.Path:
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
func (p *RecordingProxy) WaitForUpgrade(hostPath string, timeout time.Duration) bool {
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
func (p *RecordingProxy) Upgrades() []string {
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
