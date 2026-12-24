package codecs

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"strings"

	"github.com/Fabric-Labs/polyester-sdk-go/errors"
	orderv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/orders/v1"
	"github.com/Fabric-Labs/polyester-sdk-go/internal/localrefusal"
	"google.golang.org/protobuf/proto"
)

const (
	clientIDMaxLen  = 36
	requestIDMaxLen = 64
)

func validateCorrelationID(value, field string, maxLen int) (string, error) {
	trimmed := strings.TrimSpace(value)
	if err := checkCorrelationID(trimmed, field, maxLen); err != nil {
		return "", err
	}
	return trimmed, nil
}

// checkCorrelationID checks value, exactly as given: 1 to maxLen characters
// of [A-Za-z0-9._:/-].
func checkCorrelationID(value, field string, maxLen int) error {
	if len(value) == 0 || len(value) > maxLen {
		return &errors.ValidationError{
			Msg: fmt.Sprintf("%s must be 1 to %d characters", field, maxLen),
		}
	}
	for _, char := range value {
		allowed := char >= 'a' && char <= 'z' ||
			char >= 'A' && char <= 'Z' ||
			char >= '0' && char <= '9' ||
			strings.ContainsRune("._:/-", char)
		if !allowed {
			return &errors.ValidationError{
				Msg: field + " contains invalid characters; allowed: A-Z a-z 0-9 . _ : / -",
			}
		}
	}
	return nil
}

// ExactRequestID checks a request ID the caller supplied, exactly as given:
// 1 to 64 characters of [A-Za-z0-9._:/-]. It is never trimmed: an empty or
// padded one is refused rather than replaced, so a retry sends the same key.
func ExactRequestID(value string) (string, error) {
	if strings.TrimSpace(value) != value {
		return "", &errors.ValidationError{Msg: "request_id must not have surrounding spaces"}
	}
	return validateCorrelationID(value, "request_id", requestIDMaxLen)
}

// exactOrGeneratedRequestID sends a request ID the caller supplied exactly as
// given (see ExactRequestID) and generates one with prefix when it is nil. A
// refusal carries the API's: ERROR_CODE_VALIDATION_ERROR naming request_id
// and the protovalidate rule it breaks.
func exactOrGeneratedRequestID(requestID *string, prefix string) (string, error) {
	if requestID == nil {
		return coalesceRequestID(nil, prefix)
	}
	id, err := ExactRequestID(*requestID)
	if err != nil {
		return "", localrefusal.RequestID(err, *requestID)
	}
	return id, nil
}

// writeRequestID is coalesceRequestID for a request whose request_id the API
// validates with its schema: a refusal carries ERROR_CODE_VALIDATION_ERROR
// naming request_id and the protovalidate rule the trimmed ID breaks.
func writeRequestID(requestID *string, prefix string) (string, error) {
	id, err := coalesceRequestID(requestID, prefix)
	if err != nil {
		return "", localrefusal.RequestID(err, strings.TrimSpace(*requestID))
	}
	return id, nil
}

// clientIDViolation names the field violation of a refused client order ID,
// which the SDK sends as given: its request path and the rule ID the API
// answers for id. A non-nil req is the request (or the batch item) whose
// contract rules at path name the violation, for a path whose rules differ
// between requests; ruleID is then the rule named when id keeps them.
type clientIDViolation func(id string) (req proto.Message, path, ruleID string)

// formatViolation is the violation CreateOrder answers for a client order ID
// at path: the rule ID "format", whatever is wrong with it. An empty path
// names no violation.
func formatViolation(path string) clientIDViolation {
	if path == "" {
		return nil
	}
	return func(string) (proto.Message, string, string) { return nil, path, "format" }
}

// schemaViolation is the violation protovalidate answers for a client order
// ID at path: string.min_len, string.max_len or string.pattern.
func schemaViolation(path string) clientIDViolation {
	return func(id string) (proto.Message, string, string) {
		return nil, path, localrefusal.StringRule(id, clientIDMaxLen)
	}
}

// schemaViolationIn is schemaViolation of the client order ID at path in req,
// whose rules there differ from other requests': the first of them id
// breaks.
func schemaViolationIn(req proto.Message, path string) clientIDViolation {
	return func(id string) (proto.Message, string, string) {
		return req, path, localrefusal.StringRule(id, clientIDMaxLen)
	}
}

// requiredClientOrderID checks a client order ID exactly as given, never
// trimmed: 1 to 36 characters of [A-Za-z0-9._:/-], so a padded one is
// refused. A blank one is refused as an empty one is. A refusal carries
// ERROR_CODE_INVALID_CLIENT_ORDER_ID and, unless violation is nil, the field
// violation it names.
func requiredClientOrderID(value, field string, violation clientIDViolation) (string, error) {
	checked := value
	if strings.TrimSpace(value) == "" {
		checked = ""
	}
	if err := checkCorrelationID(checked, field, clientIDMaxLen); err != nil {
		if violation != nil {
			req, path, rule := violation(checked)
			if req != nil {
				return "", localrefusal.ContractString(orderv1.ErrorCode_ERROR_CODE_INVALID_CLIENT_ORDER_ID, err.Error(), req, path, checked, rule)
			}
			return "", codedField(err, orderv1.ErrorCode_ERROR_CODE_INVALID_CLIENT_ORDER_ID, path, rule)
		}
		return "", coded(err, orderv1.ErrorCode_ERROR_CODE_INVALID_CLIENT_ORDER_ID)
	}
	return value, nil
}

