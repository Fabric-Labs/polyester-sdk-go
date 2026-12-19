// Package localrefusal builds the refusals the SDK makes before sending a
// request: an *errors.ValidationError carrying the code the API answers for
// the mistake and, where the API names the field, that one field violation.
//
// The violation is the API's own, so a local refusal compares equal to the
// one the API would send: for a rule of the contract, its rule ID and the
// message the API's request validation reports for it (protovalidate's native
// message, or the contract's CEL message; see protorule). The refusal's own
// message stays the SDK's sentence.
package localrefusal

import (
	stderrors "errors"
	"fmt"
	"strings"
	"unicode/utf8"

	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"

	"github.com/Fabric-Labs/polyester-sdk-go/errors"
	orderv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/orders/v1"
	"github.com/Fabric-Labs/polyester-sdk-go/internal/protorule"
	"github.com/Fabric-Labs/polyester-sdk-go/internal/refusalfault"

	// The requests Field reads the contract's rules from are registered
	// whatever else the program imports.
	_ "github.com/Fabric-Labs/polyester-sdk-go/gen/chain/withdraw/v1"
	_ "github.com/Fabric-Labs/polyester-sdk-go/gen/transfer/v1"
	_ "github.com/Fabric-Labs/polyester-sdk-go/gen/triggers/v1"
)

// Field is a refusal with code that names the field to fix: its ConnectRPC
// path in the request (empty for a rule on the whole request) and the rule it
// breaks.
// code is any service's ErrorCode, written as its name.
//
// When ruleID is a rule of the contract at path in the requests of code's
// service (the orders and triggers requests for an orders code), the
// violation names the rule ID and message the API's request validation
// reports for it, as every such request does; a message-level CEL rule the
// API reports at a field counts too. Otherwise, such as for a rule the API's
// handler checks, the violation's message is msg.
func Field(code fmt.Stringer, msg, path, ruleID string) *errors.ValidationError {
	violation := errors.FieldViolation{FieldPath: path, RuleID: ruleID, Message: msg}
	packages := servicePackages(code)
	id, text, ok := protorule.Lookup(packages, path, ruleID)
	if !ok && path != "" && strings.Contains(ruleID, ".") {
		id, text, ok = protorule.Lookup(packages, "", ruleID)
	}
	if ok {
		violation.RuleID, violation.Message = id, text
	}
	return withViolation(code, msg, violation)
}

// Own is Field for a rule the API's handler answers with its own message,
// though a rule of the contract has the same path and ID: the violation's
// message is msg.
func Own(code fmt.Stringer, msg, path, ruleID string) *errors.ValidationError {
	return withViolation(code, msg, errors.FieldViolation{FieldPath: path, RuleID: ruleID, Message: msg})
}

// Contract is Field of a request req whose field at path breaks the
// contract's rule rule, for a path whose violation differs between the
// requests of code's service: the violation is req's (protorule.Violation).
// A rule req does not have keeps msg.
func Contract(code fmt.Stringer, msg string, req proto.Message, path, rule string) *errors.ValidationError {
	violation := errors.FieldViolation{FieldPath: path, RuleID: rule, Message: msg}
	if id, text, ok := protorule.Violation(req, path, rule); ok {
		violation.RuleID, violation.Message = id, text
	}
	return withViolation(code, msg, violation)
}

// Rule is one rule of the contract a request breaks: the field's path in the
// request, the rule's ID, and the SDK's sentence for it.
type Rule struct {
	Msg, Path, ID string
}

// ContractAll is Contract of every rule in rules that req breaks, in the
// order the API's request validation reports them: one refusal with code
// that lists each rule's violation (protorule.Violation's, or the rule's own
// Msg for a rule req does not have). Its message is the first rule's Msg.
// rules is not empty.
func ContractAll(code fmt.Stringer, req proto.Message, rules []Rule) *errors.ValidationError {
	violations := make([]errors.FieldViolation, 0, len(rules))
	for _, rule := range rules {
		violation := errors.FieldViolation{FieldPath: rule.Path, RuleID: rule.ID, Message: rule.Msg}
		if id, text, ok := protorule.Violation(req, rule.Path, rule.ID); ok {
			violation.RuleID, violation.Message = id, text
		}
		violations = append(violations, violation)
	}
	return &errors.ValidationError{
		Msg:        rules[0].Msg,
		Code:       code.String(),
		Metadata:   errors.ViolationMetadata(violations),
		Violations: violations,
	}
}

// ContractString is Contract of the first string rule value breaks at path in
// req (protorule.StringViolation), or of fallbackRule when it keeps them all.
func ContractString(code fmt.Stringer, msg string, req proto.Message, path, value, fallbackRule string) *errors.ValidationError {
	if id, text, ok := protorule.StringViolation(req, path, value); ok {
		return withViolation(code, msg, errors.FieldViolation{FieldPath: path, RuleID: id, Message: text})
	}
	return Own(code, msg, path, fallbackRule)
}

func withViolation(code fmt.Stringer, msg string, violation errors.FieldViolation) *errors.ValidationError {
	violations := []errors.FieldViolation{violation}
	return &errors.ValidationError{
		Msg:        msg,
		Code:       code.String(),
		Metadata:   errors.ViolationMetadata(violations),
		Violations: violations,
	}
}

// servicePackages are the proto packages whose requests code's service
// answers: the orders and triggers packages for an orders code, the code's
// own package otherwise.
func servicePackages(code fmt.Stringer) []string {
	enum, ok := code.(protoreflect.Enum)
	if !ok {
		return nil
	}
	pkg := string(enum.Descriptor().ParentFile().Package())
	if pkg == "orders.v1" {
		return []string{"orders.v1", "triggers.v1"}
	}
	return []string{pkg}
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

// OwnSchema is Schema for a rule the API's handler answers with its own
// message (see Own).
func OwnSchema(err error, path, ruleID string) error {
	validation, ok := err.(*errors.ValidationError)
	if !ok || validation.Code != "" {
		return err
	}
	return Own(orderv1.ErrorCode_ERROR_CODE_VALIDATION_ERROR, validation.Msg, path, ruleID)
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
// request_id and the first of its contract rules value breaks, as every
// orders and triggers request with a request_id names it. Any other error is
// returned as it is.
func RequestID(err error, value string) error {
	validation, ok := err.(*errors.ValidationError)
	if !ok || validation.Code != "" {
		return err
	}
	if id, text, found := protorule.LookupString([]string{"orders.v1", "triggers.v1"}, "request_id", value); found {
		return withViolation(orderv1.ErrorCode_ERROR_CODE_VALIDATION_ERROR, validation.Msg,
			errors.FieldViolation{FieldPath: "request_id", RuleID: id, Message: text})
	}
	return Schema(err, "request_id", RequestIDRule(value))
}

// NULText is the API's message, after the field path, for a request string
// that holds NUL (U+0000).
const NULText = "must not contain NUL (U+0000)"

// NUL is the refusal of value, the request string at path, when it holds NUL
// (U+0000); nil otherwise. The API refuses NUL in every string a request
// carries, after the field's own rules and before its handler, with code and
// the message "<path>: must not contain NUL (U+0000)". Such a string could
// never be stored, so the request could never succeed. The refusal carries
// code and no field violation, so it ranks with the request's schema: list it
// after the field's own refusals.
func NUL(code fmt.Stringer, path, value string) error {
	if !strings.ContainsRune(value, 0) {
		return nil
	}
	return &errors.ValidationError{Msg: path + ": " + NULText, Code: code.String()}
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
