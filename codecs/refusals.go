package codecs

import (
	stderrors "errors"
	"fmt"
	"strings"

	"github.com/Fabric-Labs/polyester-sdk-go/errors"
	orderv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/orders/v1"
	"github.com/Fabric-Labs/polyester-sdk-go/internal/localrefusal"
	"github.com/Fabric-Labs/polyester-sdk-go/internal/refusalfault"
	"github.com/Fabric-Labs/polyester-sdk-go/models"
	"google.golang.org/protobuf/proto"
)

// refusal is a request the SDK refuses before sending, with the contract's
// code for the mistake.
func refusal(code orderv1.ErrorCode, msg string) *errors.ValidationError {
	return &errors.ValidationError{Msg: msg, Code: code.String()}
}

// fieldRefusal is a refusal that also names the field to fix: its Connect
// path in the request and the rule it breaks.
func fieldRefusal(code orderv1.ErrorCode, msg, path, ruleID string) *errors.ValidationError {
	return localrefusal.Field(code, msg, path, ruleID)
}

// schemaRefusal gives an uncoded refusal of a mistake the API refuses with
// its request schema ERROR_CODE_VALIDATION_ERROR and the field path and rule
// ID of the violation the API lists first, keeping its message. Any other
// error is returned as it is.
func schemaRefusal(err error, path, ruleID string) error {
	return localrefusal.Schema(err, path, ruleID)
}

// schemaError is schemaRefusal of a new refusal with message msg.
func schemaError(msg, path, ruleID string) error {
	return schemaRefusal(&errors.ValidationError{Msg: msg}, path, ruleID)
}

// handlerCheck marks err, the refusal of a mistake the request's schema
// allows, as one the API refuses in its handler: after the request's schema
// and its sub-account (refusalfault.ErrHandlerCheck).
func handlerCheck(err error) error {
	return refusalfault.Mark(err, refusalfault.ErrHandlerCheck)
}

// handlerHold holds the first refusal of a mistake the API's handler
// refuses (one marked by handlerCheck) while the request's schema checks run
// on: the API answers a mistake of its schema found after it first.
type handlerHold struct{ err error }

// keep holds err when it is a handler's refusal, the first one held
// answering, and reports whether it was one.
func (h *handlerHold) keep(err error) bool {
	if !stderrors.Is(err, refusalfault.ErrHandlerCheck) {
		return false
	}
	if h.err == nil {
		h.err = err
	}
	return true
}

// settle is the refusal of a request whose checks ended with err, nil when
// they all passed: err when it is a mistake of the schema, otherwise the
// held handler refusal, if any. The SDK's own uncoded refusal (no code and
// no field) answers after a held one, as it did when the handler's refusal
// was returned where it was found.
func (h *handlerHold) settle(err error) error {
	if h.err == nil || (err != nil && !stderrors.Is(err, refusalfault.ErrHandlerCheck) && !sdkOnlyRefusal(err)) {
		return err
	}
	return h.err
}

// offTheWire reports whether validation, err, refuses a decimal finer than its
// pair's tick or step: a value the request cannot carry.
func offTheWire(err error, validation *errors.ValidationError) bool {
	return stderrors.Is(err, refusalfault.ErrTooPrecise) ||
		validation.Code == orderv1.ErrorCode_ERROR_CODE_PRICE_TICK_SIZE.String() ||
		validation.Code == orderv1.ErrorCode_ERROR_CODE_QTY_STEP_SIZE.String()
}

// contractRefusal is err, the refusal of a value of field path of req that
// breaks the contract's rule, with code and the violation the API's request
// validation reports for it (localrefusal.Contract): its rule ID and message.
// The message is err's.
func contractRefusal(err error, code orderv1.ErrorCode, req proto.Message, path, rule string) error {
	return localrefusal.Contract(code, err.Error(), req, path, rule)
}

// answerAfterHeld is the refusal of a request whose checks ended with err
// after held, the refusal of a field rule of request validation that answers
// ERROR_CODE_VALIDATION_ERROR. Request validation lists every field the
// request breaks and answers the first precise code among them, so err
// answers instead only when it is another field's refusal by request
// validation: a precise code with the field's violation, not marked as the
// handler's. A mistake that can't be put on the wire, such as a label the
// contract has no value for or a price finer than a tick, is refused where
// the SDK meets it, after held; so is a mistake the handler finds.
func answerAfterHeld(held, err error) error {
	var validation *errors.ValidationError
	if err != nil && stderrors.As(err, &validation) && validation.Code != "" &&
		validation.Code != orderv1.ErrorCode_ERROR_CODE_VALIDATION_ERROR.String() &&
		len(validation.Violations) > 0 && !stderrors.Is(err, refusalfault.ErrHandlerCheck) &&
		!offTheWire(err, validation) {
		return err
	}
	return held
}

// sdkOnlyRefusal reports whether err is a refusal of the SDK's own, which
// names no code and no field.
func sdkOnlyRefusal(err error) bool {
	validation, ok := err.(*errors.ValidationError)
	return ok && validation.Code == "" && len(validation.Violations) == 0
}

// writeSubaccount reads the optional sub-account ID of an orders or
// triggers write as ParseOptionalSubaccountID does. One that is no public ID
// is refused at once, in err. One that decodes to 0 names no sub-account,
// which the API refuses in its handler, after the request's schema: its
// refusal is returned in zero, for subaccountInPlace to make in its place.
func writeSubaccount(subAccountID *string) (id *uint64, zero, err error) {
	id, err = ParseOptionalSubaccountID(subAccountID)
	if stderrors.Is(err, refusalfault.ErrZeroID) {
		return nil, err, nil
	}
	return id, nil, err
}

