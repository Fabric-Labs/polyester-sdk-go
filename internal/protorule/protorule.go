// Package protorule gives the violation the API's request validation reports
// for a field that breaks one of its contract rules: the rule ID and message
// of buf.build/go/protovalidate v1.3.0's native rules, or the message of a
// custom CEL rule as the contract states it. A refusal the SDK makes before
// sending names the same violation, so it compares equal to the API's.
package protorule

import (
	"fmt"
	"math"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"buf.build/gen/go/bufbuild/protovalidate/protocolbuffers/go/buf/validate"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/reflect/protoregistry"
)

// Violation is the rule ID and message of the violation the API's request
// validation reports when the field at path in msg breaks rule. path is the
// violation's field path ("legs[0].asset_id", "trigger.symbol_id"); a
// trailing index names an item of a repeated field, an empty path the
// message itself. rule names the broken rule as protovalidate does:
//
//   - a string or bytes rule ("string.max_len", "bytes.min_len", ...);
//   - a numeric bound ("uint32.gt"), named exactly as the field carries it
//     ("uint32.gte" names none on a field with gt): the rule ID returned is
//     the one protovalidate composes from all the field's bounds, such as
//     "uint32.gt_lte" for a field that also has an upper bound. A
//     timestamp's or duration's bound, a message, names none;
//   - a timestamp's "timestamp.gt_now" or "timestamp.lt_now", a rule of its
//     own ("must be greater than now", "must be less than now");
//   - "repeated.min_items", "repeated.max_items" or "repeated.unique";
//   - "required", on a field or on a oneof named by path;
//   - "enum.defined_only";
//   - "message.oneof", on the message's oneof rule (an empty path);
//   - the ID of a custom CEL rule on the field or on the message.
//
// ok is false when the field at path has no such rule, and when path is
// malformed: a segment other than "name" or "name[digits]".
func Violation(msg proto.Message, path, rule string) (ruleID, message string, ok bool) {
	desc := msg.ProtoReflect().Descriptor()
	if path == "" {
		return messageViolation(desc, rule)
	}
	segments := strings.Split(path, ".")
	for i, segment := range segments {
		name, indexed, valid := parseSegment(segment)
		if !valid {
			return "", "", false
		}
		field := desc.Fields().ByName(protoreflect.Name(name))
		last := i == len(segments)-1
		if field == nil {
			oneof := desc.Oneofs().ByName(protoreflect.Name(name))
			if !last || indexed || oneof == nil {
				return "", "", false
			}
			return oneofViolation(oneof, rule)
		}
		if last {
			rules := fieldRules(field)
			if indexed {
				if !field.IsList() {
					return "", "", false
				}
				rules = rules.GetRepeated().GetItems()
			}
			if ruleID, message, ok := fieldViolation(rules, rule); ok {
				return ruleID, message, true
			}
			// A rule on the message the path names: an item's or a
			// message field's own CEL or oneof rule.
			if field.Message() != nil && (indexed || !field.IsList()) {
				return messageViolation(field.Message(), rule)
			}
			return "", "", false
		}
		if field.Message() == nil || (indexed && !field.IsList()) {
			return "", "", false
		}
		desc = field.Message()
	}
	return "", "", false
}

// parseSegment reads a path segment: a field's name, or an item of it,
// "name[i]" with i a non-empty run of digits. Anything else, such as
// "items[0]]", "items[x]", "items[]" or "x]", is not a segment.
func parseSegment(segment string) (name string, indexed, valid bool) {
	open := strings.IndexByte(segment, '[')
	if open < 0 {
		return segment, false, segment != "" && !strings.ContainsRune(segment, ']')
	}
	name, index := segment[:open], segment[open+1:]
	index, closed := strings.CutSuffix(index, "]")
	if name == "" || !closed || index == "" || strings.Trim(index, "0123456789") != "" {
		return "", false, false
	}
	return name, true, true
}

