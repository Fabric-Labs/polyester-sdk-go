package codecs

import (
	"errors"
	"strings"
	"testing"

	sdkerrors "github.com/Fabric-Labs/polyester-sdk-go/errors"
	"github.com/Fabric-Labs/polyester-sdk-go/internal/refusalfault"
)

// An account or sub-account ID is taken as the API writes it, "acc_" and the
// base58 public ID, or as the bare base58 public ID. Both name the same
// account.
func TestParseAccountIDTakesTheRESTPrefix(t *testing.T) {
	bare := FormatID(42)
	for _, value := range []string{bare, AccountIDPrefix + bare} {
		got, err := ParseAccountID(value, "account_id")
		if err != nil || got != 42 {
			t.Errorf("ParseAccountID(%q) = %d, %v; want 42", value, got, err)
		}
	}
	got, err := ParseOptionalSubaccountID(new(AccountIDPrefix + bare))
	if err != nil || got == nil || *got != 42 {
		t.Errorf("ParseOptionalSubaccountID(acc_%s) = %v, %v; want 42", bare, got, err)
	}
}

// Only the exact lower-case "acc_" is taken off, once. Every other spelling
// is refused before sending, as a malformed ID, never read as another ID.
func TestParseAccountIDRefusesOtherPrefixes(t *testing.T) {
	bare := FormatID(42)
	for _, value := range []string{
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
		if !strings.HasPrefix(err.Error(), "account_id ") {
			t.Errorf("ParseAccountID(%q) error %q does not name account_id", value, err)
		}
	}
	// "acc_1" names account 0, refused as "1" is.
	if _, err := ParseAccountID("acc_1", "account_id"); !errors.Is(err, refusalfault.ErrZeroID) {
		t.Errorf(`ParseAccountID("acc_1") = %v; want the zero-ID refusal`, err)
	}
	// The prefix alone names no ID: its refusal says so.
	if _, err := ParseAccountID("acc_", "account_id"); err == nil || !strings.Contains(err.Error(), "acc_") {
		t.Errorf(`ParseAccountID("acc_") = %v; want a refusal naming the prefix`, err)
	}
}

// IDs of other kinds keep the bare form only: "acc_" names an account.
func TestIDToIntRefusesTheAccountPrefix(t *testing.T) {
	if got, err := IDToInt(AccountIDPrefix+FormatID(42), "export_id"); err == nil {
		t.Errorf("IDToInt(acc_...) = %d; want a ValidationError", got)
	}
}
