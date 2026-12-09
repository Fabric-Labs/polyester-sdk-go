package polyester

import (
	"os/exec"
	"strings"
	"testing"
)

const (
	modulePath  = "github.com/Fabric-Labs/polyester-sdk-go"
	chainPkg    = modulePath + "/chain"
	testsPrefix = modulePath + "/tests/"
)

// chainOnlyModules are the modules only package chain may link: go-ethereum
// and the modules it pulls in, gnark, KZG, the uint256 and bitset types and
// the BLS12-381 and secp256k1 curve libraries. They add about 1.9 MB to a
// program, so none may come back into a program that does not use chain,
// whether through chain or directly.
var chainOnlyModules = []string{
	"github.com/ethereum/go-ethereum",
	"github.com/consensys/gnark",
	"github.com/consensys/gnark-crypto",
	"github.com/crate-crypto/go-eth-kzg",
	"github.com/ethereum/c-kzg-4844",
	"github.com/holiman/uint256",
	"github.com/bits-and-blooms/bitset",
	"github.com/supranational/blst",
	"github.com/decred/dcrd/dcrec/secp256k1",
}

// chainOnlyModule returns the module of chainOnlyModules that the package at
// path is in, or "" when it is in none.
func chainOnlyModule(path string) string {
	for _, module := range chainOnlyModules {
		if path == module || strings.HasPrefix(path, module+"/") {
			return module
		}
	}
	return ""
}

// TestOnlyChainLinksGoEthereum keeps go-ethereum, gnark, gnark-crypto and the KZG
// libraries out of every binary that does not use the on-chain helpers. Only
// package chain may import them; the root client, environment, the services
// and every other package must not reach them or chain, directly or
// transitively.
func TestOnlyChainLinksGoEthereum(t *testing.T) {
	goBin, err := exec.LookPath("go")
	if err != nil {
		t.Fatalf("go toolchain not on PATH: %v", err)
	}
	cmd := exec.Command(goBin, "list", "-f", "{{.ImportPath}}{{range .Deps}} {{.}}{{end}}", "./...")
	out, err := cmd.Output()
	if err != nil {
		if exitErr, ok := err.(*exec.ExitError); ok {
			t.Fatalf("go list: %v\n%s", err, exitErr.Stderr)
		}
		t.Fatalf("go list: %v", err)
	}

	checked := map[string]bool{}
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		fields := strings.Fields(line)
		if len(fields) == 0 {
			continue
		}
		pkg := fields[0]
		if pkg == chainPkg || strings.HasPrefix(pkg, chainPkg+"/") || strings.HasPrefix(pkg, testsPrefix) {
			continue
		}
		checked[pkg] = true
		for _, dep := range fields[1:] {
			if module := chainOnlyModule(dep); module != "" {
				t.Errorf("%s links %s (module %s); only package chain may", pkg, dep, module)
				break
			}
			if dep == chainPkg {
				t.Errorf("%s imports %s, which links go-ethereum", pkg, chainPkg)
				break
			}
		}
	}
	for _, pkg := range []string{modulePath, modulePath + "/environment", modulePath + "/services"} {
		if !checked[pkg] {
			t.Errorf("go list did not report %s", pkg)
		}
	}
}

// The guard recognizes a package of each chain-only module, and no other.
func TestChainOnlyModuleMatchesWholeModulePaths(t *testing.T) {
	for path, want := range map[string]string{
		"github.com/ethereum/go-ethereum/common":                   "github.com/ethereum/go-ethereum",
		"github.com/consensys/gnark-crypto/ecc/bn254/fr":           "github.com/consensys/gnark-crypto",
		"github.com/crate-crypto/go-eth-kzg":                       "github.com/crate-crypto/go-eth-kzg",
		"github.com/ethereum/c-kzg-4844/v2/bindings/go":            "github.com/ethereum/c-kzg-4844",
		"github.com/ethereum/go-ethereum-other":                    "",
		"github.com/consensys/gnark/std":                           "github.com/consensys/gnark",
		"github.com/consensys/gnarkish":                            "",
		"github.com/holiman/uint256":                               "github.com/holiman/uint256",
		"github.com/bits-and-blooms/bitset":                        "github.com/bits-and-blooms/bitset",
		"github.com/supranational/blst/bindings/go":                "github.com/supranational/blst",
		"github.com/decred/dcrd/dcrec/secp256k1/v4":                "github.com/decred/dcrd/dcrec/secp256k1",
		"github.com/decred/dcrd/dcrec/secp256k1/v4/ecdsa":          "github.com/decred/dcrd/dcrec/secp256k1",
		"github.com/decred/dcrd/dcrec/edwards":                     "",
		"github.com/holiman/uint256x":                              "",
		"golang.org/x/crypto/sha3":                                 "",
		"github.com/Fabric-Labs/polyester-sdk-go/internal/ethaddr": "",
	} {
		if got := chainOnlyModule(path); got != want {
			t.Errorf("chainOnlyModule(%q) = %q, want %q", path, got, want)
		}
	}
}
