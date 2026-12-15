package codecs

import "github.com/Fabric-Labs/polyester-sdk-go/publicid"

// The public IDs the tests pass as parameters, as the API writes them: the
// kind's prefix and the base58 of n.
func ordID(n uint64) string { return publicid.Format(publicid.Order, n) }
func trgID(n uint64) string { return publicid.Format(publicid.Trigger, n) }
func accID(n uint64) string { return publicid.Format(publicid.Account, n) }
