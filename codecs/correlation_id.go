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
	if len(trimmed) == 0 || len(trimmed) > maxLen {
		return "", &errors.ValidationError{
			Msg: fmt.Sprintf("%s must be 1 to %d characters", field, maxLen),
		}
	}
	for _, char := range trimmed {
		allowed := char >= 'a' && char <= 'z' ||
			char >= 'A' && char <= 'Z' ||
			char >= '0' && char <= '9' ||
			strings.ContainsRune("._:/-", char)
		if !allowed {
			return "", &errors.ValidationError{
				Msg: field + " contains invalid characters; allowed: A-Z a-z 0-9 . _ : / -",
			}
		}
	}
	return trimmed, nil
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
// which the SDK sends trimmed: its request path and the rule ID the API
// answers for trimmed. A non-nil req is the request (or the batch item) whose
// contract rules at path name the violation, for a path whose rules differ
// between requests; ruleID is then the rule named when trimmed keeps them.
type clientIDViolation func(trimmed string) (req proto.Message, path, ruleID string)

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
	return func(trimmed string) (proto.Message, string, string) {
		return nil, path, localrefusal.StringRule(trimmed, clientIDMaxLen)
	}
}

// schemaViolationIn is schemaViolation of the client order ID at path in req,
// whose rules there differ from other requests': the first of them trimmed
// breaks.
func schemaViolationIn(req proto.Message, path string) clientIDViolation {
	return func(trimmed string) (proto.Message, string, string) {
		return req, path, localrefusal.StringRule(trimmed, clientIDMaxLen)
	}
}

// requiredClientOrderID checks a client order ID: 1 to 36 characters of
// [A-Za-z0-9._:/-] once trimmed. A refusal carries
// ERROR_CODE_INVALID_CLIENT_ORDER_ID and, unless violation is nil, the field
// violation it names.
func requiredClientOrderID(value, field string, violation clientIDViolation) (string, error) {
	validated, err := validateCorrelationID(value, field, clientIDMaxLen)
	if err != nil {
		if violation != nil {
			trimmed := strings.TrimSpace(value)
			req, path, rule := violation(trimmed)
			if req != nil {
				return "", localrefusal.ContractString(orderv1.ErrorCode_ERROR_CODE_INVALID_CLIENT_ORDER_ID, err.Error(), req, path, trimmed, rule)
			}
			return "", codedField(err, orderv1.ErrorCode_ERROR_CODE_INVALID_CLIENT_ORDER_ID, path, rule)
		}
		return "", coded(err, orderv1.ErrorCode_ERROR_CODE_INVALID_CLIENT_ORDER_ID)
	}
	return validated, nil
}

// ReservedClientOrderIDPrefix starts the client order ID of every order a
// trigger places, a name the API assigns. The API refuses a new order that
// names a client order ID with this prefix, with
// ERROR_CODE_INVALID_CLIENT_ORDER_ID. An order a trigger placed may keep its
// own name when modified or replaced.
const ReservedClientOrderIDPrefix = "trg:"

// ValidateClientOrderID validates and normalizes the required client order ID
// of a new order: 1 to 36 characters of [A-Za-z0-9._:/-], not starting with
// ReservedClientOrderIDPrefix. A refusal carries
// ERROR_CODE_INVALID_CLIENT_ORDER_ID. An existing order, a trigger's child
// included, is still addressed by its client order ID with
// models.OrderKeyByClientID.
func ValidateClientOrderID(value string) (string, error) {
	return newClientOrderID(value, "client_order_id", "")
}

// newClientOrderID checks the client order ID of a new order: a correlation
// ID outside the reserved trigger prefix. A refusal carries
// ERROR_CODE_INVALID_CLIENT_ORDER_ID; when path is not empty, one of its
// length or characters also names the field path with the rule ID "format",
// as CreateOrder does. The reserved prefix, which the API's order check
// accepts and its account cell refuses after it, is marked by handlerCheck.
func newClientOrderID(value, field, path string) (string, error) {
	validated, err := requiredClientOrderID(value, field, formatViolation(path))
	if err != nil {
		return "", err
	}
	if strings.HasPrefix(validated, ReservedClientOrderIDPrefix) {
		return "", handlerCheck(&errors.ValidationError{
			Msg:  field + " must not start with \"" + ReservedClientOrderIDPrefix + "\": the API reserves it for the orders a trigger places",
			Code: orderv1.ErrorCode_ERROR_CODE_INVALID_CLIENT_ORDER_ID.String(),
		})
	}
	return validated, nil
}

// optionalClientOrderID checks an optional client order ID as
// requiredClientOrderID does: nil or blank sends none. A modify's or
// replacement's new client order ID goes through it without the
// reserved-prefix check: an order a trigger placed may keep its own "trg:"
// name, which only the API can tell. A refusal names path with the
// protovalidate rule the API answers.
func optionalClientOrderID(value *string, field, path string) (*string, error) {
	if value == nil || strings.TrimSpace(*value) == "" {
		return nil, nil
	}
	validated, err := requiredClientOrderID(*value, field, schemaViolation(path))
	if err != nil {
		return nil, err
	}
	return &validated, nil
}

// optionalNewClientOrderID is newClientOrderID for the optional client order
// ID of a new order: nil or blank sends none.
func optionalNewClientOrderID(value *string, field, path string) (*string, error) {
	if value == nil || strings.TrimSpace(*value) == "" {
		return nil, nil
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
