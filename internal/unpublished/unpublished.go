// Package unpublished holds the enum values the contract defines that this
// SDK's generated protos do not name yet, because they are generated from the
// published protos at release. The SDK reads them by these tables until the
// next generation names them; then the tables, and this package, go.
package unpublished

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"strconv"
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
// tables, as the string value of a field that carries its enum, replaced by
// the number; every other byte is the body's own. It returns nil when the
// body names none of them, or when walking it fails, so the body is parsed as
// sent and the parse's own errors (trailing data, a repeated field, bad
// syntax) surface exactly as they would without this table.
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
	spans, err := enumNameSpans(body)
	if err != nil || len(spans) == 0 {
		return nil
	}
	out := make([]byte, 0, len(body))
	last := 0
	for _, span := range spans {
		out = append(out, body[last:span.start]...)
		out = strconv.AppendInt(out, int64(span.number), 10)
		last = span.end
	}
	return append(out, body[last:]...)
}

// span is the bytes of one string token, quotes included, and the number
// that replaces it.
type span struct {
	start, end int
	number     int32
}

// frame is one open object or array of the walk.
type frame struct {
	object  bool
	wantKey bool
	key     string
}

// enumNameSpans walks body's tokens and returns, in order, the spans of the
// string values that name a table's value in a field that carries its enum.
func enumNameSpans(body []byte) ([]span, error) {
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.UseNumber()
	var stack []*frame
	var spans []span
	for {
		token, err := decoder.Token()
		if err == io.EOF {
			if len(stack) != 0 {
				return nil, io.ErrUnexpectedEOF
			}
			return spans, nil
		}
		if err != nil {
			return nil, err
		}
		var top *frame
		if len(stack) > 0 {
			top = stack[len(stack)-1]
		}
		if delim, ok := token.(json.Delim); ok {
			switch delim {
			case '{', '[':
				if top != nil && top.object {
					top.wantKey = true
				}
				stack = append(stack, &frame{object: delim == '{', wantKey: delim == '{'})
			default:
				stack = stack[:len(stack)-1]
			}
			continue
		}
		if top != nil && top.object && top.wantKey {
			key, _ := token.(string)
			top.key, top.wantKey = key, false
			continue
		}
		if value, ok := token.(string); ok && top != nil && top.object {
			if number, ok := enumNumber(top.key, value); ok {
				end := int(decoder.InputOffset())
				// The names hold no quote, so the token's opening quote is
				// the last one before its closing quote.
				start := bytes.LastIndexByte(body[:end-1], '"')
				if start < 0 || body[end-1] != '"' {
					return nil, errors.New("unexpected string token")
				}
				spans = append(spans, span{start: start, end: end, number: number})
			}
		}
		if top != nil && top.object {
			top.wantKey = true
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
