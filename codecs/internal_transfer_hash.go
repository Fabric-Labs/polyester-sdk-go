package codecs

import (
	"crypto/sha256"
	"encoding/binary"
	"regexp"
	"strings"

	transferv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/transfer/v1"
)

// internalTransferBatchHashDomain starts every internal transfer batch
// request fingerprint.
const internalTransferBatchHashDomain = "internal-transfer-atomic-batch:v1"

var hexAddress = regexp.MustCompile(`^0x[0-9a-fA-F]{40}$`)

// InternalTransferBatchRequestHash is the 32-byte SHA-256 fingerprint of a
// batch create request's ordered legs, as the server stores it with the
// batch: the bytes of "internal-transfer-atomic-batch:v1", then per leg, in
// request order and every integer as an unsigned 64-bit big-endian value,
// the source subaccount ID (0 when omitted), the destination (1 and the root
// account ID, 2 and the subaccount ID, or 3, the byte length and the UTF-8
// bytes of the smart-account address, trimmed of surrounding Unicode
// whitespace and lowercased when it is a 0x-prefixed 40-hex address; an
// unset destination is 0 alone), the asset ID, and the amount's high and low
// 18-decimal words (0 when unset). Neither the idempotency key nor any
// serialized form is part of it.
func InternalTransferBatchRequestHash(legs []*transferv1.InternalTransferBatchLeg) [32]byte {
	h := sha256.New()
	h.Write([]byte(internalTransferBatchHashDomain))
	word := func(v uint64) {
		var b [8]byte
		binary.BigEndian.PutUint64(b[:], v)
		h.Write(b[:])
	}
	for _, leg := range legs {
		word(leg.GetSubaccountId())
		switch dest := leg.GetDestination().(type) {
		case *transferv1.InternalTransferBatchLeg_DestinationAccountId:
			word(1)
			word(dest.DestinationAccountId)
		case *transferv1.InternalTransferBatchLeg_DestinationSubaccountId:
			word(2)
			word(dest.DestinationSubaccountId)
		case *transferv1.InternalTransferBatchLeg_DestinationSmartAccountAddress:
			address := strings.TrimSpace(dest.DestinationSmartAccountAddress)
			if hexAddress.MatchString(address) {
				address = strings.ToLower(address)
			}
			word(3)
			word(uint64(len(address)))
			h.Write([]byte(address))
		default:
			word(0)
		}
		word(uint64(leg.GetAssetId()))
		word(leg.GetAmountE18().GetHi())
		word(leg.GetAmountE18().GetLo())
	}
	var sum [32]byte
	copy(sum[:], h.Sum(nil))
	return sum
}
