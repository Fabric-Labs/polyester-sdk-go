package transport

import (
	"bufio"
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"connectrpc.com/connect"
	"github.com/Fabric-Labs/polyester-sdk-go/auth"
	"github.com/Fabric-Labs/polyester-sdk-go/connectx"
	sdkerrors "github.com/Fabric-Labs/polyester-sdk-go/errors"
	authv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/auth/v1"
	"github.com/Fabric-Labs/polyester-sdk-go/gen/auth/v1/authv1connect"
)

// sessionRows reads the `session` rows of testdata/rpc_auth.tsv, which
// scripts/gen_rpc_auth.py writes from the contract.
func sessionRows(t *testing.T) []string {
	t.Helper()
	file, err := os.Open(filepath.Join("..", "testdata", "rpc_auth.tsv"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = file.Close() }()
	var rows []string
	scanner := bufio.NewScanner(file)
	for scanner.Scan() {
		procedure, access, ok := strings.Cut(scanner.Text(), "\t")
		if ok && access == "session" && strings.HasPrefix(procedure, "/") {
			rows = append(rows, procedure)
		}
	}
	if err := scanner.Err(); err != nil {
		t.Fatal(err)
	}
	return rows
}

// The procedures refused as session-only are the contract's: the `session`
// rows of the generated table, sorted, without repeats.
func TestSessionOnlyProceduresAreTheSessionRows(t *testing.T) {
	rows := sessionRows(t)
	if len(rows) == 0 {
		t.Fatal("testdata/rpc_auth.tsv has no session rows")
	}
	if !slices.IsSorted(sessionOnlyProcedures) || len(slices.Compact(slices.Clone(sessionOnlyProcedures))) != len(sessionOnlyProcedures) {
		t.Fatal("sessionOnlyProcedures must be sorted, without repeats")
	}
	slices.Sort(rows)
	if !slices.Equal(sessionOnlyProcedures, rows) {
		t.Fatalf("sessionOnlyProcedures differ from the session rows of testdata/rpc_auth.tsv:\nlisted %v\nrows   %v", sessionOnlyProcedures, rows)
	}
}

// The API-key interceptor refuses a session-only procedure before signing or
// sending it, and signs and sends every other procedure.
func TestAPIKeyInterceptorRefusesSessionOnlyProcedures(t *testing.T) {
	var sent []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-API-KEY-ID") == "" {
			t.Errorf("%s: sent unsigned", r.URL.Path)
		}
		sent = append(sent, r.URL.Path)
		w.Header().Set("Content-Type", "application/proto")
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(server.Close)
	creds, err := auth.LoadCredentials("ak_local", auth.GenerateEd25519Keypair().SecretKeyHex.Reveal(), false)
	if err != nil {
		t.Fatal(err)
	}
	interceptor := NewAPIKeyInterceptor(creds, server.URL, connectx.WireBinary)
	client := authv1connect.NewAddressBookServiceClient(server.Client(), server.URL, connect.WithInterceptors(interceptor))
	ctx := context.Background()

	_, err = client.CreateAddressBookTag(ctx, connect.NewRequest(&authv1.CreateAddressBookTagRequest{Name: "desk"}))
	if !sdkerrors.IsSessionRequired(err) {
		t.Fatalf("CreateAddressBookTag: got %T %v, want *errors.SessionRequiredError", err, err)
	}
	if !strings.Contains(err.Error(), authv1connect.AddressBookServiceCreateAddressBookTagProcedure) {
		t.Fatalf("message %q does not name the procedure", err.Error())
	}
	if len(sent) != 0 {
		t.Fatalf("sent %v, want nothing", sent)
	}
	if _, err := client.ListAddressBookEntries(ctx, connect.NewRequest(&authv1.ListAddressBookEntriesRequest{})); err != nil {
		t.Fatalf("ListAddressBookEntries: %v", err)
	}
	if want := []string{authv1connect.AddressBookServiceListAddressBookEntriesProcedure}; !slices.Equal(sent, want) {
		t.Fatalf("sent %v, want %v", sent, want)
	}
}
