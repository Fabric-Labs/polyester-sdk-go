// Package ordercode names an Orders API refusal in the one form every order
// path uses: the full orders.v1 ErrorCode name, as errors.APIError.Code reads
// it (ERROR_CODE_MIN_QTY).
package ordercode

import (
	"fmt"
	"strings"

	orderv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/orders/v1"
	"github.com/Fabric-Labs/polyester-sdk-go/internal/unpublished"
)

const prefix = "ERROR_CODE_"

// CellBookFull is ERROR_CODE_CELL_BOOK_FULL (338): the market's order book
// held its maximum number of resting orders, so the order could not rest.
const CellBookFull = "ERROR_CODE_CELL_BOOK_FULL"

// Unpublished are the ErrorCode values the contract defines that this SDK's
// generated orders/v1 does not name yet (unpublished.OrderCodes), by name.
// The next generation from the published protos names them; until then this
// table reads them.
var Unpublished = func() map[string]int32 {
	values := make(map[string]int32, len(unpublished.OrderCodes))
	for number, name := range unpublished.OrderCodes {
		values[name] = number
	}
	return values
}()

// unpublishedNames is Unpublished by number.
var unpublishedNames = unpublished.OrderCodes

// Known reports whether this SDK names code: the generated enum or
// Unpublished does.
func Known(code orderv1.ErrorCode) bool {
	_, generated := orderv1.ErrorCode_name[int32(code)]
	_, unpublished := unpublishedNames[int32(code)]
	return generated || unpublished
}

// Name names code by its full ErrorCode name, ERROR_CODE_UNSPECIFIED for
// zero. A number this SDK does not know reads UNKNOWN_ERROR_CODE(n).
func Name(code orderv1.ErrorCode) string {
	if name, ok := orderv1.ErrorCode_name[int32(code)]; ok {
		return name
	}
	if name, ok := unpublishedNames[int32(code)]; ok {
		return name
	}
	return fmt.Sprintf("UNKNOWN_ERROR_CODE(%d)", int32(code))
}

// FromName names a refusal sent as its name, with or without the
// ERROR_CODE_ prefix (POST_ONLY_CROSS), as Name names its number. A name this
// SDK does not know carries no number, so it is returned unchanged; empty
// stays empty.
func FromName(name string) string {
	if name == "" {
		return ""
	}
	prefixed := name
	if !strings.HasPrefix(name, prefix) {
		prefixed = prefix + name
	}
	if value, ok := orderv1.ErrorCode_value[prefixed]; ok {
		return Name(orderv1.ErrorCode(value))
	}
	if _, ok := Unpublished[prefixed]; ok {
		return prefixed
	}
	return name
}

// Refusal names a batch item's refusal as Name does: from the code of its
// orders.v1 ErrorDetail, or from the name the item carries when the detail
// has no code. Empty for an item with neither.
func Refusal(detail *orderv1.ErrorDetail, name string) string {
	if code := detail.GetCode(); code != orderv1.ErrorCode_ERROR_CODE_UNSPECIFIED {
		return Name(code)
	}
	return FromName(name)
}
