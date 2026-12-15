package codecs

import (
	"errors"
	"strings"
	"testing"

	sdkerrors "github.com/Fabric-Labs/polyester-sdk-go/errors"
	"github.com/Fabric-Labs/polyester-sdk-go/internal/refusalfault"
	"github.com/Fabric-Labs/polyester-sdk-go/publicid"
)

// An account or sub-account ID is taken as the API writes it, "acc_" and the
// base58 public ID.
func TestParseAccountIDTakesThePrefixedID(t *testing.T) {
	id := publicid.Format(publicid.Account, 42)
	got, err := ParseAccountID(id, "account_id")
	if err != nil || got != 42 {
		t.Errorf("ParseAccountID(%q) = %d, %v; want 42", id, got, err)
	}
	sub, err := ParseOptionalSubaccountID(new(id))
	if err != nil || sub == nil || *sub != 42 {
		t.Errorf("ParseOptionalSubaccountID(%s) = %v, %v; want 42", id, sub, err)
	}
}

// Only the exact lower-case "acc_" and a canonical base58 ID are taken.
// Every other spelling, the bare base58 ID included, is refused before
// sending, as a malformed ID naming the field and the prefix, never read as
// another ID.
func TestParseAccountIDRefusesOtherSpellings(t *testing.T) {
	bare := FormatID(42)
	for _, value := range []string{
		bare,
		"acc_",
		"ACC_" + bare,
		"Acc_" + bare,
		"acc_acc_" + bare,
		"acc-" + bare,
		"_" + bare,
		" acc_" + bare,
		"acc_" + bare + " ",
		"acc_ " + bare,
		"\tacc_" + bare,
		"acc_1" + bare,
		"acc_0",
		"ord_" + bare,
	} {
		got, err := ParseAccountID(value, "account_id")
		var validation *sdkerrors.ValidationError
		if !errors.As(err, &validation) || !errors.Is(err, refusalfault.ErrMalformedID) {
			t.Errorf("ParseAccountID(%q) = %d, %v; want a malformed-ID ValidationError", value, got, err)
			continue
		}
		if !strings.HasPrefix(err.Error(), "account_id ") || !strings.Contains(err.Error(), "acc_") {
			t.Errorf("ParseAccountID(%q) error %q does not name account_id and acc_", value, err)
		}
	}
	// "acc_1" names account 0, refused as a zero ID.
	if _, err := ParseAccountID("acc_1", "account_id"); !errors.Is(err, refusalfault.ErrZeroID) {
		t.Errorf(`ParseAccountID("acc_1") = %v; want the zero-ID refusal`, err)
	}
}

// IDs of other kinds take their own prefix only: "acc_" names an account.
func TestParseFieldIDRefusesTheAccountPrefix(t *testing.T) {
	if got, err := ParseKindID(publicid.StatementExport, publicid.Format(publicid.Account, 42), "export_id"); err == nil {
		t.Errorf("ParseKindID(StatementExport, acc_...) = %d; want a ValidationError", got)
	}
}
