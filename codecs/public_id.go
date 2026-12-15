package codecs

import (
	stderrors "errors"
	"strings"
	"sync"

	"github.com/Fabric-Labs/polyester-sdk-go/internal/refusalfault"
	"github.com/Fabric-Labs/polyester-sdk-go/publicid"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
)

// The SDK writes and reads a public ID by the proto field that carries it:
// the field's id_kind option names its kind, so its prefix comes from the
// contract. A field a later contract adds needs no table here.

// fieldKinds caches the kind of each public ID field, by full field name.
var fieldKinds sync.Map

// FieldKind returns the kind of public ID msg's field name carries, its
// id_kind option. msg may be a typed nil, such as
// (*orderv1.GetOrderRequest)(nil). A field msg lacks, or one without the
// option, is a mistake in the SDK and panics.
func FieldKind(msg proto.Message, name protoreflect.Name) publicid.Kind {
	return fieldKind(msg.ProtoReflect().Descriptor(), name)
}

func fieldKind(md protoreflect.MessageDescriptor, name protoreflect.Name) publicid.Kind {
	key := string(md.FullName()) + "." + string(name)
	if kind, ok := fieldKinds.Load(key); ok {
		return kind.(publicid.Kind)
	}
	kind, ok := publicid.KindOf(md.Fields().ByName(name))
	if !ok || publicid.Prefix(kind) == "" {
		panic("codecs: " + key + " is no public ID field (no id_kind option)")
	}
	fieldKinds.Store(key, kind)
	return kind
}

// PublicID returns the public ID msg carries in field name as the SDK
// returns it: the kind's prefix and the base58 of the value, such as
// "ord_XpsZERAyJ1Z". An unset ID (0, or empty text) is "". An unsigned
// 128-bit ID the wire carries as decimal text is written the same way
// ("xfr_Ptc" for "77001"). Text the API already writes as a finished ID,
// such as "flow_..." or an "ak_" API key ID, is returned as it is.
func PublicID(msg proto.Message, name protoreflect.Name) string {
	m := msg.ProtoReflect()
	fd := m.Descriptor().Fields().ByName(name)
	kind := fieldKind(m.Descriptor(), name)
	if !m.IsValid() {
		return ""
	}
	return formatValue(kind, fd, m.Get(fd))
}

// PublicIDs returns the public IDs of msg's repeated field name, each as
// PublicID writes one; nil when there are none.
func PublicIDs(msg proto.Message, name protoreflect.Name) []string {
	m := msg.ProtoReflect()
	fd := m.Descriptor().Fields().ByName(name)
	kind := fieldKind(m.Descriptor(), name)
	if !m.IsValid() || !fd.IsList() {
		return nil
	}
	list := m.Get(fd).List()
	if list.Len() == 0 {
		return nil
	}
	out := make([]string, 0, list.Len())
	for i := 0; i < list.Len(); i++ {
		out = append(out, formatValue(kind, fd, list.Get(i)))
	}
	return out
}

// FormatFieldID writes id, a value of msg's public ID field name, as
// PublicID would: "" for 0.
func FormatFieldID(msg proto.Message, name protoreflect.Name, id uint64) string {
	if id == 0 {
		return ""
	}
	return publicid.Format(FieldKind(msg, name), id)
}

func formatValue(kind publicid.Kind, fd protoreflect.FieldDescriptor, v protoreflect.Value) string {
	switch fd.Kind() {
	case protoreflect.Fixed64Kind, protoreflect.Uint64Kind:
		if v.Uint() == 0 {
			return ""
		}
		return publicid.Format(kind, v.Uint())
	case protoreflect.StringKind:
		return formatText(kind, v.String())
	default:
		panic("codecs: " + string(fd.FullName()) + " carries a public ID of an unsupported proto kind " + fd.Kind().String())
	}
}

// formatText writes a public ID the wire carries as text: decimal for the
// unsigned 128-bit kinds, bare base58 or already prefixed for the others.
// Text that is neither (a finished ID such as "flow_..." or an "ak_" API key
// ID) is kept as sent, never corrupted or prefixed twice.
func formatText(kind publicid.Kind, text string) string {
	if text == "" || (publicid.Wide(kind) && text == "0") {
		return ""
	}
	if publicid.Wide(kind) {
		if out, err := publicid.FormatDecimal(kind, text); err == nil {
			return out
		}
		return text
	}
	if strings.HasPrefix(text, publicid.Prefix(kind)+"_") {
		return text
	}
	if id, err := parseID(text, "id"); err == nil && id != 0 && FormatID(id) == text {
		return publicid.Format(kind, id)
	}
	return text
}

// ParseFieldID reads value, a public ID parameter for msg's field name, as
// that field's kind writes it, such as "ord_XpsZERAyJ1Z" for an order ID,
// and returns the value the wire carries. label names the parameter in a
// refusal. Any other spelling (a bare base58 ID, another kind's prefix,
// spaces, a leading "1", a value beyond uint64) is refused before sending
// with *errors.ValidationError naming label and the expected prefix, as a
// malformed ID (refusalfault.ErrMalformedID); "<prefix>_1", which names 0,
// is refused as a zero ID (refusalfault.ErrZeroID).
func ParseFieldID(msg proto.Message, name protoreflect.Name, value, label string) (uint64, error) {
	return ParseKindID(FieldKind(msg, name), value, label)
}

// ParseKindID reads value, a public ID parameter of kind, as ParseFieldID
// does.
func ParseKindID(kind publicid.Kind, value, label string) (uint64, error) {
	id, err := publicid.Parse(kind, value)
	if err != nil {
		return 0, idRefusal(kind, label, err)
	}
	if id == 0 {
		return 0, zeroIDRefusal(kind, label)
	}
	return id, nil
}

// ParseFieldDecimalID reads value, a public ID parameter for msg's field
// name that the wire carries as decimal text (an unsigned 128-bit transfer
// or dust conversion ID), as ParseFieldID does, and returns the decimal.
func ParseFieldDecimalID(msg proto.Message, name protoreflect.Name, value, label string) (string, error) {
	kind := FieldKind(msg, name)
	decimal, err := publicid.ParseDecimal(kind, value)
	if err != nil {
		return "", idRefusal(kind, label, err)
	}
	if decimal == "0" {
		return "", zeroIDRefusal(kind, label)
	}
	return decimal, nil
}

func zeroIDRefusal(kind publicid.Kind, label string) error {
	return refusalfault.New(label+` must be a non-zero "`+publicid.Prefix(kind)+`_" public ID`, refusalfault.ErrZeroID)
}

func idRefusal(kind publicid.Kind, label string, err error) error {
	var e *publicid.Error
	if !stderrors.As(err, &e) {
		return refusalfault.New(label+": "+err.Error(), refusalfault.ErrMalformedID)
	}
	want := `"` + publicid.Prefix(kind) + `_"`
	var msg string
	switch e.Reason {
	case publicid.MissingKind:
		msg = label + " must be a public ID starting with " + want + "; got no kind prefix"
	case publicid.WrongKind, publicid.UnknownKind:
		msg = label + " must be a public ID starting with " + want + `; got "` + e.Got + `_"`
	case publicid.OutOfRange:
		msg = label + " exceeds the range of a " + want + " public ID"
	default:
		msg = label + " must be a " + want + " public ID in canonical base58, as the API writes it (no spaces, no leading 1)"
	}
	return refusalfault.New(msg, refusalfault.ErrMalformedID)
}
