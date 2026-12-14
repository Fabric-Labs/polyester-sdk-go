package useragent_test

import (
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/Fabric-Labs/polyester-sdk-go/internal/hardening"
	"github.com/Fabric-Labs/polyester-sdk-go/useragent"
)

func TestStringIsPolyesterIdentity(t *testing.T) {
	ua := useragent.String()
	if !strings.HasPrefix(ua, "polyester-sdk-go") {
		t.Fatalf("user-agent=%q", ua)
	}
	if strings.Contains(ua, "Go-http-client") {
		t.Fatalf("must not use Go default user-agent: %q", ua)
	}
}

func TestRoundTripperSetsUserAgent(t *testing.T) {
	var got string
	server := hardening.NewTestServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r.Header.Get("User-Agent")
		w.WriteHeader(http.StatusNoContent)
	}))
	t.Cleanup(server.Close)

	client := useragent.WrapClient(&http.Client{})
	resp, err := client.Get(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	_ = resp.Body.Close()
	if got != useragent.String() {
		t.Fatalf("user-agent=%q want %q", got, useragent.String())
	}
}

func TestIsCloudflareBrowserBan(t *testing.T) {
	body := `<!DOCTYPE html><title>Attention Required! | Cloudflare</title>error code: 1010`
	if !useragent.IsCloudflareBrowserBan(body) {
		t.Fatal("expected cloudflare 1010 detection")
	}
	if useragent.IsCloudflareBrowserBan(`{"code":"permission_denied"}`) {
		t.Fatal("did not expect false positive")
	}
}

// roundTrip sends one request through useragent.Wrap(client, noWarning) to a
// server answering with Polyester-SDK-Latest set to latest, and returns the
// request's headers as the server saw them.
func roundTrip(t *testing.T, noWarning bool, latest string, header http.Header) http.Header {
	t.Helper()
	var seen http.Header
	srv := hardening.NewTestServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = r.Header.Clone()
		if latest != "" {
			w.Header().Set(useragent.LatestHeader, latest)
		}
		_, _ = io.WriteString(w, "answer")
	}))
	t.Cleanup(srv.Close)
	req, err := http.NewRequest(http.MethodGet, srv.URL, nil)
	if err != nil {
		t.Fatal(err)
	}
	for name, values := range header {
		req.Header[name] = values
	}
	resp, err := useragent.Wrap(&http.Client{}, noWarning).Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, _ := io.ReadAll(resp.Body)
	// The header never changes the answer.
	if string(body) != "answer" || resp.Header.Get(useragent.LatestHeader) != latest {
		t.Fatalf("answer %q, header %q", body, resp.Header.Get(useragent.LatestHeader))
	}
	return seen
}

func TestRoundTripperNamesTheSDKAndKeepsTheCallersHeaders(t *testing.T) {
	hardening.CaptureUpdateWarnings(t)
	seen := roundTrip(t, false, "", nil)
	if seen.Get(useragent.SDKHeader) != useragent.SDK() || seen.Get("User-Agent") != useragent.String() {
		t.Fatalf("Polyester-SDK %q, User-Agent %q", seen.Get(useragent.SDKHeader), seen.Get("User-Agent"))
	}
	if !strings.HasPrefix(useragent.SDK(), "go/") || useragent.SDK() != "go/"+useragent.Version() {
		t.Fatalf("SDK() = %q", useragent.SDK())
	}
	// A header the caller set is kept.
	seen = roundTrip(t, false, "", http.Header{"User-Agent": {"mine"}, "Polyester-Sdk": {"go/mine"}})
	if seen.Get("User-Agent") != "mine" || seen.Get(useragent.SDKHeader) != "go/mine" {
		t.Fatalf("Polyester-SDK %q, User-Agent %q", seen.Get(useragent.SDKHeader), seen.Get("User-Agent"))
	}
}

func TestRoundTripperWarnsOnceAndOnlyWhenAllowed(t *testing.T) {
	warnings := hardening.CaptureUpdateWarnings(t)
	roundTrip(t, true, "v9.9.9", nil)
	if got := warnings(); len(got) != 0 {
		t.Fatalf("a wrapper without the warning warned: %q", got)
	}
	for range 3 {
		roundTrip(t, false, "v9.9.9", nil)
	}
	if got := warnings(); len(got) != 1 {
		t.Fatalf("warnings %q, want one", got)
	}
}

func TestWrapSetsTheWarningOfAnAlreadyWrappedClient(t *testing.T) {
	quiet := useragent.Wrap(&http.Client{}, true)
	if rt, ok := quiet.Transport.(useragent.RoundTripper); !ok || !rt.NoUpdateWarning {
		t.Fatalf("transport %#v", quiet.Transport)
	}
	if again := useragent.Wrap(quiet, true); again != quiet {
		t.Fatal("rewrapped a client already wrapped the same way")
	}
	loud := useragent.Wrap(quiet, false)
	if rt, ok := loud.Transport.(useragent.RoundTripper); !ok || rt.NoUpdateWarning {
		t.Fatalf("transport %#v", loud.Transport)
	}
	if _, nested := loud.Transport.(useragent.RoundTripper).Base.(useragent.RoundTripper); nested {
		t.Fatal("Wrap nested a second RoundTripper")
	}
}
