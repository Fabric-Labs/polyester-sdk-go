package services

import (
	"bufio"
	"context"
	stderrors "errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync/atomic"
	"testing"

	"connectrpc.com/connect"
	"github.com/Fabric-Labs/polyester-sdk-go/auth"
	sdkerrors "github.com/Fabric-Labs/polyester-sdk-go/errors"
	authv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/auth/v1"
	"github.com/Fabric-Labs/polyester-sdk-go/gen/auth/v1/authv1connect"
	"github.com/Fabric-Labs/polyester-sdk-go/publicid"
	"github.com/Fabric-Labs/polyester-sdk-go/transport"
)

// countingServer answers every request with an error and counts them.
func countingServer(t *testing.T) (*httptest.Server, *atomic.Int64) {
	t.Helper()
	var sent atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodHead {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		sent.Add(1)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"code":"invalid_argument","message":"received"}`))
	}))
	t.Cleanup(server.Close)
	return server, &sent
}

// unsignedFactory is f without API-key signing, its credentials kept: a
// client that authenticates another way, as a session caller's does. Tests
// of what a session-only wrapper sends capture its request through one, since
// the API-key client refuses those before sending.
func unsignedFactory(f *transport.Factory) *transport.Factory {
	unsigned := transport.NewFactory(f.Config, nil, f.HTTP)
	unsigned.Credentials = f.Credentials
	return unsigned
}

func apiKeyFactory(t *testing.T, server *httptest.Server) *transport.Factory {
	t.Helper()
	creds, err := auth.LoadCredentials("ak_local", auth.GenerateEd25519Keypair().SecretKeyHex.Reveal(), false)
	if err != nil {
		t.Fatal(err)
	}
	cfg := transport.DefaultConfig()
	cfg.APIURL = server.URL
	return transport.NewFactory(cfg, creds, server.Client())
}

// sessionOnlyWrapperCalls calls each wrapper of a session-only RPC with
// input its own checks accept, keyed by the RPC's procedure.
func sessionOnlyWrapperCalls(factory *transport.Factory) map[string]func(context.Context) error {
	defaultSub := publicid.Format(publicid.Account, 42)
	book := NewAddressBookService(factory, &defaultSub, nil, nil)
	social := NewSocialVerificationService(factory)
	guard := NewGuardSignerService(factory, &defaultSub)
	withdraws := NewWithdrawService(factory, &defaultSub)
	entry := publicid.Format(publicid.AddressBookEntry, 9)
	tag := publicid.Format(publicid.AddressBookTag, 9)
	label, color := "desk", "blue"
	chainID := uint32(1)
	address := "0x0000000000000000000000000000000000000001"
	action := "funding_set_internal_whitelist_required"
	return map[string]func(context.Context) error{
		"/auth.v1.AddressBookService/CreateAddressBookEntry": func(ctx context.Context) error {
			_, err := book.CreateEntry(ctx, nil, nil, label, "", &address, &chainID, nil, nil, nil)
			return err
		},
		"/auth.v1.AddressBookService/UpdateAddressBookEntry": func(ctx context.Context) error {
			_, err := book.UpdateEntry(ctx, entry, 1, &label, nil, nil, nil)
			return err
		},
		"/auth.v1.AddressBookService/DeleteAddressBookEntry": func(ctx context.Context) error {
			return book.DeleteEntry(ctx, entry)
		},
		"/auth.v1.AddressBookService/CreateAddressBookTag": func(ctx context.Context) error {
			_, err := book.CreateTag(ctx, nil, nil, label, color)
			return err
		},
		"/auth.v1.AddressBookService/UpdateAddressBookTag": func(ctx context.Context) error {
			_, err := book.UpdateTag(ctx, tag, &label, nil)
			return err
		},
		"/auth.v1.AddressBookService/DeleteAddressBookTag": func(ctx context.Context) error {
			return book.DeleteTag(ctx, tag)
		},
		"/auth.v1.SocialVerificationService/StartSocialVerification": func(ctx context.Context) error {
			_, err := social.Start(ctx, "twitter", "profile", "@alice")
			return err
		},
		"/auth.v1.SocialVerificationService/SocialVerificationReady": func(ctx context.Context) error {
			_, err := social.MarkReady(ctx, "twitter")
			return err
		},
		"/chain.guard.v1.GuardSignerService/CreateGuardSignerWallet": func(ctx context.Context) error {
			_, err := guard.CreateWallet(ctx, nil, nil)
			return err
		},
		"/chain.guard.v1.GuardSignerService/RotateGuardSignerWallet": func(ctx context.Context) error {
			_, err := guard.RotateWallet(ctx, nil, nil)
			return err
		},
		"/chain.guard.v1.GuardSignerService/ExportGuardSignerWallet": func(ctx context.Context) error {
			_, err := guard.ExportWallet(ctx, nil, nil)
			return err
		},
		"/chain.guard.v1.GuardSignerService/SignProtectedAction": func(ctx context.Context) error {
			_, err := guard.SignProtectedAction(ctx, action, nil, nil, nil, nil, nil, nil)
			return err
		},
		"/chain.guard.v1.GuardSignerService/BatchSignProtectedActions": func(ctx context.Context) error {
			_, err := guard.BatchSignProtectedActions(ctx, []map[string]any{{"action": action}}, nil, nil)
			return err
		},
		"/chain.withdraw.v1.WithdrawService/CreateWalletTradingWithdraw": func(ctx context.Context) error {
			deadline := uint64(1000)
			_, err := withdraws.CreateWalletTradingWithdraw(ctx, "to_funding", 7, requestBuilderAmount(), "local", []byte("local"), address, nil, nil, 0, &deadline, "42", "", 0)
			return err
		},
	}
}

// Every wrapper of an RPC the API accepts only from a session refuses, when
// the client signs with an API key, before sending anything: the server
// would answer AUTH_SESSION_KIND_NOT_ALLOWED and do nothing.
func TestSessionOnlyWrappersRefuseAnAPIKeyBeforeSending(t *testing.T) {
	server, sent := countingServer(t)
	for procedure, call := range sessionOnlyWrapperCalls(apiKeyFactory(t, server)) {
		t.Run(procedure, func(t *testing.T) {
			before := sent.Load()
			err := call(context.Background())
			if !sdkerrors.IsSessionRequired(err) {
				t.Fatalf("got %T %v, want *errors.SessionRequiredError", err, err)
			}
			if code := sdkerrors.AuthErrorCode(err); code != sdkerrors.AuthCodeSessionKindNotAllowed {
				t.Fatalf("auth code %q, want %q", code, sdkerrors.AuthCodeSessionKindNotAllowed)
			}
			if !strings.Contains(err.Error(), procedure) {
				t.Fatalf("message %q does not name %s", err.Error(), procedure)
			}
			if sdkerrors.IsRetryable(err) || sdkerrors.MutationOutcomeUnknown(err) {
				t.Fatalf("retryable=%v outcome unknown=%v, want a final refusal", sdkerrors.IsRetryable(err), sdkerrors.MutationOutcomeUnknown(err))
			}
			if got := sent.Load() - before; got != 0 {
				t.Fatalf("sent %d requests, want none", got)
			}
		})
	}
}

// The wrapper's own input checks come first: a mistake in the input is its
// own refusal, not the session one.
func TestSessionOnlyWrappersCheckTheirInputFirst(t *testing.T) {
	server, sent := countingServer(t)
	factory := apiKeyFactory(t, server)
	ctx := context.Background()
	social := NewSocialVerificationService(factory)
	book := NewAddressBookService(factory, nil, nil, nil)
	for name, err := range map[string]error{
		"social.Start":     func() error { _, err := social.Start(ctx, "nope", "profile", "@alice"); return err }(),
		"book.DeleteTag":   book.DeleteTag(ctx, "not-a-tag-id"),
		"book.DeleteEntry": book.DeleteEntry(ctx, ""),
	} {
		var validation *sdkerrors.ValidationError
		if !stderrors.As(err, &validation) || sdkerrors.IsSessionRequired(err) {
			t.Errorf("%s: got %T %v, want its own *errors.ValidationError", name, err, err)
		}
	}
	if n := sent.Load(); n != 0 {
		t.Fatalf("sent %d requests, want none", n)
	}
}

// A client that does not sign with this SDK's API key, as a session
// caller builds one, still sends a session-only RPC; and the SDK's API-key
// client still sends an RPC an API key may call.
func TestOnlyAPIKeySignedSessionOnlyCallsAreRefused(t *testing.T) {
	server, sent := countingServer(t)
	session := connect.UnaryInterceptorFunc(func(next connect.UnaryFunc) connect.UnaryFunc {
		return func(ctx context.Context, req connect.AnyRequest) (connect.AnyResponse, error) {
			req.Header().Set("Authorization", "Bearer session-token")
			return next(ctx, req)
		}
	})
	client := authv1connect.NewAddressBookServiceClient(server.Client(), server.URL, connect.WithInterceptors(session))
	_, err := client.CreateAddressBookTag(context.Background(), connect.NewRequest(&authv1.CreateAddressBookTagRequest{Name: "desk"}))
	if sdkerrors.IsSessionRequired(err) {
		t.Fatalf("a session-signed call was refused: %v", err)
	}
	if n := sent.Load(); n != 1 {
		t.Fatalf("session-signed call sent %d requests, want 1", n)
	}
	book := NewAddressBookService(apiKeyFactory(t, server), nil, nil, nil)
	if _, err := book.ListEntries(context.Background(), nil, nil, nil, 50, nil); sdkerrors.IsSessionRequired(err) {
		t.Fatalf("an API-key RPC was refused as session-only: %v", err)
	}
	if n := sent.Load(); n != 2 {
		t.Fatalf("API-key read sent %d requests in all, want 2", n)
	}
}

// Every session-only RPC a wrapper calls is in the refusal test above: a new
// wrapper of one cannot go untested. The session rows come from
// testdata/rpc_auth.tsv.
func TestEverySessionOnlyWrapperIsCovered(t *testing.T) {
	rows, err := os.Open(filepath.Join("..", "testdata", "rpc_auth.tsv"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	byMethod := map[string][]string{}
	scanner := bufio.NewScanner(rows)
	for scanner.Scan() {
		procedure, access, ok := strings.Cut(scanner.Text(), "\t")
		if ok && access == "session" && strings.HasPrefix(procedure, "/") {
			method := procedure[strings.LastIndex(procedure, "/")+1:]
			byMethod[method] = append(byMethod[method], procedure)
		}
	}
	if err := scanner.Err(); err != nil {
		t.Fatal(err)
	}
	covered := sessionOnlyWrapperCalls(nil)
	sources, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	called := regexp.MustCompile(`client\(\)\.(\w+)\b`)
	var missing []string
	for _, source := range sources {
		if strings.HasSuffix(source, "_test.go") {
			continue
		}
		text, err := os.ReadFile(source)
		if err != nil {
			t.Fatal(err)
		}
		for _, match := range called.FindAllStringSubmatch(string(text), -1) {
			procedures := byMethod[match[1]]
			found := false
			for _, procedure := range procedures {
				if covered[procedure] != nil {
					found = true
				}
			}
			if len(procedures) > 0 && !found {
				missing = append(missing, source+": "+strings.Join(procedures, " or "))
			}
		}
	}
	sort.Strings(missing)
	if len(missing) > 0 {
		t.Fatalf("session-only RPCs a wrapper calls but TestSessionOnlyWrappersRefuseAnAPIKeyBeforeSending does not cover:\n%s", strings.Join(missing, "\n"))
	}
}
