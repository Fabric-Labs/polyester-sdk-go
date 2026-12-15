package useragent

import "net/http"

// RoundTripper sets the Polyester User-Agent and SDKHeader when the request
// does not already have them, and notes LatestHeader on every answer (see
// NoteResponse) unless NoUpdateWarning is set. Wrap the default transport so
// Connect, realtime token, and any other callers sharing the SDK http.Client
// inherit the identity. A Connect call arrives with connect-go's own
// User-Agent already set, which this keeps: the SDK's Connect clients replace
// it with an interceptor (see transport.Factory.ConnectOptions).
type RoundTripper struct {
	Base http.RoundTripper
	// NoUpdateWarning leaves LatestHeader unread on the answers.
	NoUpdateWarning bool
}

// RoundTrip implements http.RoundTripper.
func (t RoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	base := t.Base
	if base == nil {
		base = http.DefaultTransport
	}
	if req.Header.Get(Header) == "" || req.Header.Get(SDKHeader) == "" {
		// Clone before mutating so we do not race callers that reuse *http.Request.
		clone := req.Clone(req.Context())
		SetHeaders(clone.Header)
		req = clone
	}
	resp, err := base.RoundTrip(req)
	if resp != nil && !t.NoUpdateWarning {
		NoteResponse(resp.Header)
	}
	return resp, err
}

// WrapClient ensures client uses a RoundTripper that injects User-Agent and
// SDKHeader and notes LatestHeader. The returned client may share the same
// Timeout/Jar/CheckRedirect settings.
func WrapClient(client *http.Client) *http.Client {
	return Wrap(client, false)
}

// Wrap is WrapClient, with the update warning left off when noUpdateWarning
// is set.
func Wrap(client *http.Client, noUpdateWarning bool) *http.Client {
	if client == nil {
		client = &http.Client{}
	}
	if existing, ok := client.Transport.(RoundTripper); ok && existing.NoUpdateWarning == noUpdateWarning {
		return client
	}
	wrapped := *client
	if existing, ok := client.Transport.(RoundTripper); ok {
		existing.NoUpdateWarning = noUpdateWarning
		wrapped.Transport = existing
		return &wrapped
	}
	wrapped.Transport = RoundTripper{Base: client.Transport, NoUpdateWarning: noUpdateWarning}
	return &wrapped
}
