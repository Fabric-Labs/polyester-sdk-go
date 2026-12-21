package transport

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"

	"connectrpc.com/connect"

	sdkerrors "github.com/Fabric-Labs/polyester-sdk-go/errors"
	orderv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/orders/v1"
	"github.com/Fabric-Labs/polyester-sdk-go/gen/orders/v1/ordersv1connect"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// A call that gets no complete HTTP answer returns *errors.TransportError,
// with the client's failure as its cause; *errors.ServerError is for an HTTP
// error answer only.
func TestNoCompleteAnswerIsATransportError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Header.Get("X-Case") {
		case "cut":
			// A success answer whose body stops short of its length.
			w.Header().Set("Content-Type", "application/proto")
			w.Header().Set("Content-Length", "100")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte{0x0a})
			conn, _, err := w.(http.Hijacker).Hijack()
			if err == nil {
				_ = conn.Close()
			}
		default:
			w.WriteHeader(http.StatusServiceUnavailable)
		}
	}))
	t.Cleanup(srv.Close)
	closed, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	refusedURL := "http://" + closed.Addr().String()
	_ = closed.Close()
	lost := roundTripFunc(func(*http.Request) (*http.Response, error) { return nil, io.ErrUnexpectedEOF })

	create := func(t *testing.T, url string, rt http.RoundTripper, name string) error {
		t.Helper()
		factory := NewFactory(Config{APIURL: url}, nil, &http.Client{Transport: rt})
		client := ordersv1connect.NewOrdersServiceClient(factory.HTTP, url, factory.ConnectOptions(false)...)
		req := connect.NewRequest(&orderv1.CreateOrderRequest{})
		req.Header().Set("X-Case", name)
		_, err := client.CreateOrder(context.Background(), req)
		return MapError(err)
	}
	for name, tc := range map[string]struct {
		url   string
		rt    http.RoundTripper
		cause error
	}{
		"connection refused":     {refusedURL, http.DefaultTransport, nil},
		"response lost":          {srv.URL, lost, io.ErrUnexpectedEOF},
		"success body cut short": {srv.URL, http.DefaultTransport, io.ErrUnexpectedEOF},
	} {
		t.Run(name, func(t *testing.T) {
			err := create(t, tc.url, tc.rt, map[string]string{"success body cut short": "cut"}[name])
			var transportErr *sdkerrors.TransportError
			if !errors.As(err, &transportErr) {
				t.Fatalf("err = %T %v, want *errors.TransportError", err, err)
			}
			var serverErr *sdkerrors.ServerError
			if errors.As(err, &serverErr) {
				t.Fatalf("err = %v is a *errors.ServerError", err)
			}
			if transportErr.Status != 0 {
				t.Fatalf("Status = %d, want 0", transportErr.Status)
			}
			if tc.cause != nil && !errors.Is(err, tc.cause) {
				t.Fatalf("errors.Is(%v, %v) = false", err, tc.cause)
			}
			if sdkerrors.IsRetryable(err) || !sdkerrors.MutationOutcomeUnknown(err) {
				t.Fatalf("IsRetryable = %v, MutationOutcomeUnknown = %v", sdkerrors.IsRetryable(err), sdkerrors.MutationOutcomeUnknown(err))
			}
		})
	}
	t.Run("HTTP error answer", func(t *testing.T) {
		err := create(t, srv.URL, http.DefaultTransport, "503")
		var serverErr *sdkerrors.ServerError
		if !errors.As(err, &serverErr) || serverErr.Status != http.StatusServiceUnavailable {
			t.Fatalf("err = %T %v, want *errors.ServerError with status 503", err, err)
		}
	})
}