// subaccountInPlace is the refusal of a write whose other checks refused err
// (nil for none) and whose sub-account refusal is zero (nil for a valid
// sub-account). The API refuses the sub-account after the request's schema
// and before its handler's own checks: zero comes after a mistake of the
// schema and before one marked by handlerCheck.
func subaccountInPlace(err, zero error) error {
	if zero != nil && (err == nil || stderrors.Is(err, refusalfault.ErrHandlerCheck)) {
		return zero
	}
	return err
}

// itemRefusal is err, a refusal of the batch item at item ("items[1]") that
// names no field, with item before its message, so it still says which item
// it refuses. A refusal that names a field (under item), any other error, and
// any refusal when item is empty are returned as they are.
func itemRefusal(item string, err error) error {
	validation, ok := err.(*errors.ValidationError)
	if !ok || item == "" || len(validation.Violations) > 0 {
		return err
	}
	copied := *validation
	copied.Msg = item + ": " + validation.Msg
	return &copied
}

// itemPath names field of a batch item whose request path is item
// ("items[1]"), or of a request or item named alone when item is empty.
func itemPath(item, field string) string {
	switch {
	case item == "":
		return field
	case field == "":
		return item
	}
	return item + "." + field
}

// inBatchCreateItem names the field violations of a batch create item's
// refusal, which name the field as a single create does (under order), under
// the item's index in the whole request: order.peg is items[1].peg. Any other
// error is returned as it is.
func inBatchCreateItem(err error, index int) error {
	item := fmt.Sprintf("items[%d]", index)
	validation, ok := err.(*errors.ValidationError)
	if !ok || len(validation.Violations) == 0 {
		return itemRefusal(item, err)
	}
	named := *validation
	named.Violations = make([]errors.FieldViolation, len(validation.Violations))
	for i, violation := range validation.Violations {
		if violation.FieldPath == "order" {
			violation.FieldPath = item
		} else if field, under := strings.CutPrefix(violation.FieldPath, "order."); under {
			violation.FieldPath = item + "." + field
		}
		named.Violations[i] = violation
	}
	named.Metadata = errors.ViolationMetadata(named.Violations)
	return &named
}

// codedField gives an uncoded refusal the code and the field violation of
// fieldRefusal, keeping its message. Any other error is returned as it is.
func codedField(err error, code orderv1.ErrorCode, path, ruleID string) error {
	validation, ok := err.(*errors.ValidationError)
	if !ok || validation.Code != "" {
		return err
	}
	return fieldRefusal(code, validation.Msg, path, ruleID)
}

// atField gives err, a refusal that carries a code and names no field, the
// violation the API answers for it: the field at path with ruleID, keeping
// its code, message and whether the API's handler checks it. Any other
// error is returned as it is.
func atField(err error, path, ruleID string) error {
	var validation *errors.ValidationError
	if !stderrors.As(err, &validation) || validation.Code == "" || len(validation.Violations) > 0 {
		return err
	}
	named := localrefusal.Field(errorCodeName(validation.Code), validation.Msg, path, ruleID)
	if stderrors.Is(err, refusalfault.ErrHandlerCheck) {
		return handlerCheck(named)
	}
	return named
}

// errorCodeName is an error code by its name.
type errorCodeName string

func (c errorCodeName) String() string { return string(c) }

// codedTooPrecise gives the refusal of a decimal with more decimal places
// than its scale takes (refusalfault.ErrTooPrecise) the code code. Any other
// error is returned as it is.
func codedTooPrecise(err error, code orderv1.ErrorCode) error {
	if !stderrors.Is(err, refusalfault.ErrTooPrecise) {
		return err
	}
	return coded(err, code)
}

// codedNotPositive gives the refusal of a value that is not greater than 0
// (refusalfault.ErrNotPositive) the code and field violation of fieldRefusal,
// with the rule ID "positive". Any other error is returned as it is.
func codedNotPositive(err error, code orderv1.ErrorCode, path string) error {
	return notPositiveField(err, code, path, "positive")
}

// notPositiveField gives the refusal of a value that is not greater than 0
// (refusalfault.ErrNotPositive) code, naming path with the rule ID ruleID,
// such as the contract's int64.gt, which the API's request validation
// answers for a modify's or batch replace item's field with that field's
// code. Any other error is returned as it is.
func notPositiveField(err error, code orderv1.ErrorCode, path, ruleID string) error {
	if !stderrors.Is(err, refusalfault.ErrNotPositive) {
		return err
	}
	return codedField(err, code, path, ruleID)
}

// orderPriceTicks resolves an order or trigger price as ResolvePriceTicks
// does. A decimal finer than a price tick is refused with
// ERROR_CODE_PRICE_TICK_SIZE.
func orderPriceTicks(in models.PriceInput, fieldName, symbol string) (int64, error) {
	ticks, err := ResolvePriceTicks(in, fieldName, symbol)
	if err != nil {
		return 0, codedTooPrecise(err, orderv1.ErrorCode_ERROR_CODE_PRICE_TICK_SIZE)
	}
	return ticks, nil
}

// orderQtyScaled resolves an order or trigger quantity as ResolveQtyScaled
// does. A decimal finer than the pair's quantity scale is refused with
// ERROR_CODE_QTY_STEP_SIZE.
func orderQtyScaled(in models.QtyInput, scale int, fieldName, symbol string, symbolID *uint32) (int64, error) {
	qty, err := ResolveQtyScaled(in, scale, fieldName, symbol, symbolID)
	if err != nil {
		return 0, codedTooPrecise(err, orderv1.ErrorCode_ERROR_CODE_QTY_STEP_SIZE)
	}
	return qty, nil
}
