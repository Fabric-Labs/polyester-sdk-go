package codecs

import (
	"errors"
	"testing"

	sdkerrors "github.com/Fabric-Labs/polyester-sdk-go/errors"
	orderv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/orders/v1"
	"github.com/Fabric-Labs/polyester-sdk-go/models"
)

func encodeMarketClientRefPrice(ref string) error {
	symbolID := uint32(1)
	price := models.PriceFromDecimal(ref)
	_, err := OrderIntentToProto(models.CreateOrderRequest{
		SymbolID:             &symbolID,
		Side:                 "buy",
		OrderType:            "market",
		Qty:                  models.QtyFromDecimal("1"),
		MarketClientRefPrice: &price,
	}, 8, 6)
	return err
}

// A market client reference price is refused with ERROR_CODE_BAD_PRICE when
// it is a number that is not positive: after trimming the outer whitespace,
// a well-formed decimal, or a minus sign directly followed by one, whatever
// its scale or size. Anything else is malformed and keeps the uncoded
// invalid decimal refusal.
func TestMarketClientRefPriceRefusalCodes(t *testing.T) {
	for _, ref := range []string{
		"0", "0.00", "-0", "-0.00", "-1", " -1 ", "-0.000000001",
		"-0.0000000001", "-99999999999999999999",
	} {
		var validation *sdkerrors.ValidationError
		err := encodeMarketClientRefPrice(ref)
		if !errors.As(err, &validation) || validation.Code != orderv1.ErrorCode_ERROR_CODE_BAD_PRICE.String() ||
			validation.Msg != "market_client_ref_price must be positive" {
			t.Errorf("%q: err = %#v, want ERROR_CODE_BAD_PRICE \"market_client_ref_price must be positive\"", ref, err)
		}
	}
	for _, ref := range []string{
		"+1", "--1", "-", "-abc", "- 1", "-\t1", "-\n1", " - 1", "-.5", "-1.", "",
	} {
		var validation *sdkerrors.ValidationError
		err := encodeMarketClientRefPrice(ref)
		if !errors.As(err, &validation) || validation.Code != "" ||
			validation.Msg != "market_client_ref_price must be a valid decimal string" {
			t.Errorf("%q: err = %#v, want the uncoded invalid decimal refusal", ref, err)
		}
	}
}
