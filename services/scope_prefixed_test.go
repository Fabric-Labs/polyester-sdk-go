package services_test

import (
	stderrors "errors"
	"strings"
	"testing"

	sdkerrors "github.com/Fabric-Labs/polyester-sdk-go/errors"
	"github.com/Fabric-Labs/polyester-sdk-go/publicid"
	"github.com/Fabric-Labs/polyester-sdk-go/services"
)

// An account dict may name its sub-account under both keys, each as the API
// writes it, "acc_" and the base58 public ID: both keys name the same
// sub-account, which resolves to that public ID.
func TestAccountDictKeysNameOneSubAccount(t *testing.T) {
	prefixed := publicid.Format(publicid.Account, 42)
	dict := map[string]string{"subaccountId": prefixed, "sub_account_id": prefixed}
	got, err := services.ScopedSubAccountID(dict, nil, nil)
	if err != nil || got == nil || *got != prefixed {
		t.Errorf("ScopedSubAccountID(%v) = %v, %v; want %q", dict, deref(got), err, prefixed)
	}
	got, err = (&services.ScopedSubAccount{}).ResolveSubAccountID(nil, dict)
	if err != nil || got == nil || *got != prefixed {
		t.Errorf("ResolveSubAccountID(nil, %v) = %v, %v; want %q", dict, deref(got), err, prefixed)
	}
	// Two different sub-accounts are still refused.
	other := publicid.Format(publicid.Account, 43)
	for _, dict := range []map[string]string{
		{"subaccountId": prefixed, "sub_account_id": other},
		{"subaccountId": other, "sub_account_id": prefixed},
	} {
		_, err := services.ScopedSubAccountID(dict, nil, nil)
		var validation *sdkerrors.ValidationError
		if !stderrors.As(err, &validation) || !strings.Contains(err.Error(), "two sub-accounts") {
			t.Errorf("ScopedSubAccountID(%v) = %v; want the two-sub-accounts refusal", dict, err)
		}
	}
	// A bare base58 ID under either key is refused, never read as the
	// sub-account the other key names.
	bare := strings.TrimPrefix(prefixed, "acc_")
	for _, dict := range []map[string]string{
		{"subaccountId": prefixed, "sub_account_id": bare},
		{"subaccountId": bare, "sub_account_id": prefixed},
		{"subaccountId": bare},
	} {
		got, err := services.ScopedSubAccountID(dict, nil, nil)
		var validation *sdkerrors.ValidationError
		if !stderrors.As(err, &validation) {
			t.Errorf("ScopedSubAccountID(%v) = %v, %v; want a ValidationError", dict, deref(got), err)
		}
	}
	// Sub-account 0 under both keys is refused as 0.
	_, err = services.ScopedSubAccountID(map[string]string{"subaccountId": "acc_1", "sub_account_id": "acc_1"}, nil, nil)
	if err == nil || !strings.Contains(err.Error(), "non-zero") {
		t.Errorf("sub-account 0 under both keys = %v; want the zero-ID refusal", err)
	}
}

// The exported sub-account resolvers return the "acc_" public ID, as
// ResolveAccountID does, from every way of naming the sub-account, and
// refuse a bare base58 ID.
func TestSubAccountResolversReturnThePrefixedID(t *testing.T) {
	prefixed := publicid.Format(publicid.Account, 42)
	check := func(name string, got *string, err error) {
		t.Helper()
		if err != nil || got == nil || *got != prefixed {
			t.Errorf("%s = %v, %v; want %q", name, deref(got), err, prefixed)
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
	got, err = scoped.ResolveSubAccountID(uint64(42), nil)
	check("ResolveSubAccountID(42)", got, err)

	// A bare ID is refused, naming the parameter and the prefix it takes.
	bare := strings.TrimPrefix(prefixed, "acc_")
	if got, err := scoped.ResolveSubAccountID(bare, nil); err == nil || !strings.Contains(err.Error(), "sub_account_id") || !strings.Contains(err.Error(), "acc_") {
		t.Errorf("ResolveSubAccountID(bare) = %v, %v; want a refusal naming sub_account_id and acc_", deref(got), err)
	}
}
