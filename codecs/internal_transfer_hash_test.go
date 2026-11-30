package codecs

import (
	"encoding/hex"
	"testing"

	typev1 "github.com/Fabric-Labs/polyester-sdk-go/gen/polyester/type/v1"
	transferv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/transfer/v1"
)

// The contract's vectors: leg A (source 0, root destination 11, asset 7,
// amount words 0 and 5) and leg B (source 13, subaccount destination 17,
// asset 9, amount words 1 and 2).
func hashLegA() *transferv1.InternalTransferBatchLeg {
	return &transferv1.InternalTransferBatchLeg{
		Destination: &transferv1.InternalTransferBatchLeg_DestinationAccountId{DestinationAccountId: 11},
		AssetId:     7,
		AmountE18:   &typev1.U128{Hi: 0, Lo: 5},
	}
}

func hashLegB() *transferv1.InternalTransferBatchLeg {
	return &transferv1.InternalTransferBatchLeg{
		SubaccountId: 13,
		Destination:  &transferv1.InternalTransferBatchLeg_DestinationSubaccountId{DestinationSubaccountId: 17},
		AssetId:      9,
		AmountE18:    &typev1.U128{Hi: 1, Lo: 2},
	}
}

func TestInternalTransferBatchRequestHashMatchesTheContractVectors(t *testing.T) {
	for name, tc := range map[string]struct {
		legs []*transferv1.InternalTransferBatchLeg
		want string
	}{
		"A":    {[]*transferv1.InternalTransferBatchLeg{hashLegA()}, "a267cb0ff036ec695e8d1bb606c98969431486c3608de7fe56732a9017dce79b"},
		"A, B": {[]*transferv1.InternalTransferBatchLeg{hashLegA(), hashLegB()}, "dba4f96724d14e5f6e35aaf5e5d8b1e075b0f8321d0f61243326695cc513d9b7"},
		"B, A": {[]*transferv1.InternalTransferBatchLeg{hashLegB(), hashLegA()}, "0de1c392103a3806249cdd1c1d412d62c6cfdd990c656015603d02651285f195"},
	} {
		got := InternalTransferBatchRequestHash(tc.legs)
		if hex.EncodeToString(got[:]) != tc.want {
			t.Fatalf("%s: hash = %x, want %s", name, got, tc.want)
		}
	}
}

// A smart-account address is hashed trimmed, and lowercased when it is a
// 0x-prefixed 40-hex address; other text is kept as trimmed. An unset
// destination contributes only its discriminator 0, and an unset amount
// zero words.
func TestInternalTransferBatchRequestHashNormalizesTheDestination(t *testing.T) {
	address := func(a string) []*transferv1.InternalTransferBatchLeg {
		return []*transferv1.InternalTransferBatchLeg{{
			Destination: &transferv1.InternalTransferBatchLeg_DestinationSmartAccountAddress{DestinationSmartAccountAddress: a},
			AssetId:     7,
			AmountE18:   &typev1.U128{Lo: 5},
		}}
	}
	lower := InternalTransferBatchRequestHash(address("0xabcdef0123456789abcdef0123456789abcdef01"))
	if got := InternalTransferBatchRequestHash(address("  0xABCDEF0123456789abcdef0123456789ABCDEF01\t")); got != lower {
		t.Fatal("a padded upper-case address hashes differently from its normalized form")
	}
	if InternalTransferBatchRequestHash(address("0XABCDEF0123456789abcdef0123456789ABCDEF01")) == lower {
		t.Fatal("text that is not a 0x address was lowercased")
	}
	// U+001C to U+001F are not Unicode whitespace: kept, never trimmed.
	for _, kept := range []string{"\u001c", "\u001d", "\u001e", "\u001f"} {
		if InternalTransferBatchRequestHash(address(kept+"0xabcdef0123456789abcdef0123456789abcdef01")) == lower {
			t.Fatalf("%q was trimmed as whitespace", kept)
		}
	}
	if InternalTransferBatchRequestHash(address("\u2028\u3000\u0085 0xabcdef0123456789abcdef0123456789abcdef01\u202f")) != lower {
		t.Fatal("Unicode whitespace around the address was not trimmed")
	}
	if InternalTransferBatchRequestHash(address("Name.eth")) == InternalTransferBatchRequestHash(address("name.eth")) {
		t.Fatal("non-address text was lowercased")
	}
	unset := InternalTransferBatchRequestHash([]*transferv1.InternalTransferBatchLeg{{AssetId: 7}})
	zero := InternalTransferBatchRequestHash([]*transferv1.InternalTransferBatchLeg{{AssetId: 7, AmountE18: &typev1.U128{}}})
	if unset != zero {
		t.Fatal("an unset amount does not hash as zero words")
	}
	if unset == InternalTransferBatchRequestHash([]*transferv1.InternalTransferBatchLeg{{AssetId: 7, Destination: &transferv1.InternalTransferBatchLeg_DestinationAccountId{}}}) {
		t.Fatal("an unset destination hashes like a root destination")
	}
}
