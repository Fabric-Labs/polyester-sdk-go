package catalogs

import (
	"fmt"
	"math"
	"regexp"
	"strconv"
	"strings"

	"github.com/Fabric-Labs/polyester-sdk-go/errors"
	"github.com/Fabric-Labs/polyester-sdk-go/models"
)

// FloorQuantityForSymbol returns qty rounded down onto symbol's quantity
// grid, as an order-base QtyScaled bound to the pair.
//
// The grid is the pair's base_quantity_scale and step_size in the loaded spot
// config: the result is the largest multiple of step_size, in whole units of
// the scale, that is not larger than qty. Digits past the scale are dropped,
// never rounded up, so the result is at most qty and less than one step
// below it. With scale 8 and step 0.000001, 123.45678912 is 123.456789. A
// scale of 0 is valid. The arithmetic is exact, on integers.
//
// qty is a decimal string (QtyFromDecimal) or a base QtyScaled
// (QtyFromScaled), such as a fill's CumQty; a QtyScaled without a scale is in
// the pair's units, as Orders.Create reads it. The result carries the pair's
// scale, symbol and symbol_id, so QtyFromScaled(result) is taken as it is by
// an order on the pair and refused by one on another pair.
//
// Flooring is opt-in: Orders.Create and the other order calls still refuse a
// quantity with more decimals than the scale, and send one off the step for
// the server to refuse; they never round. It checks neither balance nor the
// pair's minimum or maximum order size or notional.
//
// It returns an *errors.ValidationError with no Code, naming the field it
// refuses, when the spot config is not loaded (call Client.WaitForCatalogs
// first) or does not list symbol; when the pair's base_quantity_scale or
// step_size is missing or unusable, the step is not positive, or it is not a
// whole number of units of the scale; when qty is unset, negative, not a
// decimal, above the int64 range, or a QtyScaled of another pair or a quote
// amount; and when the result would be zero.
func (m *Manager) FloorQuantityForSymbol(symbol string, qty models.QtyInput) (models.QtyScaled, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if len(m.pairsLocked()) == 0 {
		reason := ""
		if m.hydrationErr != nil {
			reason = " (" + m.hydrationErr.Error() + ")"
		}
		return refuseFloor("spot catalog is not loaded%s; call Client.WaitForCatalogs before flooring a quantity", reason)
	}
	var pair map[string]any
	if symbol != "" {
		pair = m.pairForSymbolLocked(symbol)
	}
	if pair == nil {
		return refuseFloor("symbol %q is not in the loaded spot catalog", symbol)
	}
	scale, err := floorScale(pair, symbol)
	if err != nil {
		return models.QtyScaled{}, err
	}
	step, stepUnits, err := floorStep(pair, symbol, scale)
	if err != nil {
		return models.QtyScaled{}, err
	}
	symbolID := intish(pair["symbol_id"])
	if symbolID == nil {
		symbolID = intish(pair["symbolId"])
	}
	value, err := floorInput(qty, symbol, symbolID, scale)
	if err != nil {
		return models.QtyScaled{}, err
	}
	units, _, fits := floorUnits(value, scale)
	if !fits || units > math.MaxInt64 {
		return refuseFloor("qty exceeds int64 range")
	}
	// stepUnits is 0 for a step of 10^19 units or more, larger than any
	// int64 quantity.
	var floored uint64
	if stepUnits > 0 {
		floored = units - units%stepUnits
	}
	if floored == 0 {
		return refuseFloor("qty %s floors to zero on %s's step_size %s", shownDecimal(value), symbol, shownDecimal(step))
	}
	out := models.MustQtyScaled(int64(floored)).WithScale(scale).WithSymbol(symbol)
	if symbolID != nil {
		out = out.WithSymbolID(*symbolID)
	}
	return out, nil
}

// signedDecimalPattern is a plain decimal with an optional minus sign: no
// exponent, no plus sign, ASCII digits on both sides of any point.
var signedDecimalPattern = regexp.MustCompile(`^-?\d+(\.\d+)?$`)

// maxShownDecimal bounds how much of a decimal an error message quotes.
const maxShownDecimal = 64

// int64Digits is the number of digits of 10^19, the first unit count past
// the int64 range.
const int64Digits = 19

func refuseFloor(format string, args ...any) (models.QtyScaled, error) {
	return models.QtyScaled{}, &errors.ValidationError{Msg: fmt.Sprintf(format, args...)}
}

