package chain

// SendCalls gives every UserOperation from one account its own nonce.
//
// A local mock plays the chain RPC, an EntryPoint that answers
// getNonce(sender, key) with the next sequence of that key, the paymaster and
// a bundler that stores every operation it is sent. The clock is frozen, so
// every send happens in the same millisecond. A barrier in getNonce holds each
// read until all the parallel sends have read their nonce, as sends that race
// each other do. No chain is contacted and the owner key is a throwaway value.

import (
	"encoding/hex"
	"encoding/json"
	stderrors "errors"
	"math/big"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/Fabric-Labs/polyester-sdk-go/environment"
	sdkerrors "github.com/Fabric-Labs/polyester-sdk-go/errors"
	"github.com/Fabric-Labs/polyester-sdk-go/internal/hardening"
	"github.com/ethereum/go-ethereum/common"
)

const (
	nonceTestNowMillis = int64(1_800_000_000_123)
	nonceTestParallel  = 8
)

type nonceKeyPair struct {
	key      string
	sequence uint64
}

// nonceChain is the mock chain RPC + EntryPoint + paymaster + bundler.
type nonceChain struct {
	t       *testing.T
	chainID int64
	url     string

	mu        sync.Mutex
	sequences map[string]uint64 // next sequence of each nonce key
	keysRead  []string          // nonce keys read, in order
	sent      []nonceKeyPair    // (key, sequence) of each operation sent

	barrierParties int
	barrierCount   int
	barrierOpen    chan struct{}
}

func newNonceChain(t *testing.T, barrierParties int) *nonceChain {
	m := &nonceChain{
		t:              t,
		chainID:        environment.PolyesterDevnetEnvironment.ChainID,
		sequences:      map[string]uint64{},
		barrierParties: barrierParties,
		barrierOpen:    make(chan struct{}),
	}
	srv := hardening.NewTestServer(http.HandlerFunc(m.serve))
	t.Cleanup(srv.Close)
	m.url = srv.URL
	return m
}

