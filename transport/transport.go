package transport

import (
	"context"
	"encoding/hex"
	"net/http"
	"strings"
	"sync/atomic"
	"time"

	"connectrpc.com/connect"
	"github.com/Fabric-Labs/polyester-sdk-go/auth"
	"github.com/Fabric-Labs/polyester-sdk-go/connectx"
	sdkerrors "github.com/Fabric-Labs/polyester-sdk-go/errors"
	"github.com/Fabric-Labs/polyester-sdk-go/internal/redact"
	"github.com/Fabric-Labs/polyester-sdk-go/useragent"
	"github.com/Fabric-Labs/polyester-sdk-go/wire"
)

// MaxConnectResponseBytes bounds decompressed unary Connect response messages.
const MaxConnectResponseBytes = 4 * 1024 * 1024

// Config holds HTTP and Connect client settings.
type Config struct {
	APIURL  string
	WSURL   string
	Timeout time.Duration
	// WireFormat encodes every Connect request but a dry run, which is
	// always JSON (see connectx.WireFormat).
	WireFormat connectx.WireFormat
	// RecvWindowMS is the receive window of every signed Connect request, in
	// milliseconds (1 to 60000); 0 sends no window and the server applies
	// 5000.
	RecvWindowMS int
	// DisableUpdateWarning leaves the answers' Polyester-SDK-Latest header
	// unread: no update warning comes from this client.
	DisableUpdateWarning bool
}

// WireFormatFromString parses a wire format name.
func WireFormatFromString(value string) connectx.WireFormat {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "json":
		return connectx.WireJSON
	default:
		return connectx.WireBinary
	}
}

// DefaultConfig returns devnet defaults.
func DefaultConfig() Config {
	return Config{
		APIURL:     "https://api.devnet.polyester.com",
		WSURL:      "wss://api.devnet.polyester.com",
		Timeout:    10 * time.Second,
		WireFormat: connectx.WireBinary,
	}
}

// Factory owns HTTP clients and Connect client options.
type Factory struct {
	Config          Config
	Credentials     *auth.Credentials
	HTTP            *http.Client
	authInterceptor *APIKeyInterceptor
	// base is the HTTP client HTTP wraps, as the caller supplied it.
	base *http.Client
	// releaseSecrets forgets the secrets registerClientSecrets registered.
	releaseSecrets func()
	// closed refuses every call once set; see RefuseCalls.
	closed atomic.Bool
}

// NewFactory builds a transport factory. Its HTTP client is a copy of
// httpClient, or a new one, that never follows a redirect of a request signed
// with an API key (see auth.RefuseSignedRedirects).
func NewFactory(cfg Config, creds *auth.Credentials, httpClient *http.Client) *Factory {
	if httpClient == nil {
		httpClient = &http.Client{Timeout: cfg.Timeout}
	}
	f := &Factory{
		Config:         cfg,
		Credentials:    creds,
		HTTP:           wrapHTTPClient(httpClient, cfg.DisableUpdateWarning),
		base:           httpClient,
		releaseSecrets: registerClientSecrets(cfg, creds, httpClient),
	}
	if creds != nil {
		f.authInterceptor = NewAPIKeyInterceptor(creds, cfg.APIURL, cfg.WireFormat)
		f.authInterceptor.RecvWindowMS = cfg.RecvWindowMS
	}
	return f
}

// registerClientSecrets has redact.Text remove the client's own secrets from
// every error: the userinfo of its API, WebSocket and proxy URLs, and its API
// private key. The returned function forgets them again.
func registerClientSecrets(cfg Config, creds *auth.Credentials, httpClient *http.Client) func() {
	secrets := append(redact.URLSecrets(cfg.APIURL), redact.URLSecrets(cfg.WSURL)...)
	if creds != nil {
		if key := creds.PrivateKey(); len(key) > 0 {
			secrets = append(secrets, hex.EncodeToString(key), hex.EncodeToString(key.Seed()))
		}
	}
	if pooled, ok := httpClient.Transport.(*http.Transport); ok && pooled.Proxy != nil {
		if req, err := http.NewRequest(http.MethodPost, cfg.APIURL, nil); err == nil {
			if proxy, err := pooled.Proxy(req); err == nil && proxy != nil {
				secrets = append(secrets, redact.URLSecrets(proxy.String())...)
			}
		}
	}
	return redact.Register(secrets...)
}

func wrapHTTPClient(client *http.Client, noUpdateWarning bool) *http.Client {
	recording := *client
	recording.Transport = dryRunReplyRoundTripper{base: signedGetRefusal{base: responseRefRoundTripper{base: unsentResendRoundTripper{base: client.Transport}}}}
	return wrapTimestampSkew(useragent.Wrap(auth.RefuseSignedRedirects(&recording), noUpdateWarning))
}

