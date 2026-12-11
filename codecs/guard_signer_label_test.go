package codecs

import (
	stderrors "errors"
	"testing"

	sdkerrors "github.com/Fabric-Labs/polyester-sdk-go/errors"
	guardv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/chain/guard/v1"
)

// A protected action's label names an action, names none (empty, blank or
// the unspecified value, which the API refuses as required), or is refused:
// one that names no action can't be sent.
func TestProtectedActionFromLabel(t *testing.T) {
	named := map[string]guardv1.ProtectedAction{
		"funding_add_external_whitelist":                             guardv1.ProtectedAction_PROTECTED_ACTION_FUNDING_ADD_EXTERNAL_WHITELIST,
		"Funding-Add-External-Whitelist":                             guardv1.ProtectedAction_PROTECTED_ACTION_FUNDING_ADD_EXTERNAL_WHITELIST,
		" PROTECTED_ACTION_FUNDING_SET_INTERNAL_WHITELIST_REQUIRED ": guardv1.ProtectedAction_PROTECTED_ACTION_FUNDING_SET_INTERNAL_WHITELIST_REQUIRED,
		"":                             guardv1.ProtectedAction_PROTECTED_ACTION_UNSPECIFIED,
		"   ":                          guardv1.ProtectedAction_PROTECTED_ACTION_UNSPECIFIED,
		"unspecified":                  guardv1.ProtectedAction_PROTECTED_ACTION_UNSPECIFIED,
		"PROTECTED_ACTION_UNSPECIFIED": guardv1.ProtectedAction_PROTECTED_ACTION_UNSPECIFIED,
	}
	for label, want := range named {
		got, err := ProtectedActionFromLabel(label)
		if err != nil || got != want {
			t.Errorf("ProtectedActionFromLabel(%q) = %v, %v; want %v", label, got, err, want)
		}
	}
	for _, label := range []string{"withdraw", "no_such_action", "PROTECTED_ACTION_"} {
		_, err := ProtectedActionFromLabel(label)
		var validation *sdkerrors.ValidationError
		if !stderrors.As(err, &validation) || validation.Msg != "Unknown protected action: "+label || validation.Code != "" {
			t.Errorf("ProtectedActionFromLabel(%q) error = %v, want an uncoded unknown action refusal", label, err)
		}
	}
}