func fieldRules(field protoreflect.FieldDescriptor) *validate.FieldRules {
	rules, _ := proto.GetExtension(field.Options(), validate.E_Field).(*validate.FieldRules)
	return rules
}

// fieldViolation is the violation of rule among rules, a field's.
func fieldViolation(rules *validate.FieldRules, rule string) (string, string, bool) {
	if rules == nil {
		return "", "", false
	}
	for _, cel := range rules.GetCel() {
		if cel.GetId() == rule {
			return rule, cel.GetMessage(), true
		}
	}
	switch {
	case rule == "required":
		// native field.go
		return rule, "value is required", rules.GetRequired()
	case rule == "enum.defined_only":
		// native enum.go
		return rule, "value must be one of the defined enum values", rules.GetEnum().GetDefinedOnly()
	case strings.HasPrefix(rule, "string."):
		return stringViolation(rules.GetString(), rule)
	case strings.HasPrefix(rule, "bytes."):
		return bytesViolation(rules.GetBytes(), rule)
	case strings.HasPrefix(rule, "repeated."):
		return repeatedViolation(rules.GetRepeated(), rule)
	}
	return numericViolation(rules, rule)
}

// stringViolation follows native_string.go.
func stringViolation(rules *validate.StringRules, rule string) (string, string, bool) {
	if rules == nil {
		return "", "", false
	}
	switch rule {
	case "string.len":
		return rule, fmt.Sprintf("must be %d characters", rules.GetLen()), rules.HasLen()
	case "string.min_len":
		return rule, fmt.Sprintf("must be at least %d characters", rules.GetMinLen()), rules.HasMinLen()
	case "string.max_len":
		return rule, fmt.Sprintf("must be at most %d characters", rules.GetMaxLen()), rules.HasMaxLen()
	case "string.len_bytes":
		return rule, fmt.Sprintf("must be %d bytes", rules.GetLenBytes()), rules.HasLenBytes()
	case "string.min_bytes":
		return rule, fmt.Sprintf("must be at least %d bytes", rules.GetMinBytes()), rules.HasMinBytes()
	case "string.max_bytes":
		return rule, fmt.Sprintf("must be at most %d bytes", rules.GetMaxBytes()), rules.HasMaxBytes()
	case "string.pattern":
		return rule, fmt.Sprintf("does not match regex pattern `%s`", rules.GetPattern()), rules.HasPattern()
	case "string.in":
		return rule, "must be in list [" + strings.Join(rules.GetIn(), ", ") + "]", len(rules.GetIn()) > 0
	}
	return "", "", false
}

// bytesViolation follows native_bytes.go.
func bytesViolation(rules *validate.BytesRules, rule string) (string, string, bool) {
	if rules == nil {
		return "", "", false
	}
	switch rule {
	case "bytes.len":
		return rule, fmt.Sprintf("must be %d bytes", rules.GetLen()), rules.HasLen()
	case "bytes.min_len":
		return rule, fmt.Sprintf("must be at least %d bytes", rules.GetMinLen()), rules.HasMinLen()
	case "bytes.max_len":
		return rule, fmt.Sprintf("must be at most %d bytes", rules.GetMaxLen()), rules.HasMaxLen()
	case "bytes.pattern":
		return rule, fmt.Sprintf("must match regex pattern `%s`", rules.GetPattern()), rules.HasPattern()
	}
	return "", "", false
}

// repeatedViolation follows native_repeated.go.
func repeatedViolation(rules *validate.RepeatedRules, rule string) (string, string, bool) {
	if rules == nil {
		return "", "", false
	}
	switch rule {
	case "repeated.min_items":
		return rule, fmt.Sprintf("must contain at least %d item(s)", rules.GetMinItems()), rules.HasMinItems()
	case "repeated.max_items":
		return rule, fmt.Sprintf("must contain no more than %d item(s)", rules.GetMaxItems()), rules.HasMaxItems()
	case "repeated.unique":
		return rule, "repeated value must contain unique items", rules.GetUnique()
	}
	return "", "", false
}

