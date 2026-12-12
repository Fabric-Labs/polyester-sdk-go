package decode

import (
	"strings"

	sdkerrors "github.com/Fabric-Labs/polyester-sdk-go/errors"
	chaindepositv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/chain/deposit/v1"
	"github.com/Fabric-Labs/polyester-sdk-go/models"
)

func depositAddress(msg *chaindepositv1.DepositAddress) models.DepositAddress {
	if msg == nil {
		return models.DepositAddress{}
	}
	return models.DepositAddress{ChainID: msg.GetChainId(), DepositAddress: msg.GetDepositAddress()}
}

// DepositAddressesListFromProto decodes the listed deposit addresses. An
// empty or blank address returns a *errors.TransportError, as a created one
// does.
func DepositAddressesListFromProto(msg *chaindepositv1.ListDepositAddressesResponse) (models.DepositAddressesList, error) {
	out := make([]models.DepositAddress, 0, len(msg.GetDepositAddresses()))
	for _, a := range msg.GetDepositAddresses() {
		address := depositAddress(a)
		if strings.TrimSpace(address.DepositAddress) == "" {
			return models.DepositAddressesList{}, &sdkerrors.TransportError{
				Msg: "invalid ListDepositAddresses response: empty deposit address",
			}
		}
		out = append(out, address)
	}
	return models.DepositAddressesList{Addresses: out}, nil
}

func CreateDepositAddressFromProto(msg *chaindepositv1.CreateDepositAddressResponse) (models.DepositAddress, error) {
	if msg.GetDepositAddress() == nil {
		return models.DepositAddress{}, &sdkerrors.TransportError{
			Msg: "invalid CreateDepositAddress response: missing deposit_address",
		}
	}
	result := depositAddress(msg.GetDepositAddress())
	if strings.TrimSpace(result.DepositAddress) == "" {
		return models.DepositAddress{}, &sdkerrors.TransportError{
			Msg: "invalid CreateDepositAddress response: empty deposit address",
		}
	}
	return result, nil
}
