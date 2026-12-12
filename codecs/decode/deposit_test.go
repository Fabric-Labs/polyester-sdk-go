package decode_test

import (
	"errors"
	"testing"

	"github.com/Fabric-Labs/polyester-sdk-go/codecs/decode"
	sdkerrors "github.com/Fabric-Labs/polyester-sdk-go/errors"
	chaindepositv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/chain/deposit/v1"
)

func TestCreateDepositAddressRejectsMissingRequiredEntity(t *testing.T) {
	_, err := decode.CreateDepositAddressFromProto(
		&chaindepositv1.CreateDepositAddressResponse{},
	)
	var transportErr *sdkerrors.TransportError
	if !errors.As(err, &transportErr) {
		t.Fatalf("expected TransportError, got %T: %v", err, err)
	}
}

// As a create refuses an empty or blank address, so does each listed one.
func TestListDepositAddressesRefusesABlankAddress(t *testing.T) {
	for _, address := range []string{"", "   "} {
		_, err := decode.DepositAddressesListFromProto(&chaindepositv1.ListDepositAddressesResponse{
			DepositAddresses: []*chaindepositv1.DepositAddress{
				{ChainId: 1, DepositAddress: "0xabc"},
				{ChainId: 2, DepositAddress: address},
			},
		})
		var transportErr *sdkerrors.TransportError
		if !errors.As(err, &transportErr) || transportErr.Msg != "invalid ListDepositAddresses response: empty deposit address" {
			t.Fatalf("%q: err=%v", address, err)
		}
		_, err = decode.CreateDepositAddressFromProto(&chaindepositv1.CreateDepositAddressResponse{
			DepositAddress: &chaindepositv1.DepositAddress{ChainId: 2, DepositAddress: address},
		})
		if !errors.As(err, &transportErr) {
			t.Fatalf("create %q: err=%v", address, err)
		}
	}
}