// numericViolation follows native_numeric.go: rule names a bound of the
// field's numeric rules ("uint32.gt"), and the violation is the one its lower
// and upper bounds make together.
func numericViolation(rules *validate.FieldRules, rule string) (string, string, bool) {
	typeName, bound, found := strings.Cut(rule, ".")
	if !found {
		return "", "", false
	}
	typed := rules.ProtoReflect()
	which := typed.WhichOneof(typed.Descriptor().Oneofs().ByName("type"))
	if which == nil || string(which.Name()) != typeName || which.Message() == nil {
		return "", "", false
	}
	numeric := typed.Get(which).Message()
	// Only numeric, duration and timestamp rules have bounds: the rules of
	// another kind (enum.not_in, say) name none.
	greaterThan := numeric.Descriptor().Oneofs().ByName("greater_than")
	lessThan := numeric.Descriptor().Oneofs().ByName("less_than")
	if greaterThan == nil || lessThan == nil {
		return "", "", false
	}
	lower := numeric.WhichOneof(greaterThan)
	upper := numeric.WhichOneof(lessThan)
	// The bound rule names is the one that fails first: the lower bound of
	// gt/gte, the upper of lt/lte. It is named exactly: a rule the field does
	// not carry, such as gte on a field with gt, names no violation.
	wanted := lower
	if strings.HasPrefix(bound, "lt") {
		wanted = upper
	}
	if wanted == nil || bound != string(wanted.Name()) {
		return "", "", false
	}
	// A timestamp's gt_now and lt_now, though in the same oneofs as its
	// bounds, are rules of their own (the predefined CEL rules
	// timestamp.gt_now and timestamp.lt_now), never joined with the other
	// side's bound, and that bound is never joined with them.
	if wanted.Kind() == protoreflect.BoolKind {
		if !numeric.Get(wanted).Bool() {
			return "", "", false
		}
		if wanted == lower {
			return typeName + "." + bound, "must be greater than now", true
		}
		return typeName + "." + bound, "must be less than now", true
	}
	// A timestamp's or duration's bound is a message, which protovalidate's
	// CEL rules format in their own way: the SDK names no violation for it.
	if wanted.Kind() == protoreflect.MessageKind {
		return "", "", false
	}
	if lower != nil && lower.Kind() == protoreflect.BoolKind {
		lower = nil
	}
	if upper != nil && upper.Kind() == protoreflect.BoolKind {
		upper = nil
	}
	switch {
	case upper == nil:
		lo := numeric.Get(lower)
		return typeName + "." + string(lower.Name()), "must be " + loMessage(lower, lo), true
	case lower == nil:
		hi := numeric.Get(upper)
		return typeName + "." + string(upper.Name()), "must be " + hiMessage(upper, hi), true
	}
	lo, hi := numeric.Get(lower), numeric.Get(upper)
	ruleID := typeName + "." + string(lower.Name()) + "_" + string(upper.Name())
	conjunction := "and"
	if compare(hi, lo) < 0 {
		ruleID += "_exclusive"
		conjunction = "or"
	}
	return ruleID, fmt.Sprintf("must be %s %s %s", loMessage(lower, lo), conjunction, hiMessage(upper, hi)), true
}

func loMessage(bound protoreflect.FieldDescriptor, value protoreflect.Value) string {
	if bound.Name() == "gt" {
		return "greater than " + format(value)
	}
	return "greater than or equal to " + format(value)
}

func hiMessage(bound protoreflect.FieldDescriptor, value protoreflect.Value) string {
	if bound.Name() == "lt" {
		return "less than " + format(value)
	}
	return "less than or equal to " + format(value)
}

// format prints a bound as protovalidate's native rules do.
func format(value protoreflect.Value) string {
	switch v := value.Interface().(type) {
	case float32:
		return printFloat(float64(v))
	case float64:
		return printFloat(v)
	default:
		return fmt.Sprintf("%v", v)
	}
}

