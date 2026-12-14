package codecs

import (
	"github.com/Fabric-Labs/polyester-sdk-go/errors"
	lifecyclev1 "github.com/Fabric-Labs/polyester-sdk-go/gen/chain/lifecycle/v1"
)

// TxLookupKindFromLabel maps a transaction lookup kind to the proto enum:
// "source" (only the transaction that started a flow) or "any" (any
// transaction of a flow). Any other value, "" and other spellings included,
// is a *errors.ValidationError.
func TxLookupKindFromLabel(value string) (lifecyclev1.TxLookupKind, error) {
	switch value {
	case "source":
		return lifecyclev1.TxLookupKind_TX_SOURCE, nil
	case "any":
		return lifecyclev1.TxLookupKind_TX_ANY, nil
	}
	return 0, &errors.ValidationError{Msg: "lookup_kind must be 'source' or 'any'"}
}
