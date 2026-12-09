package realtime

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	sdkerrors "github.com/Fabric-Labs/polyester-sdk-go/errors"
	"github.com/Fabric-Labs/polyester-sdk-go/internal/hardening"
)

// A signed token request answered with a redirect the client does not
// follow (no Location, or a status net/http never follows) is the refused
// redirect it is, as the Rust SDK reads it: its status and delay ride on the
// error, nothing in its body is read or quoted, its outcome is unknown and it
// is not retryable, since asking again gets the same redirect.
func TestTokenRedirectNotFollowedReadsNothingOfItsBody(t *testing.T) {
	const secret = "secret-redirect-body"
	for _, status := range []int{300, 301, 302, 303, 304, 305, 307, 308} {
		t.Run(strconv.Itoa(status), func(t *testing.T) {
			srv := hardening.NewTestServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Retry-After", "5")
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(status)
				_, _ = w.Write([]byte(`{"code":"failed_precondition","message":"` + secret + `"}`))
			}))
			t.Cleanup(srv.Close)
			_, err := fetchRTToken(context.Background(), &http.Client{Timeout: time.Second}, testCreds(t), srv.URL+"/v1/rt/token", "realtime connection token")
			var refused *sdkerrors.RedirectRefusedError
			if !errors.As(err, &refused) {
				t.Fatalf("%T %v, want *errors.RedirectRefusedError", err, err)
			}
			if refused.StatusCode != status || sdkerrors.AnswerStatus(err) != status {
				t.Errorf("status %d / %d, want %d", refused.StatusCode, sdkerrors.AnswerStatus(err), status)
			}
			if delay := sdkerrors.RetryAfter(err); delay == nil || *delay != 5 {
				t.Errorf("Retry-After %v, want 5", delay)
			}
			text := err.Error()
			if strings.Contains(text, secret) || !strings.Contains(text, "HTTP "+strconv.Itoa(status)) || strings.Contains(text, "origin, ;") {
				t.Errorf("message %q: want the status, no body and no empty origin", text)
			}
			if !sdkerrors.MutationOutcomeUnknown(err) || sdkerrors.IsRetryable(err) {
				t.Errorf("unknown=%v retryable=%v, want an unknown outcome that is not retryable",
					sdkerrors.MutationOutcomeUnknown(err), sdkerrors.IsRetryable(err))
			}
		})
	}
}
