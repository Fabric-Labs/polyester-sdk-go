package polyester

import (
	"context"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/Fabric-Labs/polyester-sdk-go/auth"
	"github.com/Fabric-Labs/polyester-sdk-go/codecs"
	"github.com/Fabric-Labs/polyester-sdk-go/internal/hardening"
)

// POLYESTER_ACCOUNT_ID may hold the account ID as the API returns it ("acc_"
// and the base58 public ID, as GET /v1/auth/me names it). A private
// subscription with the client's default account then names that account
// once, never with a doubled prefix.
func TestFromEnvTakesAPrefixedAccountID(t *testing.T) {
	ws := hardening.SpawnCentrifugoHistory()
	t.Cleanup(ws.Close)
	var mu sync.Mutex
	var channels []string
	api := hardening.NewTestServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/rt/subscribe" {
			mu.Lock()
			channels = append(channels, r.URL.Query().Get("channel"))
			mu.Unlock()
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"token":"t"}`))
	}))
	t.Cleanup(api.Close)

	bare := codecs.FormatID(42)
	t.Setenv(auth.AccountIDEnv, "acc_"+bare)
	t.Setenv(auth.APIKeyIDEnv, "ak_from_env")
	t.Setenv(auth.APIPrivateKeyEnv, auth.GenerateEd25519Keypair().SecretKeyHex.Reveal())
	t.Setenv("POLYESTER_API_URL", api.URL)
	t.Setenv("POLYESTER_WS_URL", ws.WSURL())
	client, err := FromEnv(func(c *Config) { c.SkipCatalogHydration = true })
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = client.Close() })

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	sub, err := client.Balances.Subscribe(ctx, nil)
	if err != nil {
		t.Fatalf("Balances.Subscribe with POLYESTER_ACCOUNT_ID=acc_%s: %v", bare, err)
	}
	t.Cleanup(sub.Close)
	want := "private:ledger:balances:acc_" + bare + ":proto"
	ws.AwaitSubscribed(t, want)
	mu.Lock()
	defer mu.Unlock()
	if len(channels) != 1 || channels[0] != want {
		t.Fatalf("subscription token channels %v; want exactly %q", channels, want)
	}
}
