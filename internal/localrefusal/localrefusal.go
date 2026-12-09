// Package localrefusal builds the refusals the SDK makes before sending an
// orders or triggers request: an *errors.ValidationError carrying the code the
// API answers for the mistake and, where the API names the field, that one
// field violation.
package localrefusal

import (
	stderrors "errors"
	"unicode/utf8"

	"github.com/Fabric-Labs/polyester-sdk-go/errors"
	orderv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/orders/v1"
	"github.com/Fabric-Labs/polyester-sdk-go/internal/refusalfault"
)

// Field is a refusal with code that names the field to fix: its ConnectRPC
// path in the request (empty for a rule on the whole request) and the rule it
// breaks.
func Field(code orderv1.ErrorCode, msg, path, ruleID string) *errors.ValidationError {
	violations := []errors.FieldViolation{{FieldPath: path, RuleID: ruleID, Message: msg}}
	return &errors.ValidationError{
		Msg:        msg,
		Code:       code.String(),
		Metadata:   errors.ViolationMetadata(violations),
		Violations: violations,
	}
}

// Schema gives err, a refusal that carries no code yet, the code the API
// answers for a request its schema refuses, ERROR_CODE_VALIDATION_ERROR,
// with the field path and rule ID of the violation the API lists first. The
// message is kept. Any other error is returned as it is.
func Schema(err error, path, ruleID string) error {
	validation, ok := err.(*errors.ValidationError)
	if !ok || validation.Code != "" {
		return err
	}
	return Field(orderv1.ErrorCode_ERROR_CODE_VALIDATION_ERROR, validation.Msg, path, ruleID)
}

// ZeroID gives the refusal of a public ID that decodes to 0
// (refusalfault.ErrZeroID) the API's schema refusal of that ID, as Schema does.
// Any other error is returned as it is.
func ZeroID(err error, path, ruleID string) error {
	if !stderrors.Is(err, refusalfault.ErrZeroID) {
		return err
	}
	return Schema(err, path, ruleID)
}

// RequestIDMaxLen is the contract's longest request_id.
const RequestIDMaxLen = 64

// StringRule is the protovalidate rule ID the API answers first for a refused
// identifier sent as value, whose rules are a minimum length of 1, a maximum
// of maxLen characters and the pattern [A-Za-z0-9._:/-]: string.min_len for
// an empty one, string.max_len for one longer than maxLen characters, and
// string.pattern for any other (a character outside the set, a space
// included).
func StringRule(value string, maxLen int) string {
	switch {
	case value == "":
		return "string.min_len"
	case utf8.RuneCountInString(value) > maxLen:
		return "string.max_len"
	default:
		return "string.pattern"
	}
}

// RequestIDRule is StringRule of a request_id.
func RequestIDRule(value string) string {
	return StringRule(value, RequestIDMaxLen)
}

// RequestID gives the refusal of value, a request_id the API validates with
// its schema, the API's refusal of it: ERROR_CODE_VALIDATION_ERROR naming
// request_id and RequestIDRule(value). Any other error is returned as it is.
func RequestID(err error, value string) error {
	return Schema(err, "request_id", RequestIDRule(value))
}

// Order picks the one refusal a request with several mistakes gets, as the
// API answers it. A refusal with a specific contract code wins over any
// ERROR_CODE_VALIDATION_ERROR refusal, and among those the first the API
// lists wins: its message rules (CEL), then its oneof rules, then its fields
// in declaration order. Run the checks with the schema refusals in that
// order, pass a refusal the request can go on from to Check, and one it
// can't go on from to Fail.
type Order struct {
	schema error
}

// Check keeps err if it is a schema refusal (ERROR_CODE_VALIDATION_ERROR) and
// none is kept yet, and returns nil: the checks go on, as a later mistake may
// carry a specific code. Any other err is what Fail returns for it; nil
// returns nil.
func (o *Order) Check(err error) error {
	if err == nil || o.keep(err) {
		return nil
	}
	return o.Fail(err)
}

// Refuse keeps the schema refusal msg, naming path and ruleID, as Check
// does: the checks go on.
func (o *Order) Refuse(msg, path, ruleID string) {
	o.keep(Schema(&errors.ValidationError{Msg: msg}, path, ruleID))
}

// Fail ends the checks at err, a refusal the request can't go on from. It
// returns err when it carries a specific code, and otherwise the schema
// refusal kept: err itself when it is the first, or one found earlier. A
// refusal with no code is returned only when no schema refusal was found.
func (o *Order) Fail(err error) error {
	o.keep(err)
	var validation *errors.ValidationError
	if stderrors.As(err, &validation) && validation.Code != "" && validation.Code != validationErrorCode {
		return err
	}
	if o.schema != nil {
		return o.schema
	}
	return err
}

// Err is the schema refusal kept, or nil when the checks found none.
func (o *Order) Err() error {
	return o.schema
}

var validationErrorCode = orderv1.ErrorCode_ERROR_CODE_VALIDATION_ERROR.String()

// keep keeps err as the schema refusal when it is one and none is kept yet.
// It reports whether err is a schema refusal.
func (o *Order) keep(err error) bool {
	var validation *errors.ValidationError
	if !stderrors.As(err, &validation) || validation.Code != validationErrorCode {
		return false
	}
	if o.schema == nil {
		o.schema = err
	}
	return true
}
