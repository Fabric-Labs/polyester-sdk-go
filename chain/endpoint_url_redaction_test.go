package chain

// No SDK error or printed value shows an endpoint URL's credential.
//
// Hosted RPC providers put their key in the URL's path (/v2/<key>), others in
// the query (?apikey=) or the userinfo, and a fragment may hold one too. An
// endpoint URL prints with its scheme, host and port only: in the error's
// message, in its %+v rendering and every error it wraps, and in the printed
// client and environment.

import (
	"encoding/hex"
	"encoding/json"
	stderrors "errors"
	"fmt"
	"math/big"
	"net"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/Fabric-Labs/polyester-sdk-go/environment"
	"github.com/Fabric-Labs/polyester-sdk-go/internal/hardening"
	"github.com/ethereum/go-ethereum/crypto"
)

const endpointSecret = "fake-endpoint-secret-marker"

// leakyURLs are the ways an endpoint URL carries a credential, from its origin.
var leakyURLs = map[string]func(origin string) string{
	"path key":  func(origin string) string { return origin + "/v2/" + endpointSecret },
	"query key": func(origin string) string { return origin + "/rpc?apikey=" + endpointSecret },
	"userinfo": func(origin string) string {
		return strings.Replace(origin, "://", "://fake-user:"+endpointSecret+"@", 1) + "/rpc"
	},
	"fragment": func(origin string) string { return origin + "/rpc#" + endpointSecret },
}

func closedPortOrigin(t *testing.T) string {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	origin := "http://" + listener.Addr().String()
	_ = listener.Close()
	return origin
}

func assertPrintsNoSecret(t *testing.T, label string, err error) {
	t.Helper()
	if err == nil {
		t.Fatalf("%s: no error", label)
	}
	for e := err; e != nil; e = stderrors.Unwrap(e) {
		for _, shown := range []string{e.Error(), fmt.Sprintf("%v", e), fmt.Sprintf("%+v", e), fmt.Sprintf("%#v", e)} {
			if strings.Contains(shown, endpointSecret) {
				t.Errorf("%s: error chain prints the secret: %s", label, shown)
				return
			}
		}
	}
}

func TestAnUnreachableRPCPrintsNoCredential(t *testing.T) {
	for kind, build := range leakyURLs {
		origin := closedPortOrigin(t)
		_, err := NewJSONRPCClient(build(origin), 5*time.Second).Request("eth_chainId", nil)
		assertPrintsNoSecret(t, kind, err)
		if !strings.Contains(err.Error(), origin) {
			t.Fatalf("%s: %v does not name the origin %s", kind, err, origin)
		}
		// The standard library's error is still reachable, with the origin only.
		var urlErr *url.Error
		if !stderrors.As(err, &urlErr) || urlErr.URL != origin {
			t.Fatalf("%s: errors.As(*url.Error) = %v, URL %q", kind, urlErr, urlErr.URL)
		}
		var opErr *net.OpError
		if !stderrors.As(err, &opErr) {
			t.Fatalf("%s: the dial error is no longer reachable: %v", kind, err)
		}
	}
}

func TestAnRPCHTTPErrorPrintsNoCredential(t *testing.T) {
	server := hardening.NewTestServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer server.Close()
	for kind, build := range leakyURLs {
		_, err := NewJSONRPCClient(build(server.URL), 5*time.Second).Request("eth_chainId", nil)
		assertPrintsNoSecret(t, kind, err)
	}
}

func TestASmartAccountCallOnAnUnreachableRPCPrintsNoCredential(t *testing.T) {
	for kind, build := range leakyURLs {
		leaky := build(closedPortOrigin(t))
		env := environment.PolyesterDevnetEnvironment
		env.RPCURL, env.AccountAbstraction.BundlerURL, env.AccountAbstraction.PaymasterURL = leaky, leaky, leaky
		account, err := NewSmartAccount(sendCallsOwnerKey, &env, nil)
		if err != nil {
			t.Fatal(err)
		}
		_, err = account.IsDeployed()
		assertPrintsNoSecret(t, kind, err)
		_, err = account.SendCalls([]ChainCall{sendCallsWithdraw}, false, 0)
		assertPrintsNoSecret(t, kind, err)
	}
}

func TestClientAndEnvironmentPrintNoCredential(t *testing.T) {
	for kind, build := range leakyURLs {
		leaky := build("https://rpc.example.test:8443")
		env := environment.PolyesterDevnetEnvironment
		env.APIURL, env.WebsocketURL, env.RPCURL = leaky, strings.Replace(leaky, "https", "wss", 1), leaky
		env.AccountAbstraction.BundlerURL, env.AccountAbstraction.PaymasterURL = leaky, leaky
		account, err := NewSmartAccount(sendCallsOwnerKey, &env, nil)
		if err != nil {
			t.Fatal(err)
		}
		client := NewJSONRPCClient(leaky, time.Second)
		encoded, _ := json.Marshal(env)
		for _, value := range []any{env, &env, env.AccountAbstraction, account, client} {
			for _, verb := range []string{"%v", "%+v", "%#v", "%s"} {
				if shown := fmt.Sprintf(verb, value); strings.Contains(shown, endpointSecret) {
					t.Errorf("%s: %s of %T prints the secret: %s", kind, verb, value, shown)
				}
			}
		}
		// Nor does the account print its owner key, as hex or as a number.
		ownerKey := crypto.FromECDSA(account.ownerKey)
		ownerHex, ownerDecimal := hex.EncodeToString(ownerKey), new(big.Int).SetBytes(ownerKey).String()
		for _, verb := range []string{"%v", "%+v", "%#v", "%s", "%x", "%d"} {
			shown := fmt.Sprintf(verb, account)
			if strings.Contains(shown, ownerHex[:16]) || strings.Contains(shown, ownerDecimal[:16]) {
				t.Errorf("%s: %s of the account prints its owner key: %s", kind, verb, shown)
			}
		}
		if !strings.Contains(fmt.Sprintf("%+v", env), "https://rpc.example.test:8443") {
			t.Fatalf("%s: the environment no longer names the RPC origin: %+v", kind, env)
		}
		// The values themselves are kept, and encode as given.
		if env.RPCURL != leaky || !strings.Contains(string(encoded), endpointSecret[:10]) {
			t.Fatalf("%s: the environment's URL changed", kind)
		}
	}
}