// floorScale reads the pair's base_quantity_scale.
func floorScale(pair map[string]any, symbol string) (int, error) {
	for _, key := range []string{"base_quantity_scale", "baseQuantityScale", "qtyScale"} {
		value, ok := pair[key]
		if !ok || value == nil {
			continue
		}
		scale, err := parseIntExact(value, key)
		if err != nil || scale > maxProtocolScale {
			return 0, &errors.ValidationError{Msg: fmt.Sprintf(
				"catalog base_quantity_scale for %q must be an integer from 0 to %d", symbol, maxProtocolScale)}
		}
		return scale, nil
	}
	return 0, &errors.ValidationError{Msg: fmt.Sprintf("catalog base_quantity_scale for %q is missing", symbol)}
}

// floorStep reads the pair's step_size as written and in units of scale. The
// units are 0 when the step is 10^19 units or more.
func floorStep(pair map[string]any, symbol string, scale int) (string, uint64, error) {
	raw, ok := pair["step_size"]
	if !ok || raw == nil {
		raw = pair["stepSize"]
	}
	if raw == nil || raw == "" {
		return "", 0, &errors.ValidationError{Msg: fmt.Sprintf("catalog step_size for %q is missing", symbol)}
	}
	text, isString := raw.(string)
	if !isString || !signedDecimalPattern.MatchString(text) {
		return "", 0, &errors.ValidationError{Msg: fmt.Sprintf(
			"catalog step_size for %q must be a positive decimal string", symbol)}
	}
	unsigned, negative := strings.CutPrefix(text, "-")
	if negative || zeroDecimal(unsigned) {
		return "", 0, &errors.ValidationError{Msg: fmt.Sprintf(
			"catalog step_size for %q must be positive, not %s", symbol, shownDecimal(text))}
	}
	units, dropped, fits := floorUnits(unsigned, scale)
	if !fits {
		return unsigned, 0, nil
	}
	if dropped || units == 0 {
		return "", 0, &errors.ValidationError{Msg: fmt.Sprintf(
			"catalog step_size %s for %q is not a whole number of base_quantity_scale %d units",
			shownDecimal(unsigned), symbol, scale)}
	}
	return unsigned, units, nil
}

// floorInput returns qty as an unsigned plain decimal string, read exactly.
func floorInput(qty models.QtyInput, symbol string, symbolID *uint32, scale int) (string, error) {
	if q, ok := qty.ScaledValue(); ok {
		if err := q.CompatibleWith(models.QuantityDomainOrderBase, nil, symbol, symbolID); err != nil {
			return "", &errors.ValidationError{Msg: "qty: " + err.Error()}
		}
		if q.Scaled() < 0 {
			return "", &errors.ValidationError{Msg: "qty must be non-negative"}
		}
		own := scale
		if s := q.Scale(); s != nil {
			own = *s
		}
		if own < 0 || own > maxProtocolScale {
			return "", &errors.ValidationError{Msg: fmt.Sprintf(
				"qty.scale must be from 0 to %d, not %d", maxProtocolScale, own)}
		}
		return q.WithScale(own).Format()
	}
	if text, ok := qty.Decimal(); ok {
		// Trimmed as the order calls trim a decimal quantity.
		text = strings.TrimSpace(text)
		if !signedDecimalPattern.MatchString(text) {
			return "", &errors.ValidationError{Msg: "qty must be a valid decimal string"}
		}
		unsigned, negative := strings.CutPrefix(text, "-")
		if negative && !zeroDecimal(unsigned) {
			return "", &errors.ValidationError{Msg: "qty must be non-negative"}
		}
		return unsigned, nil
	}
	return "", &errors.ValidationError{Msg: "qty is required"}
}

// floorUnits returns floor(value × 10^scale) for an unsigned plain decimal,
// and whether a nonzero digit past the scale was dropped. fits is false when
// the result is 10^19 or more; no string longer than value is built.
func floorUnits(value string, scale int) (units uint64, dropped, fits bool) {
	intPart, fracPart, _ := strings.Cut(value, ".")
	if len(fracPart) > scale {
		dropped = strings.TrimRight(fracPart[scale:], "0") != ""
		fracPart = fracPart[:scale]
	}
	digits := strings.TrimLeft(intPart+fracPart, "0")
	if digits == "" {
		return 0, dropped, true
	}
	pad := scale - len(fracPart)
	if len(digits)+pad > int64Digits {
		return 0, dropped, false
	}
	// At most 19 digits: below 10^19, within uint64.
	units, err := strconv.ParseUint(digits+strings.Repeat("0", pad), 10, 64)
	if err != nil {
		return 0, dropped, false
	}
	return units, dropped, true
}

func zeroDecimal(unsigned string) bool {
	return strings.Trim(unsigned, "0.") == ""
}

// shownDecimal is text for an error message, shortened when it is long.
func shownDecimal(text string) string {
	if len(text) <= maxShownDecimal {
		return text
	}
	return fmt.Sprintf("%s... (%d characters)", text[:maxShownDecimal], len(text))
}