func printFloat(value float64) string {
	switch {
	case math.IsNaN(value):
		return "NaN"
	case math.IsInf(value, -1):
		return "-Infinity"
	case math.IsInf(value, 1):
		return "Infinity"
	}
	return strconv.FormatFloat(value, 'f', -1, 64)
}

func compare(a, b protoreflect.Value) int {
	switch av := a.Interface().(type) {
	case int32:
		return cmp(int64(av), int64(b.Interface().(int32)))
	case int64:
		return cmp(av, b.Interface().(int64))
	case uint32:
		return cmpUnsigned(uint64(av), uint64(b.Interface().(uint32)))
	case uint64:
		return cmpUnsigned(av, b.Interface().(uint64))
	case float32:
		return cmpFloat(float64(av), float64(b.Interface().(float32)))
	case float64:
		return cmpFloat(av, b.Interface().(float64))
	}
	return 0
}

func cmp(a, b int64) int {
	switch {
	case a < b:
		return -1
	case a > b:
		return 1
	}
	return 0
}

func cmpUnsigned(a, b uint64) int {
	switch {
	case a < b:
		return -1
	case a > b:
		return 1
	}
	return 0
}

func cmpFloat(a, b float64) int {
	switch {
	case a < b:
		return -1
	case a > b:
		return 1
	}
	return 0
}

// oneofViolation is the violation of a oneof's required rule (native oneof.go).
func oneofViolation(oneof protoreflect.OneofDescriptor, rule string) (string, string, bool) {
	rules, _ := proto.GetExtension(oneof.Options(), validate.E_Oneof).(*validate.OneofRules)
	if rule != "required" || !rules.GetRequired() {
		return "", "", false
	}
	return rule, "exactly one field is required in oneof", true
}

// messageViolation is the violation of a rule on the message itself: its
// required oneof rule (native message_oneof.go) or a custom CEL rule.
func messageViolation(desc protoreflect.MessageDescriptor, rule string) (string, string, bool) {
	rules, _ := proto.GetExtension(desc.Options(), validate.E_Message).(*validate.MessageRules)
	for _, cel := range rules.GetCel() {
		if cel.GetId() == rule {
			return rule, cel.GetMessage(), true
		}
	}
	if rule != "message.oneof" {
		return "", "", false
	}
	for _, oneof := range rules.GetOneof() {
		if oneof.GetRequired() {
			return rule, "one of " + strings.Join(oneof.GetFields(), ", ") + " must be set", true
		}
	}
	return "", "", false
}

// StringViolation is Violation of the first string rule value breaks at path
// in msg, in the order protovalidate checks them (native_string.go): its
// length in characters (len, min_len, max_len), in bytes (len_bytes,
// min_bytes, max_bytes), then its pattern and its list of values. ok is
// false when value keeps them all, or path names no string field.
func StringViolation(msg proto.Message, path, value string) (ruleID, message string, ok bool) {
	rules, found := stringRulesAt(msg, path)
	if !found {
		return "", "", false
	}
	chars := uint64(utf8.RuneCountInString(value))
	bytes := uint64(len(value))
	var broken string
	switch {
	case rules.HasLen() && chars != rules.GetLen():
		broken = "string.len"
	case rules.HasMinLen() && chars < rules.GetMinLen():
		broken = "string.min_len"
	case rules.HasMaxLen() && chars > rules.GetMaxLen():
		broken = "string.max_len"
	case rules.HasLenBytes() && bytes != rules.GetLenBytes():
		broken = "string.len_bytes"
	case rules.HasMinBytes() && bytes < rules.GetMinBytes():
		broken = "string.min_bytes"
	case rules.HasMaxBytes() && bytes > rules.GetMaxBytes():
		broken = "string.max_bytes"
	case rules.HasPattern() && !regexp.MustCompile(rules.GetPattern()).MatchString(value):
		broken = "string.pattern"
	case len(rules.GetIn()) > 0 && !slices.Contains(rules.GetIn(), value):
		broken = "string.in"
	default:
		return "", "", false
	}
	return Violation(msg, path, broken)
}

