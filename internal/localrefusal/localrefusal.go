// Package localrefusal builds the refusals the SDK makes before sending a
// request: an *errors.ValidationError carrying the code the API answers for
// the mistake and, where the API names the field, that one field violation.
package localrefusal

import (
	stderrors "errors"
	"fmt"
	"unicode/utf8"

	"github.com/Fabric-Labs/polyester-sdk-go/errors"
	orderv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/orders/v1"
	"github.com/Fabric-Labs/polyester-sdk-go/internal/refusalfault"
)

// Field is a refusal with code that names the field to fix: its ConnectRPC
// path in the request (empty for a rule on the whole request) and the rule it
// breaks.
// code is any service's ErrorCode, written as its name.
func Field(code fmt.Stringer, msg, path, ruleID string) *errors.ValidationError {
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

// Coded gives err, a refusal that carries no code yet, the code code with no
// field violation, keeping its message and the mistake it names. Any other
// error is returned as it is.
func Coded(err error, code fmt.Stringer) error {
	validation, ok := err.(*errors.ValidationError)
	if !ok || validation.Code != "" {
		return err
	}
	copied := *validation
	copied.Code = code.String()
	return &copied
}

// Uncoded is err, a refusal made before sending, without its code and field
// violations: the refusal of a mistake the API never sees. Any other error is
// returned as it is.
func Uncoded(err error) error {
	validation, ok := err.(*errors.ValidationError)
	if !ok || validation.Code == "" {
		return err
	}
	return &errors.ValidationError{Msg: validation.Msg}
}

// Handler marks err, the refusal of a mistake the request's schema allows,
// as one the API refuses in its handler (refusalfault.ErrHandlerCheck).
func Handler(err error) error {
	if err == nil {
		return nil
	}
	return refusalfault.Mark(err, refusalfault.ErrHandlerCheck)
}

// A refusal made before sending is ranked by where the API would meet its
// mistake. A mistake that can't be put on the wire is refused at once: its
// refusal carries no code and no handler mark, or is no
// *errors.ValidationError at all. A mistake of the request's schema comes
// next: its refusal carries a code and no handler mark. A mistake of the
// handler comes last: its refusal is marked by Handler.
func unsendable(err error) bool {
	if err == nil || stderrors.Is(err, refusalfault.ErrHandlerCheck) {
		return false
	}
	validation, ok := err.(*errors.ValidationError)
	return !ok || validation.Code == ""
}

func schemaStage(err error) bool {
	return err != nil && !unsendable(err) && !stderrors.Is(err, refusalfault.ErrHandlerCheck)
}

// FirstUnsendable is the first of refusals whose mistake can't be put on the
// wire, nil for none. Nil refusals are skipped.
func FirstUnsendable(refusals ...error) error {
	return firstOf(unsendable, refusals)
}

// FirstSchema is the first of refusals the request's schema makes, nil for
// none. List them in the order the API's schema checks their fields.
func FirstSchema(refusals ...error) error {
	return firstOf(schemaStage, refusals)
}

// FirstHandler is the first of refusals marked by Handler, nil for none. List
// them in the order the API's handler checks them.
func FirstHandler(refusals ...error) error {
	return firstOf(func(err error) bool { return stderrors.Is(err, refusalfault.ErrHandlerCheck) }, refusals)
}

// First is the first non-nil of refusals, nil for none. Give it a stage's
// refusal from each of FirstUnsendable, FirstSchema and FirstHandler, in
// that order, to refuse the mistake the API meets first.
func First(refusals ...error) error {
	return firstOf(func(error) bool { return true }, refusals)
}

func firstOf(in func(error) bool, refusals []error) error {
	for _, err := range refusals {
		if err != nil && in(err) {
			return err
		}
	}
	return nil
}