func (m *nonceChain) serve(w http.ResponseWriter, r *http.Request) {
	var req struct {
		ID     json.RawMessage `json:"id"`
		Method string          `json:"method"`
		Params []any           `json:"params"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	answer := map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": m.handle(req.Method, req.Params)}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(answer)
}

func (m *nonceChain) handle(method string, params []any) any {
	switch method {
	case "eth_getCode":
		return "0x6080" // deployed
	case "eth_call":
		data := mockHexBytes(m.t, params[0].(map[string]any)["data"])
		key := new(big.Int).SetBytes(data[36:68])
		m.mu.Lock()
		m.keysRead = append(m.keysRead, key.String())
		sequence := m.sequences[key.String()]
		m.barrierCount++
		if m.barrierCount == m.barrierParties {
			close(m.barrierOpen)
		}
		m.mu.Unlock()
		if m.barrierParties > 1 {
			select {
			case <-m.barrierOpen:
			case <-time.After(10 * time.Second):
				m.t.Errorf("mock: only some parallel sends read their nonce")
			}
		}
		nonce := new(big.Int).Or(new(big.Int).Lsh(key, 64), new(big.Int).SetUint64(sequence))
		return "0x" + hex.EncodeToString(common.LeftPadBytes(nonce.Bytes(), 32))
	case "pimlico_getUserOperationGasPrice":
		tier := map[string]any{"maxFeePerGas": "0x3b9aca00", "maxPriorityFeePerGas": "0x3b9aca00"}
		return map[string]any{"slow": tier, "standard": tier, "fast": tier}
	case "pm_sponsorUserOperation":
		return map[string]any{
			"callGasLimit":                  "0x10000",
			"verificationGasLimit":          "0x10000",
			"preVerificationGas":            "0x10000",
			"paymasterVerificationGasLimit": "0x10000",
			"paymasterPostOpGasLimit":       "0x1",
			"paymaster":                     "0x2222222222222222222222222222222222222222",
			"paymasterData":                 "0x",
		}
	case "eth_sendUserOperation":
		op := params[0].(map[string]any)
		nonce := mockHexInt(m.t, op["nonce"])
		key := new(big.Int).Rsh(nonce, 64).String()
		sequence := new(big.Int).And(nonce, new(big.Int).SetUint64(^uint64(0))).Uint64()
		m.mu.Lock()
		m.sent = append(m.sent, nonceKeyPair{key, sequence})
		if m.sequences[key] == sequence {
			m.sequences[key] = sequence + 1
		}
		m.mu.Unlock()
		// The bundler names every operation it receives, whether or not the
		// EntryPoint will run it.
		return mockUserOperationHash(m.t, op, params[1].(string), m.chainID)
	}
	m.t.Errorf("mock: unexpected method %s", method)
	return nil
}

func (m *nonceChain) account(t *testing.T) *SmartAccount {
	t.Helper()
	env := environment.PolyesterDevnetEnvironment
	env.RPCURL = m.url
	env.AccountAbstraction.BundlerURL = m.url
	env.AccountAbstraction.PaymasterURL = m.url
	account, err := NewSmartAccount(sendCallsOwnerKey, &env, nil)
	if err != nil {
		t.Fatal(err)
	}
	return account
}

func (m *nonceChain) snapshot() ([]string, []nonceKeyPair) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]string(nil), m.keysRead...), append([]nonceKeyPair(nil), m.sent...)
}

func freezeNonceClock(t *testing.T) {
	t.Helper()
	previous := nowMillis
	nowMillis = func() int64 { return nonceTestNowMillis }
	t.Cleanup(func() { nowMillis = previous })
}

func keyText(n int64) string { return big.NewInt(n).String() }

func TestSendCallsParallelSendsGetDistinctNonces(t *testing.T) {
	freezeNonceClock(t)
	m := newNonceChain(t, nonceTestParallel)
	account := m.account(t)

	hashes := make([]string, nonceTestParallel)
	errs := make([]error, nonceTestParallel)
	var wg sync.WaitGroup
	for i := range nonceTestParallel {
		wg.Add(1)
		go func() {
			defer wg.Done()
			receipt, err := account.SendCalls([]ChainCall{sendCallsWithdraw}, false, 0)
			errs[i] = err
			if receipt != nil {
				hashes[i] = receipt.UserOperationHash
			}
		}()
	}
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			t.Fatalf("send %d: %v", i, err)
		}
	}

	_, sent := m.snapshot()
	distinctHashes := map[string]bool{}
	for _, hash := range hashes {
		distinctHashes[hash] = true
	}
	distinctPairs := map[nonceKeyPair]bool{}
	for _, pair := range sent {
		distinctPairs[pair] = true
		if pair.sequence != 0 {
			t.Errorf("sequence %d under key %s, want 0", pair.sequence, pair.key)
		}
	}
	if len(sent) != nonceTestParallel || len(distinctPairs) != nonceTestParallel || len(distinctHashes) != nonceTestParallel {
		t.Fatalf("%d sent, %d distinct (key, sequence) pairs, %d distinct hashes, want %d of each: %v",
			len(sent), len(distinctPairs), len(distinctHashes), nonceTestParallel, sent)
	}
}

func TestSendCallsTwoKeysInTheSameMillisecondDiffer(t *testing.T) {
	freezeNonceClock(t)
	m := newNonceChain(t, 1)
	account := m.account(t)

	for range 2 {
		if _, err := account.SendCalls([]ChainCall{sendCallsWithdraw}, false, 0); err != nil {
			t.Fatal(err)
		}
	}

	keysRead, sent := m.snapshot()
	wantKeys := []string{keyText(nonceTestNowMillis), keyText(nonceTestNowMillis + 1)}
	if len(keysRead) != 2 || keysRead[0] != wantKeys[0] || keysRead[1] != wantKeys[1] {
		t.Fatalf("keys read %v, want %v", keysRead, wantKeys)
	}
	if len(sent) != 2 || sent[0] != (nonceKeyPair{wantKeys[0], 0}) || sent[1] != (nonceKeyPair{wantKeys[1], 0}) {
		t.Fatalf("sent %v", sent)
	}
}

func TestGetNonceWithoutAKeyTakesTheNextKey(t *testing.T) {
	freezeNonceClock(t)
	m := newNonceChain(t, 1)
	account := m.account(t)

	first, err := account.GetNonce(nil)
	if err != nil {
		t.Fatal(err)
	}
	second, err := account.GetNonce(nil)
	if err != nil {
		t.Fatal(err)
	}
	if got := new(big.Int).Rsh(first, 64).Int64(); got != nonceTestNowMillis {
		t.Fatalf("first key %d", got)
	}
	if got := new(big.Int).Rsh(second, 64).Int64(); got != nonceTestNowMillis+1 {
		t.Fatalf("second key %d", got)
	}
}

func TestSendCallsNonceKeyIsUsedAsGiven(t *testing.T) {
	freezeNonceClock(t)
	m := newNonceChain(t, 1)
	account := m.account(t)
	key := new(big.Int).Sub(new(big.Int).Lsh(big.NewInt(1), 192), big.NewInt(1))

	for range 2 {
		if _, err := account.SendCalls([]ChainCall{sendCallsWithdraw}, false, 0, SendCallsOptions{NonceKey: key}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := account.SendCalls([]ChainCall{sendCallsWithdraw}, false, 0, SendCallsOptions{}); err != nil {
		t.Fatal(err)
	}

	keysRead, sent := m.snapshot()
	now := keyText(nonceTestNowMillis)
	wantKeys := []string{key.String(), key.String(), now}
	// The second send with the same key takes that key's next sequence.
	wantSent := []nonceKeyPair{{key.String(), 0}, {key.String(), 1}, {now, 0}}
	if len(keysRead) != 3 || len(sent) != 3 {
		t.Fatalf("keys read %v, sent %v", keysRead, sent)
	}
	for i := range wantKeys {
		if keysRead[i] != wantKeys[i] || sent[i] != wantSent[i] {
			t.Fatalf("keys read %v, sent %v, want %v and %v", keysRead, sent, wantKeys, wantSent)
		}
	}
}

func TestSendCallsNonceKeyOutsideUint192IsRefusedBeforeAnythingIsSent(t *testing.T) {
	m := newNonceChain(t, 1)
	account := m.account(t)
	for _, key := range []*big.Int{new(big.Int).Lsh(big.NewInt(1), 192), big.NewInt(-1)} {
		_, err := account.SendCalls([]ChainCall{sendCallsWithdraw}, false, 0, SendCallsOptions{NonceKey: key})
		var validation *sdkerrors.ValidationError
		if !stderrors.As(err, &validation) || validation.Msg != "NonceKey must be a uint192" {
			t.Fatalf("key %s: %v, want the NonceKey ValidationError", key, err)
		}
		if _, err := account.GetNonce(key); !stderrors.As(err, &validation) {
			t.Fatalf("GetNonce(%s): %v, want a ValidationError", key, err)
		}
	}
	_, err := account.SendCalls([]ChainCall{sendCallsWithdraw}, false, 0, SendCallsOptions{}, SendCallsOptions{})
	var validation *sdkerrors.ValidationError
	if !stderrors.As(err, &validation) {
		t.Fatalf("two options: %v, want a ValidationError", err)
	}
	if keysRead, sent := m.snapshot(); len(keysRead) != 0 || len(sent) != 0 {
		t.Fatalf("keys read %v, sent %v, want nothing", keysRead, sent)
	}
}