func stringRulesAt(msg proto.Message, path string) (*validate.StringRules, bool) {
	desc := msg.ProtoReflect().Descriptor()
	segments := strings.Split(path, ".")
	for i, segment := range segments {
		name, indexed, valid := parseSegment(segment)
		if !valid {
			return nil, false
		}
		field := desc.Fields().ByName(protoreflect.Name(name))
		if field == nil {
			return nil, false
		}
		if i == len(segments)-1 {
			rules := fieldRules(field)
			if indexed {
				rules = rules.GetRepeated().GetItems()
			}
			return rules.GetString(), rules.GetString() != nil
		}
		if field.Message() == nil {
			return nil, false
		}
		desc = field.Message()
	}
	return nil, false
}

// Lookup is Violation of rule at path in a request of the API's packages:
// one whose name ends in Request. ok is true only when every such request
// with a field (or a oneof) at path carries the rule and reports the same
// rule ID and message for it: a rule is never lent to a request whose field
// does not have it, so the request a refusal names carries it too. For an
// empty path, a rule on a message itself such as a batch item refused on its
// own, any message of the packages counts, and those without the rule are
// left out: such a rule is a custom CEL rule, named for its message.
func Lookup(packages []string, path, rule string) (ruleID, message string, ok bool) {
	found := false
	protoregistry.GlobalTypes.RangeMessages(func(mt protoreflect.MessageType) bool {
		desc := mt.Descriptor()
		if (path != "" && !strings.HasSuffix(string(desc.Name()), "Request")) || !slices.Contains(packages, string(desc.ParentFile().Package())) {
			return true
		}
		if path != "" && !hasPath(desc, path) {
			return true
		}
		id, text, has := Violation(mt.Zero().Interface(), path, rule)
		if !has && path == "" {
			return true
		}
		if !has || (found && (id != ruleID || text != message)) {
			ok, ruleID, message = false, "", ""
			return false
		}
		found, ok, ruleID, message = true, true, id, text
		return true
	})
	return ruleID, message, ok
}

// LookupString is StringViolation of value at path in a request of the API's
// packages, as Lookup is Violation: ok only when every such request with a
// field at path has string rules there and agrees on the violation value
// makes.
func LookupString(packages []string, path, value string) (ruleID, message string, ok bool) {
	found := false
	protoregistry.GlobalTypes.RangeMessages(func(mt protoreflect.MessageType) bool {
		desc := mt.Descriptor()
		if !strings.HasSuffix(string(desc.Name()), "Request") || !slices.Contains(packages, string(desc.ParentFile().Package())) || !hasPath(desc, path) {
			return true
		}
		_, isString := stringRulesAt(mt.Zero().Interface(), path)
		id, text, has := StringViolation(mt.Zero().Interface(), path, value)
		if !isString || (found && (!has || id != ruleID || text != message)) {
			ok, ruleID, message = false, "", ""
			return false
		}
		found, ok, ruleID, message = true, has, id, text
		return true
	})
	return ruleID, message, ok
}

// hasPath reports whether desc has a field at path, or a oneof as its last
// element.
func hasPath(desc protoreflect.MessageDescriptor, path string) bool {
	segments := strings.Split(path, ".")
	for i, segment := range segments {
		name, indexed, valid := parseSegment(segment)
		if !valid {
			return false
		}
		field := desc.Fields().ByName(protoreflect.Name(name))
		last := i == len(segments)-1
		if field == nil {
			return last && !indexed && desc.Oneofs().ByName(protoreflect.Name(name)) != nil
		}
		if last {
			return !indexed || field.IsList()
		}
		if field.Message() == nil {
			return false
		}
		desc = field.Message()
	}
	return false
}
