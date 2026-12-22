package services

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/Fabric-Labs/polyester-sdk-go/auth"
	sdkerrors "github.com/Fabric-Labs/polyester-sdk-go/errors"
)

// sentWrite is one write as a backend received it.
type sentWrite struct {
	method, path, contentType string
	timestamp, signature      string
	body                      []byte
}

// signedBy reports whether the write's signature is public's over the body
// that was sent.
func (w sentWrite) signedBy(t *testing.T, public ed25519.PublicKey) bool {
	t.Helper()
	// The signed URL is the path alone, whatever the host.
	canonical, err := auth.CanonicalSigningString(w.timestamp, w.method, auth.RequestURL("http://api.test", w.path), w.body)
	if err != nil {
		t.Fatal(err)
	}
	signature, err := hex.DecodeString(w.signature)
	if err != nil {
		t.Fatal(err)
	}
	return ed25519.Verify(public, []byte(canonical), signature)
}

// writeRecorder records every write before next answers it.
type writeRecorder struct {
	next http.Handler
	mu   sync.Mutex
	sent []sentWrite
}

func (r *writeRecorder) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	body, err := io.ReadAll(req.Body)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	req.Body = io.NopCloser(bytes.NewReader(body))
	r.mu.Lock()
	r.sent = append(r.sent, sentWrite{
		method: req.Method, path: req.URL.Path, contentType: req.Header.Get("Content-Type"),
		timestamp: req.Header.Get("X-API-TIMESTAMP"), signature: req.Header.Get("X-API-SIGNATURE"), body: body,
	})
	r.mu.Unlock()
	r.next.ServeHTTP(w, req)
}

// take returns the writes received since the last take.
func (r *writeRecorder) take() []sentWrite {
	r.mu.Lock()
	defer r.mu.Unlock()
	sent := r.sent
	r.sent = nil
	return sent
}

// A dry run is sent as JSON, signed over the JSON body, whatever the
// configured wire format; the same write without it keeps the format.
func TestADryRunIsSentAsJSONWhateverTheWireFormat(t *testing.T) {
	for wire, contentType := range map[string]string{"": "application/proto", "binary": "application/proto", "json": "application/json"} {
		keypair := auth.GenerateEd25519Keypair()
		recorder := &writeRecorder{next: dryRunHandler(&dryRunOrders{})}
		for name, call := range dryRunCalls(newDryRunServicesAt(t, recorder, wire, keypair)) {
			t.Run(name+"/"+wire, func(t *testing.T) {
				result, _, err := call(context.Background(), true)
				if err != nil {
					t.Fatal(err)
				}
				if result == nil || !result.Admissible || len(result.Holds) != 1 || result.Holds[0].Release != "650.5" {
					t.Fatalf("dry run result %+v", result)
				}
				sent := recorder.take()
				if len(sent) != 1 {
					t.Fatalf("sent %d requests, want 1", len(sent))
				}
				if sent[0].contentType != "application/json" {
					t.Fatalf("a dry run was sent as %q, want application/json", sent[0].contentType)
				}
				var body map[string]any
				if err := json.Unmarshal(sent[0].body, &body); err != nil || body["dryRun"] != true {
					t.Fatalf("body %q (%v), want JSON with dryRun true", sent[0].body, err)
				}
				if !sent[0].signedBy(t, keypair.PublicKey) {
					t.Fatal("the signature does not cover the JSON body that was sent")
				}

				if _, _, err := call(context.Background(), false); err != nil {
					t.Fatal(err)
				}
				sent = recorder.take()
				if len(sent) != 1 || sent[0].contentType != contentType {
					t.Fatalf("the write itself was sent as %+v, want one %s request", sent, contentType)
				}
				if !sent[0].signedBy(t, keypair.PublicKey) {
					t.Fatal("the write's signature does not cover the body that was sent")
				}
			})
		}
	}
}

// backendWithoutDryRun answers as a backend whose requests have no dry_run
// field: it drops an unknown binary field and makes the write, and refuses
// an unknown JSON one.
type backendWithoutDryRun struct {
	applied http.Handler
	mu      sync.Mutex
	writes  int
}

func (b *backendWithoutDryRun) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	if strings.HasPrefix(req.Header.Get("Content-Type"), "application/json") {
		body, _ := io.ReadAll(req.Body)
		if bytes.Contains(body, []byte(`"dryRun"`)) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadRequest)
			_, _ = io.WriteString(w, `{"code":"invalid_argument","message":"unmarshal message: unknown field \"dryRun\""}`)
			return
		}
		req.Body = io.NopCloser(bytes.NewReader(body))
	}
	b.mu.Lock()
	b.writes++
	b.mu.Unlock()
	b.applied.ServeHTTP(w, req)
}

// A backend that does not know dry_run refuses the dry run: the write is
// never made, the refusal says so, and it is final.
func TestABackendWithoutDryRunRefusesItAndNothingIsApplied(t *testing.T) {
	backend := &backendWithoutDryRun{applied: dryRunHandler(&dryRunOrders{omit: true})}
	recorder := &writeRecorder{next: backend}
	for name, call := range dryRunCalls(newDryRunServicesAt(t, recorder, "binary", auth.GenerateEd25519Keypair())) {
		t.Run(name, func(t *testing.T) {
			result, _, err := call(context.Background(), true)
			if backend.writes != 0 {
				t.Fatalf("a dry run made %d writes", backend.writes)
			}
			if sent := recorder.take(); len(sent) != 1 {
				t.Fatalf("sent %d requests, want 1: the refusal is final", len(sent))
			}
			var refused *sdkerrors.ValidationError
			if !errors.As(err, &refused) || refused.Status != http.StatusBadRequest || refused.Code != "invalid_argument" {
				t.Fatalf("err %T %v, want a ValidationError at HTTP 400", err, err)
			}
			for _, want := range []string{"did not accept the dry run", "nothing was applied", `unknown field "dryRun"`} {
				if !strings.Contains(refused.Msg, want) {
					t.Fatalf("message %q does not say %q", refused.Msg, want)
				}
			}
			if sdkerrors.IsRetryable(err) || sdkerrors.MutationOutcomeUnknown(err) {
				t.Fatalf("retryable %t, outcome unknown %t: want a definite, final refusal", sdkerrors.IsRetryable(err), sdkerrors.MutationOutcomeUnknown(err))
			}
			if result != nil {
				t.Fatalf("dry run result %+v beside the refusal", result)
			}
		})
	}
}
