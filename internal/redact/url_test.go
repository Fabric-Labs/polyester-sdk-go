package redact

import (
	"errors"
	"fmt"
	"net/url"
	"strings"
	"sync"
	"testing"
)

const fakePassword = "fake-password-marker"

// unparsableURL is a variable so static checks don't reject the bad literal.
var unparsableURL = "http://fake-user:" + fakePassword + "@127.0.0.1:notaport"

// URL keeps only the scheme, host and port: a hosted RPC provider's key is in
// the path, and the userinfo, query and fragment can carry one too.
func TestURLKeepsOnlySchemeHostAndPort(t *testing.T) {
	for raw, want := range map[string]string{
		"https://api.example.test":                                   "https://api.example.test",
		"https://api.example.test/v1":                                "https://api.example.test",
		"https://rpc.example.test/v2/" + fakePassword:                "https://rpc.example.test",
		"https://rpc.example.test:8443/v2/" + fakePassword:           "https://rpc.example.test:8443",
		"http://[::1]:8545/v2/" + fakePassword:                       "http://[::1]:8545",
		"https://fake-user:" + fakePassword + "@api.example.test/v1": "https://api.example.test",
		"wss://fake-user@ws.example.test/connection?x=1":             "wss://ws.example.test",
		"https://api.example.test/v1?token=fake-token#fake-fragment": "https://api.example.test",
		"https://api.example.test/v1?":                               "https://api.example.test",
		"http://fake-user:" + fakePassword + "@127.0.0.1:notaport":   InvalidURL,
		"fake-user:" + fakePassword + "@api.example.test":            InvalidURL,
		"mailto:fake-user:" + fakePassword + "@example.test":         InvalidURL,
		"rpc.example.test/v2/" + fakePassword:                        InvalidURL,
	} {
		if got := URL(raw); got != want {
			t.Errorf("URL(%q) = %q, want %q", raw, got, want)
		}
	}
}

// Message reduces the URL of a transport's *url.Error to its scheme, host and
// port wherever the text quotes it, a path key included.
func TestMessageKeepsOnlyTheTransportURLsSchemeHostAndPort(t *testing.T) {
	for _, raw := range []string{
		"https://rpc.example.test:8443/v2/" + fakePassword,
		"https://rpc.example.test:8443/rpc?apikey=" + fakePassword,
		"https://fake-user:" + fakePassword + "@rpc.example.test:8443/rpc",
		"https://rpc.example.test:8443/rpc#" + fakePassword,
	} {
		err := fmt.Errorf("unavailable: %w", &url.Error{Op: "Post", URL: raw, Err: errors.New("connection refused")})
		got := Message(err.Error(), err)
		if got != `unavailable: Post "https://rpc.example.test:8443": connection refused` {
			t.Errorf("Message(%q) = %q", raw, got)
		}
	}
}

// Text keeps the path of a URL an answer quotes, such as a problem's type,
// and drops its userinfo, query and fragment.
func TestTextKeepsTheQuotedURLsPath(t *testing.T) {
	got := Text("see https://fake-user:" + fakePassword + "@docs.example.test/problems/limit?token=" + fakePassword + " now")
	if got != "see https://docs.example.test/problems/limit now" {
		t.Errorf("Text = %q", got)
	}
}

func TestURLErrorRedactsParseErrors(t *testing.T) {
	_, err := url.Parse(unparsableURL)
	if err == nil || !strings.Contains(err.Error(), fakePassword) {
		t.Fatalf("precondition: the parser should quote the URL: %v", err)
	}
	redacted := URLError(err)
	if strings.Contains(redacted.Error(), fakePassword) || !strings.Contains(redacted.Error(), "invalid port") {
		t.Fatalf("URLError = %q", redacted)
	}
	other := errors.New("dial tcp: connection refused")
	if URLError(other) != other {
		t.Fatal("URLError must return other errors unchanged")
	}
}

// net/http quotes a redirect Location that does not parse in the text of the
// error it wraps in a *url.Error; URLError replaces that cause and the URL.
func TestURLErrorReplacesLocationParseFailure(t *testing.T) {
	location := unparsableURL + "/next?token=fake-token"
	_, parseErr := url.Parse(location)
	err := &url.Error{
		Op:  "Get",
		URL: "https://api.example.test/v1?token=fake-token",
		Err: errors.New(`failed to parse Location header "` + location + `": ` + parseErr.Error()),
	}
	redacted := URLError(err)
	for _, secret := range []string{fakePassword, "fake-user", "fake-token", location} {
		if strings.Contains(redacted.Error(), secret) {
			t.Fatalf("URLError = %q exposes %q", redacted, secret)
		}
	}
	if want := `Get "https://api.example.test": redirect Location is not a valid URL`; redacted.Error() != want {
		t.Fatalf("URLError = %q, want %q", redacted, want)
	}
}

// Message rewrites an outer error's copy of a *url.Error's text.
func TestMessageRedactsCopiedURLErrorText(t *testing.T) {
	inner := &url.Error{Op: "Post", URL: "https://fake-user:" + fakePassword + "@api.example.test/v1?token=fake-token", Err: errors.New("stopped")}
	outer := fmt.Errorf("unavailable: %w", inner)
	got := Message(outer.Error(), outer)
	if strings.Contains(got, fakePassword) || strings.Contains(got, "fake-token") || got != `unavailable: Post "https://api.example.test": stopped` {
		t.Fatalf("Message = %q", got)
	}
	other := errors.New("plain")
	if Message("plain", other) != "plain" {
		t.Fatal("Message must leave text without a *url.Error unchanged")
	}
}

// Registrations that share a secret are counted: the secret stays redacted
// until every one is released, and each release is applied at most once,
// also when registrations are made and released concurrently.
func TestRegisterCountsSharedSecretsConcurrently(t *testing.T) {
	const secret = "registry-shared-secret-R9"
	line := "saw " + secret
	keep := Register(secret)
	var wg sync.WaitGroup
	for range 32 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			release := Register(secret, "abc")
			release()
			release()
		}()
	}
	wg.Wait()
	if got := Text(line); got != "saw "+SecretPlaceholder {
		t.Fatalf("held secret not redacted: %s", got)
	}
	keep()
	if got := Text(line); got != line {
		t.Fatalf("released secret still redacted: %s", got)
	}
}