// blankClientOrderID is the refusal of an optional client order ID that is
// not empty but only whitespace, when it is: sent as none, it would place
// the order without its caller's lookup key. Empty is Go's "not set".
func blankClientOrderID(value, field string) error {
	if value == "" || strings.TrimSpace(value) != "" {
		return nil
	}
	return &errors.ValidationError{Msg: field + " must not be blank; leave it empty or nil for no client order ID"}
}

// ReservedClientOrderIDPrefix starts the client order ID of every order a
// trigger places, a name the API assigns. The API refuses a new order that
// names a client order ID with this prefix, with
// ERROR_CODE_INVALID_CLIENT_ORDER_ID. An order a trigger placed may keep its
// own name when modified or replaced.
const ReservedClientOrderIDPrefix = "trg:"

// LiquidationClientOrderIDPrefix starts the client order ID of every order the
// exchange places to liquidate an account. The API refuses a new order that
// names a client order ID with this prefix, with
// ERROR_CODE_INVALID_CLIENT_ORDER_ID, and every modify or replacement of an
// order that has one.
const LiquidationClientOrderIDPrefix = "liq:"

// ValidateClientOrderID validates the required client order ID of a new
// order, exactly as given: 1 to 36 characters of [A-Za-z0-9._:/-], not starting with
// ReservedClientOrderIDPrefix or LiquidationClientOrderIDPrefix. A refusal carries
// ERROR_CODE_INVALID_CLIENT_ORDER_ID. An existing order, a trigger's child
// included, is still addressed by its client order ID with
// models.OrderKeyByClientID.
func ValidateClientOrderID(value string) (string, error) {
	return newClientOrderID(value, "client_order_id", "")
}

// newClientOrderID checks the client order ID of a new order: a correlation
// ID outside the reserved prefixes. A refusal carries
// ERROR_CODE_INVALID_CLIENT_ORDER_ID; when path is not empty, it also names
// the field path as CreateOrder does, with the rule ID "format" for its length
// or characters and then "reserved_prefix" for a reserved prefix.
func newClientOrderID(value, field, path string) (string, error) {
	validated, err := requiredClientOrderID(value, field, formatViolation(path))
	if err != nil {
		return "", err
	}
	for _, reserved := range []struct{ prefix, orders string }{
		{ReservedClientOrderIDPrefix, "a trigger places"},
		{LiquidationClientOrderIDPrefix, "the exchange places to liquidate an account"},
	} {
		if !strings.HasPrefix(validated, reserved.prefix) {
			continue
		}
		msg := field + " must not start with \"" + reserved.prefix + "\": the API reserves it for the orders " + reserved.orders
		if path == "" {
			return "", refusal(orderv1.ErrorCode_ERROR_CODE_INVALID_CLIENT_ORDER_ID, msg)
		}
		return "", fieldRefusal(orderv1.ErrorCode_ERROR_CODE_INVALID_CLIENT_ORDER_ID, msg, path, "reserved_prefix")
	}
	return validated, nil
}

// optionalClientOrderID checks an optional client order ID as
// requiredClientOrderID does: nil or empty sends none, and a whitespace-only
// one is refused (blankClientOrderID). A modify's or
// replacement's new client order ID goes through it without the
// reserved-prefix check: an order a trigger placed may keep its own "trg:"
// name, which only the API can tell. A refusal names path with the
// protovalidate rule the API answers.
func optionalClientOrderID(value *string, field, path string) (*string, error) {
	if value == nil || *value == "" {
		return nil, nil
	}
	if err := blankClientOrderID(*value, field); err != nil {
		return nil, err
	}
	validated, err := requiredClientOrderID(*value, field, schemaViolation(path))
	if err != nil {
		return nil, err
	}
	return &validated, nil
}

// optionalNewClientOrderID is newClientOrderID for the optional client order
// ID of a new order: nil or empty sends none, and a whitespace-only one is
// refused (blankClientOrderID).
func optionalNewClientOrderID(value *string, field, path string) (*string, error) {
	if value == nil || *value == "" {
		return nil, nil
	}
	if err := blankClientOrderID(*value, field); err != nil {
		return nil, err
	}
	checked, err := newClientOrderID(*value, field, path)
	if err != nil {
		return nil, err
	}
	return &checked, nil
}

func coalesceRequestID(requestID *string, prefix string) (string, error) {
	if requestID != nil && strings.TrimSpace(*requestID) != "" {
		return validateCorrelationID(*requestID, "request_id", requestIDMaxLen)
	}
	var b [6]byte
	_, _ = rand.Read(b[:])
	return fmt.Sprintf("%s-%s", prefix, hex.EncodeToString(b[:])), nil
}
