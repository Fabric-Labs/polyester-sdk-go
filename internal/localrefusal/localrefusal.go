// Package localrefusal builds the refusals the SDK makes before sending an
// orders or triggers request: an *errors.ValidationError carrying the code the
// API answers for the mistake and, where the API names the field, that one
// field violation.
package localrefusal

import (
	"unicode/utf8"

	"github.com/Fabric-Labs/polyester-sdk-go/errors"
	orderv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/orders/v1"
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

// IsZeroID reports whether err is the refusal of a public ID labelled label
// that decodes to 0 (codecs.IDToInt).
func IsZeroID(err error, label string) bool {
	validation, ok := err.(*errors.ValidationError)
	return ok && validation.Code == "" && validation.Msg == label+" must be a non-zero public ID"
}

// ZeroID gives the refusal of a public ID that decodes to 0 the API's schema
// refusal of that ID, as Schema does. Any other error is returned as it is.
func ZeroID(err error, label, path, ruleID string) error {
	if !IsZeroID(err, label) {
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
