package codecs

import (
	"fmt"
	"math/big"
	"strings"

	"github.com/mr-tron/base58"

	"github.com/Fabric-Labs/polyester-sdk-go/errors"
)

// transferRefPrefix starts a transfer's public ID: "xfr_" and the base58 of
// its unsigned 128-bit value.
const transferRefPrefix = "xfr_"

// maxTransferID is the largest unsigned 128-bit transfer ID.
var maxTransferID = new(big.Int).Sub(new(big.Int).Lsh(big.NewInt(1), 128), big.NewInt(1))

// FormatTransferRef writes a ConnectRPC transfer ID, an unsigned 128-bit
// decimal string such as models.LedgerTransfer.TransferID, as a transfer
// reference: "xfr_" and the base58 of the value, as statement and ledger
// files written from devnet 0.94.2 on name it (models.StatementRow.EntryID,
// models.LedgerRow.TransferID). "0" is "xfr_1".
//
// Anything but decimal digits, a leading zero, and a value above the largest
// 128-bit transfer ID are refused with *errors.ValidationError.
func FormatTransferRef(transferID string) (string, error) {
	canonical := transferID != "" && (transferID[0] != '0' || len(transferID) == 1)
	for i := 0; canonical && i < len(transferID); i++ {
		canonical = transferID[i] >= '0' && transferID[i] <= '9'
	}
	if !canonical {
		return "", &errors.ValidationError{Msg: fmt.Sprintf("transfer_id %q must be an unsigned 128-bit decimal, without sign, spaces or a leading zero", transferID)}
	}
	value, ok := new(big.Int).SetString(transferID, 10)
	if !ok || value.Cmp(maxTransferID) > 0 {
		return "", &errors.ValidationError{Msg: fmt.Sprintf("transfer_id %q is above the largest 128-bit transfer ID", transferID)}
	}
	if value.Sign() == 0 {
		return transferRefPrefix + base58.Encode([]byte{0}), nil
	}
	return transferRefPrefix + base58.Encode(value.Bytes()), nil
}

// ParseTransferRef reads a transfer reference, "xfr_" and the base58 of the
// transfer's unsigned 128-bit value, as statement and ledger files written
// from devnet 0.94.2 on carry it, and returns the decimal transfer ID
// ConnectRPC uses. Compare the result with models.LedgerTransfer.TransferID,
// as Transfers.List returns it, to join a file's row to its transfer.
// "xfr_1" is "0".
//
// Another prefix or none (matched case by case), no digits, a character
// outside the base58 alphabet, a leading "1" before other digits (so one
// transfer has one spelling) and a value above the largest 128-bit transfer ID
// are refused with *errors.ValidationError.
func ParseTransferRef(reference string) (string, error) {
	digits, ok := strings.CutPrefix(reference, transferRefPrefix)
	canonical := ok && digits != "" && (digits[0] != '1' || len(digits) == 1)
	for i := 0; canonical && i < len(digits); i++ {
		canonical = base58Digits[digits[i]] != 0xFF
	}
	if !canonical {
		return "", &errors.ValidationError{Msg: fmt.Sprintf("transfer reference %q must be %s and a canonical base58 transfer ID", reference, transferRefPrefix)}
	}
	value := new(big.Int)
	base := big.NewInt(58)
	for i := 0; i < len(digits); i++ {
		value.Mul(value, base).Add(value, big.NewInt(int64(base58Digits[digits[i]])))
		if value.Cmp(maxTransferID) > 0 {
			return "", &errors.ValidationError{Msg: fmt.Sprintf("transfer reference %q is above the largest 128-bit transfer ID", reference)}
		}
	}
	return value.String(), nil
}
