// Package unpublished holds the enum values the contract defines that this
// SDK's generated protos do not name yet, because they are generated from the
// published protos at release. The SDK reads them by these tables until the
// next generation names them; then the tables, and this package, go.
package unpublished

import (
	"bytes"
	"encoding/json"
)

// OrderCodes are orders.v1 ErrorCode values, by number, as their full names.
var OrderCodes = map[int32]string{338: "ERROR_CODE_CELL_BOOK_FULL"}

// TriggerFailureReasons are triggers.v1 TriggerFailureReason values, by
// number, as their full names.
var TriggerFailureReasons = map[int32]string{322: "TRIGGER_FAILURE_REASON_CELL_BOOK_FULL"}

// jsonFields are the ProtoJSON fields that carry each table's enum: the
// generated JSON parse does not know these names and drops them, so they are
// handed to it as numbers, which ProtoJSON reads for any enum value.
var jsonFields = []struct {
	keys  []string
	table map[int32]string
}{
	{[]string{"rejectReason", "reject_reason"}, OrderCodes},
	{[]string{"failureReason", "failure_reason", "fireRefusalReason", "fire_refusal_reason"}, TriggerFailureReasons},
}

// JSONWithEnumNumbers returns a ProtoJSON body with every name of these
// tables, in a field that carries its enum, as the number; nil when the body
// names none of them, or is no JSON, so it is read as sent.
func JSONWithEnumNumbers(body []byte) []byte {
	named := false
	for _, field := range jsonFields {
		for _, name := range field.table {
			named = named || bytes.Contains(body, []byte(name))
		}
	}
	if !named {
		return nil
	}
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.UseNumber()
	var value any
	if decoder.Decode(&value) != nil {
		return nil
	}
	replace(value)
	var out bytes.Buffer
	encoder := json.NewEncoder(&out)
	encoder.SetEscapeHTML(false)
	if encoder.Encode(value) != nil {
		return nil
	}
	return bytes.TrimSpace(out.Bytes())
}

func replace(value any) {
	switch v := value.(type) {
	case map[string]any:
		for key, field := range v {
			if name, ok := field.(string); ok {
				if number, ok := enumNumber(key, name); ok {
					v[key] = number
				}
				continue
			}
			replace(field)
		}
	case []any:
		for _, item := range v {
			replace(item)
		}
	}
}

func enumNumber(key, name string) (int32, bool) {
	for _, field := range jsonFields {
		for _, k := range field.keys {
			if k != key {
				continue
			}
			for number, known := range field.table {
				if known == name {
					return number, true
				}
			}
		}
	}
	return 0, false
}