// FreshHTTP returns an HTTP client like HTTP whose requests open connections
// of their own, and a function that closes them once the caller is done. A
// read retried through it can't queue behind a connection that dropped or
// stalled: over HTTP/2 one connection carries every request to the host.
// When the supplied client's transport is not an *http.Transport, which
// can't be copied, it returns HTTP itself and a function that does nothing.
func (f *Factory) FreshHTTP() (*http.Client, func()) {
	roundTripper := f.base.Transport
	if roundTripper == nil {
		roundTripper = http.DefaultTransport
	}
	pooled, ok := roundTripper.(*http.Transport)
	if !ok {
		return f.HTTP, func() {}
	}
	fresh := pooled.Clone()
	client := *f.base
	client.Transport = fresh
	return wrapHTTPClient(&client, f.Config.DisableUpdateWarning), fresh.CloseIdleConnections
}

// ConnectOptions returns client options for generated Connect clients.
// Authenticated clients (authenticated true) are signed for POST and must not
// use connect.WithHTTPGet(), so a signed GET sent through HTTP is refused
// before it leaves.
//
// A request whose dry_run field is true is sent as JSON whatever
// Config.WireFormat says, its signature over the JSON body, so a backend
// that does not know the field refuses it instead of making the write. Build
// the client on the factory's HTTP client (HTTP or FreshHTTP), which such a
// call's JSON reply needs.
func (f *Factory) ConnectOptions(authenticated bool) []connect.ClientOption {
	// The closed guard is outermost, so a call on a closed client is neither
	// signed nor sent. The answer interceptor is next: every attempt inside it
	// records its answer, and the call's error carries the last one.
	opts := []connect.ClientOption{connect.WithReadMaxBytes(MaxConnectResponseBytes), connect.WithInterceptors(closedGuard{f}, answerInterceptor{}, userAgentInterceptor{}, dryRunInterceptor{f.Config.WireFormat})}
	if f.Config.WireFormat == connectx.WireJSON {
		opts = append(opts, connect.WithProtoJSON())
	} else {
		opts = append(opts, connect.WithCodec(dryRunCodec{}))
	}
	if authenticated && f.authInterceptor != nil {
		opts = append(opts, connect.WithInterceptors(f.authInterceptor))
	}
	return opts
}

// RequireCredentials returns credentials or an auth error.
func (f *Factory) RequireCredentials() (*auth.Credentials, error) {
	if f.Credentials == nil {
		return nil, &sdkerrors.AuthError{Msg: "This endpoint requires Polyester API-key credentials"}
	}
	return f.Credentials, nil
}

// MapError converts Connect errors to SDK errors.
func MapError(err error) error {
	return wire.MapConnectError(err)
}

// RefuseCalls makes every later call through a Connect client built with
// ConnectOptions, one built before included, return
// sdkerrors.ErrClientClosed before it is signed or sent.
func (f *Factory) RefuseCalls() {
	f.closed.Store(true)
}

// closedGuard refuses every call once its factory refuses calls.
type closedGuard struct{ factory *Factory }

func (g closedGuard) WrapUnary(next connect.UnaryFunc) connect.UnaryFunc {
	return func(ctx context.Context, req connect.AnyRequest) (connect.AnyResponse, error) {
		if g.factory.closed.Load() {
			return nil, sdkerrors.ErrClientClosed
		}
		return next(ctx, req)
	}
}

func (closedGuard) WrapStreamingClient(next connect.StreamingClientFunc) connect.StreamingClientFunc {
	return next
}

func (closedGuard) WrapStreamingHandler(next connect.StreamingHandlerFunc) connect.StreamingHandlerFunc {
	return next
}

// userAgentInterceptor names the SDK in every call's User-Agent. connect-go
// writes its own default (connect-go/<version>) into the request header
// before any interceptor runs, so the useragent.RoundTripper, which fills
// only an empty User-Agent, would never replace it.
type userAgentInterceptor struct{}

func (userAgentInterceptor) WrapUnary(next connect.UnaryFunc) connect.UnaryFunc {
	return func(ctx context.Context, req connect.AnyRequest) (connect.AnyResponse, error) {
		req.Header().Set(useragent.Header, useragent.String())
		return next(ctx, req)
	}
}

func (userAgentInterceptor) WrapStreamingClient(next connect.StreamingClientFunc) connect.StreamingClientFunc {
	return func(ctx context.Context, spec connect.Spec) connect.StreamingClientConn {
		conn := next(ctx, spec)
		// The header is sent with the first message, after this returns.
		conn.RequestHeader().Set(useragent.Header, useragent.String())
		return conn
	}
}

func (userAgentInterceptor) WrapStreamingHandler(next connect.StreamingHandlerFunc) connect.StreamingHandlerFunc {
	return next
}

// Close refuses every later call (see RefuseCalls) and forgets the client's
// secrets the factory registered for redaction. It leaves the HTTP client
// open: it may be caller-owned. It is idempotent.
func (f *Factory) Close() error {
	f.RefuseCalls()
	if f.releaseSecrets != nil {
		f.releaseSecrets()
	}
	return nil
}
