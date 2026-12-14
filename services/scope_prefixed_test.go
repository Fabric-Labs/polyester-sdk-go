package services_test

import (
	stderrors "errors"
	"strings"
	"testing"

	"github.com/Fabric-Labs/polyester-sdk-go/codecs"
	sdkerrors "github.com/Fabric-Labs/polyester-sdk-go/errors"
	"github.com/Fabric-Labs/polyester-sdk-go/services"
)

// An account dict may name its sub-account under both keys, one bare and one
// with the "acc_" prefix the API writes: both keys name the same
// sub-account, which resolves to its bare ID.
func TestAccountDictKeysNameOneSubAccountInEitherForm(t *testing.T) {
	bare := codecs.FormatID(42)
	prefixed := codecs.AccountIDPrefix + bare
	for _, dict := range []map[string]string{
		{"subaccountId": prefixed, "sub_account_id": bare},
		{"subaccountId": bare, "sub_account_id": prefixed},
		{"subaccountId": prefixed, "sub_account_id": prefixed},
	} {
		got, err := services.ScopedSubAccountID(dict, nil, nil)
		if err != nil || got == nil || *got != bare {
			t.Errorf("ScopedSubAccountID(%v) = %v, %v; want %q", dict, deref(got), err, bare)
		}
		got, err = (&services.ScopedSubAccount{}).ResolveSubAccountID(nil, dict)
		if err != nil || got == nil || *got != bare {
			t.Errorf("ResolveSubAccountID(nil, %v) = %v, %v; want %q", dict, deref(got), err, bare)
		}
	}
	// Two different sub-accounts are still refused, in either form.
	other := codecs.FormatID(43)
	for _, dict := range []map[string]string{
		{"subaccountId": prefixed, "sub_account_id": other},
		{"subaccountId": codecs.AccountIDPrefix + other, "sub_account_id": bare},
	} {
		_, err := services.ScopedSubAccountID(dict, nil, nil)
		var validation *sdkerrors.ValidationError
		if !stderrors.As(err, &validation) || !strings.Contains(err.Error(), "two sub-accounts") {
			t.Errorf("ScopedSubAccountID(%v) = %v; want the two-sub-accounts refusal", dict, err)
		}
	}
	// Two spellings of sub-account 0 name one sub-account, refused as 0.
	_, err := services.ScopedSubAccountID(map[string]string{"subaccountId": "1", "sub_account_id": "acc_1"}, nil, nil)
	if err == nil || !strings.Contains(err.Error(), "non-zero") {
		t.Errorf("sub-account 0 under both keys = %v; want the zero-ID refusal", err)
	}
}

// The exported sub-account resolvers return the bare base58 ID, as
// ResolveAccountID does, whichever form the sub-account was given in.
func TestSubAccountResolversReturnTheBareID(t *testing.T) {
	bare := codecs.FormatID(42)
	prefixed := codecs.AccountIDPrefix + bare
	check := func(name string, got *string, err error) {
		t.Helper()
		if err != nil || got == nil || *got != bare {
			t.Errorf("%s = %v, %v; want %q", name, deref(got), err, bare)
		}
	}
	got, err := services.ScopedSubAccountID(nil, &prefixed, nil)
	check("ScopedSubAccountID(nil, &acc_)", got, err)
	got, err = services.ScopedSubAccountID(prefixed, nil, nil)
	check("ScopedSubAccountID(acc_ string)", got, err)
	got, err = services.ScopedSubAccountID(map[string]string{"subaccountId": prefixed}, nil, nil)
	check("ScopedSubAccountID(dict)", got, err)
	got, err = services.ScopedSubAccountID("active", nil, &prefixed)
	check("ScopedSubAccountID(active, default acc_)", got, err)
	got, err = services.ScopedSubAccountID(nil, nil, &prefixed)
	check("ScopedSubAccountID(nil, default acc_)", got, err)

	scoped := &services.ScopedSubAccount{}
	got, err = scoped.ResolveSubAccountID(prefixed, nil)
	check("ResolveSubAccountID(acc_ string)", got, err)
	got, err = scoped.ResolveSubAccountID(&prefixed, nil)
	check("ResolveSubAccountID(&acc_)", got, err)
	got, err = scoped.ResolveSubAccountID(nil, prefixed)
	check("ResolveSubAccountID(nil, acc_ account)", got, err)
	got, err = (&services.ScopedSubAccount{DefaultSubAccountID: &prefixed}).ResolveSubAccountID(nil, nil)
	check("ResolveSubAccountID with an acc_ default", got, err)

	// A bare ID stays as it is.
	got, err = scoped.ResolveSubAccountID(bare, nil)
	check("ResolveSubAccountID(bare)", got, err)
}
