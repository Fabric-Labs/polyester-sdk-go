package codecs

import (
	"errors"
	"testing"

	sdkerrors "github.com/Fabric-Labs/polyester-sdk-go/errors"
	"github.com/Fabric-Labs/polyester-sdk-go/internal/refusalfault"
	"github.com/Fabric-Labs/polyester-sdk-go/models"
	"github.com/Fabric-Labs/polyester-sdk-go/publicid"
)

// The refusals whose mistake decides a code name it with a typed fault that
// errors.Is reports, and stay *errors.ValidationError with their message.
func TestRefusalsNameTheirMistakeWithATypedFault(t *testing.T) {
	_, zeroID := ParseKindID(publicid.Order, ordID(0), "order_id")
	_, zeroAccount := ParseAccountID(accID(0), "sub_account_id")
	_, zeroQty := ParseQtyScaled("0", 8, "qty")
	_, zeroScaled := ResolveQtyScaled(models.QtyFromScaledInt(0), 8, "qty", "", nil)
	_, zeroQuote := ResolveQuoteQtyScaled(models.QtyFromQuoteScaled(0, 2), 2, "max_quote_debit_scaled", "", nil)
	_, zeroPrice := positivePriceTicks(models.PriceFromDecimal("0"), "price", "")
	_, finePrice := ResolvePriceTicks(models.PriceFromDecimal("1.0000000001"), "price", "")
	_, fineQty := ParseQtyScaled("0.000000001", 8, "qty")
	_, malformedID := ParseKindID(publicid.Order, "ord_0", "order_id")
	for _, tc := range []struct {
		name  string
		err   error
		fault error
		msg   string
	}{
		{"id 0", zeroID, refusalfault.ErrZeroID, "order_id must be a non-zero \"ord_\" public ID"},
		{"account 0", zeroAccount, refusalfault.ErrZeroID, "sub_account_id must be a non-zero \"acc_\" public ID"},
		{"qty 0", zeroQty, refusalfault.ErrNotPositive, "qty must be positive"},
		{"scaled qty 0", zeroScaled, refusalfault.ErrNotPositive, "qty must be positive"},
		{"quote 0", zeroQuote, refusalfault.ErrNotPositive, "max_quote_debit_scaled must be positive"},
		{"price 0", zeroPrice, refusalfault.ErrNotPositive, "price must be positive"},
		{"price finer than a tick", finePrice, refusalfault.ErrTooPrecise, "price supports at most 9 decimal places: 1.0000000001"},
		{"qty finer than the scale", fineQty, refusalfault.ErrTooPrecise, "qty supports at most 8 decimal places: 0.000000001"},
		{"malformed id", malformedID, nil, "order_id must be a \"ord_\" public ID in canonical base58, as the API writes it (no spaces, no leading 1)"},
	} {
		validation, ok := tc.err.(*sdkerrors.ValidationError)
		if !ok {
			t.Fatalf("%s: err = %T %v, want a *errors.ValidationError", tc.name, tc.err, tc.err)
		}
		if validation.Msg != tc.msg || validation.Code != "" {
			t.Errorf("%s: (Msg, Code) = (%q, %q), want (%q, \"\")", tc.name, validation.Msg, validation.Code, tc.msg)
		}
		if !errors.Is(tc.err, sdkerrors.ErrPolyester) {
			t.Errorf("%s: errors.Is(err, ErrPolyester) = false", tc.name)
		}
		for _, fault := range []error{refusalfault.ErrZeroID, refusalfault.ErrNotPositive, refusalfault.ErrTooPrecise} {
			if got, want := errors.Is(tc.err, fault), fault == tc.fault; got != want {
				t.Errorf("%s: errors.Is(err, %v) = %v, want %v", tc.name, fault, got, want)
			}
		}
	}
}
