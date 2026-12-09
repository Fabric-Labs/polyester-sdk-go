package codecs

import (
	"strings"

	"github.com/Fabric-Labs/polyester-sdk-go/errors"
	orderv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/orders/v1"
	"github.com/Fabric-Labs/polyester-sdk-go/models"
)

// refusal is a request the SDK refuses before sending, with the contract's
// code for the mistake.
func refusal(code orderv1.ErrorCode, msg string) *errors.ValidationError {
	return &errors.ValidationError{Msg: msg, Code: code.String()}
}

// fieldRefusal is a refusal that also names the field to fix: its Connect
// path in the request and the rule it breaks.
func fieldRefusal(code orderv1.ErrorCode, msg, path, ruleID string) *errors.ValidationError {
	violations := []errors.FieldViolation{{FieldPath: path, RuleID: ruleID, Message: msg}}
	return &errors.ValidationError{
		Msg:        msg,
		Code:       code.String(),
		Metadata:   errors.ViolationMetadata(violations),
		Violations: violations,
	}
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

// tooPreciseInfix joins the field name and the scale in the refusal of a
// decimal with more decimal places than its scale takes.
const tooPreciseInfix = " supports at most "

// codedTooPrecise gives the uncoded refusal of a decimal with more decimal
// places than fieldName's scale takes the code code. Any other error is
// returned as it is.
func codedTooPrecise(err error, fieldName string, code orderv1.ErrorCode) error {
	validation, ok := err.(*errors.ValidationError)
	if !ok || validation.Code != "" || !strings.HasPrefix(validation.Msg, fieldName+tooPreciseInfix) {
		return err
	}
	return coded(err, code)
}

// codedNotPositive gives the uncoded "must be positive" refusal of fieldName
// the code and field violation of fieldRefusal. Any other error is returned
// as it is.
func codedNotPositive(err error, fieldName string, code orderv1.ErrorCode, path string) error {
	validation, ok := err.(*errors.ValidationError)
	if !ok || validation.Msg != fieldName+" must be positive" {
		return err
	}
	return codedField(err, code, path, "positive")
}

// orderPriceTicks resolves an order or trigger price as ResolvePriceTicks
// does. A decimal finer than a price tick is refused with
// ERROR_CODE_PRICE_TICK_SIZE.
func orderPriceTicks(in models.PriceInput, fieldName, symbol string) (int64, error) {
	ticks, err := ResolvePriceTicks(in, fieldName, symbol)
	if err != nil {
		return 0, codedTooPrecise(err, fieldName, orderv1.ErrorCode_ERROR_CODE_PRICE_TICK_SIZE)
	}
	return ticks, nil
}

// orderQtyScaled resolves an order or trigger quantity as ResolveQtyScaled
// does. A decimal finer than the pair's quantity scale is refused with
// ERROR_CODE_QTY_STEP_SIZE.
func orderQtyScaled(in models.QtyInput, scale int, fieldName, symbol string, symbolID *uint32) (int64, error) {
	qty, err := ResolveQtyScaled(in, scale, fieldName, symbol, symbolID)
	if err != nil {
		return 0, codedTooPrecise(err, fieldName, orderv1.ErrorCode_ERROR_CODE_QTY_STEP_SIZE)
	}
	return qty, nil
}
