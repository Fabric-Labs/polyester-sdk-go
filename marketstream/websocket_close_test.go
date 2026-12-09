package marketstream

import (
	"bytes"
	"errors"
	"strings"
	"testing"
	"time"

	sdkerrors "github.com/Fabric-Labs/polyester-sdk-go/errors"
	"github.com/Fabric-Labs/polyester-sdk-go/internal/wsconn"
)

// stopped waits for c to stop and returns its terminal error.
func stopped(t *testing.T, c *Client) error {
	t.Helper()
	select {
	case <-c.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("client did not stop")
	}
	return c.Err()
}

// A server's close frame ends the connection with its code: without
// AutoReconnect it is the terminal error, a RealtimeError whose CloseCode is
// the server's, such as 1013 (try again later).
func TestServerCloseCodeIsTheTerminalErrorsCloseCode(t *testing.T) {
	fs := newFakeServer(t)
	off := false
	c := dialTest(t, fs, func(cfg *Config) { cfg.AutoReconnect = &off })
	sc := fs.accept(t)
	_ = sc.ws.WriteClose(wsconn.CloseTryAgainLater, "at capacity", time.Now().Add(time.Second))
	err := stopped(t, c)
	var realtimeErr *sdkerrors.RealtimeError
	if !errors.As(err, &realtimeErr) || realtimeErr.CloseCode != wsconn.CloseTryAgainLater {
		t.Fatalf("terminal error %v, want a RealtimeError with CloseCode 1013", err)
	}
	if want := "market stream closed by the server: websocket: close 1013: at capacity"; realtimeErr.Msg != want {
		t.Fatalf("message %q, want %q", realtimeErr.Msg, want)
	}
}

// A server message longer than the stream's 4 MiB limit ends the
// connection, and without AutoReconnect the client, with the read limit as
// its terminal error.
func TestMessageOverTheLimitEndsTheConnection(t *testing.T) {
	fs := newFakeServer(t)
	off := false
	c := dialTest(t, fs, func(cfg *Config) { cfg.AutoReconnect = &off })
	sc := fs.accept(t)
	// The client may refuse the frame from its header and drop the
	// connection before the server has written all of it.
	_ = sc.ws.WriteMessage(wsconn.BinaryMessage, bytes.Repeat([]byte{0}, maxMessageBytes+1))
	if err := stopped(t, c); err == nil || !strings.Contains(err.Error(), "read limit exceeded") {
		t.Fatalf("terminal error %v, want the read limit", err)
	}
	select {
	case <-sc.end:
	case <-time.After(5 * time.Second):
		t.Fatal("the server's connection did not end")
	}
}
