package publicid_test

import (
	"encoding/json"
	stderrors "errors"
	"math/big"
	"os"
	"strconv"
	"testing"

	ledgerrdv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/ledger/read/v1"
	orderv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/orders/v1"
	apiopts "github.com/Fabric-Labs/polyester-sdk-go/gen/polyester/api"
	triggersv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/triggers/v1"
	"github.com/Fabric-Labs/polyester-sdk-go/publicid"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/types/descriptorpb"
)

// Every kind of polyester.api.IdKind has the prefix its id_prefix option
// names, and no two kinds share one.
func TestPrefixesFollowTheIDKindAnnotation(t *testing.T) {
	values := apiopts.IdKind(0).Descriptor().Values()
	seen := map[string]publicid.Kind{}
	for i := 0; i < values.Len(); i++ {
		value := values.Get(i)
		kind := publicid.Kind(value.Number())
		opts, _ := value.Options().(*descriptorpb.EnumValueOptions)
		want, _ := proto.GetExtension(opts, apiopts.E_IdPrefix).(string)
		if got := publicid.Prefix(kind); got != want {
			t.Errorf("Prefix(%s) = %q; want %q", value.Name(), got, want)
		}
		if want == "" {
			continue
		}
		if other, ok := seen[want]; ok {
			t.Errorf("%s and %s share the prefix %q", other, kind, want)
		}
		seen[want] = kind
	}
	for kind, want := range map[publicid.Kind]string{
		publicid.Account: "acc", publicid.Order: "ord", publicid.Trigger: "trg",
		publicid.StatementExport: "exp", publicid.Transfer: "xfr", publicid.DustConversion: "cnv",
	} {
		if got := publicid.Prefix(kind); got != want {
			t.Errorf("Prefix(%s) = %q; want %q", kind, got, want)
		}
	}
}

// The kind of a public ID field is the field's id_kind annotation.
func TestKindOfReadsTheFieldAnnotation(t *testing.T) {
	cases := []struct {
		msg   proto.Message
		field string
		want  publicid.Kind
		ok    bool
	}{
		{&orderv1.Order{}, "order_id", publicid.Order, true},
		{&triggersv1.Trigger{}, "trigger_id", publicid.Trigger, true},
		{&triggersv1.Trigger{}, "subaccount_id", publicid.Account, true},
		{&ledgerrdv1.StatementExport{}, "export_id", publicid.StatementExport, true},
		{&orderv1.Order{}, "client_order_id", 0, false},
	}
	for _, tc := range cases {
		fd := tc.msg.ProtoReflect().Descriptor().Fields().ByName(protoreflect.Name(tc.field))
		got, ok := publicid.KindOf(fd)
		if got != tc.want || ok != tc.ok {
			t.Errorf("KindOf(%s) = %s, %v; want %s, %v", fd.FullName(), got, ok, tc.want, tc.ok)
		}
	}
}

// vector is one of the contract's prefixed public ID vectors
// (testdata/prefixed_public_ids.json, kept as published).
type vector struct {
	Mode  string `json:"mode"`
	Kind  string `json:"kind"`
	Text  string `json:"text"`
	Value string `json:"value"`
	Error string `json:"error"`
}

func kindByPrefix(t *testing.T, prefix string) publicid.Kind {
	t.Helper()
	values := apiopts.IdKind(0).Descriptor().Values()
	for i := 0; i < values.Len(); i++ {
		kind := publicid.Kind(values.Get(i).Number())
		if publicid.Prefix(kind) == prefix {
			return kind
		}
	}
	t.Fatalf("no kind has the prefix %q", prefix)
	return 0
}

func wide(kind publicid.Kind) bool {
	return kind == publicid.Transfer || kind == publicid.DustConversion
}

func reason(err error) publicid.Reason {
	var e *publicid.Error
	if stderrors.As(err, &e) {
		return e.Reason
	}
	return ""
}

// The codec writes and reads every vector of the contract as the API does,
// and refuses each refused one for the contract's reason.
func TestContractVectors(t *testing.T) {
	data, err := os.ReadFile("../testdata/prefixed_public_ids.json")
	if err != nil {
		t.Fatal(err)
	}
	var vectors []vector
	if err := json.Unmarshal(data, &vectors); err != nil {
		t.Fatal(err)
	}
	checked := 0
	for _, v := range vectors {
		if v.Mode == "any" {
			continue // a read of any kind: the SDK reads a public ID of a known kind.
		}
		kind := kindByPrefix(t, v.Kind)
		switch {
		case v.Mode == "wire_decimal":
			got, err := publicid.FormatDecimal(kind, v.Value)
			if v.Error != "" {
				if reason(err) != publicid.Reason(v.Error) {
					t.Errorf("FormatDecimal(%s, %q) = %q, %v; want the reason %s", kind, v.Value, got, err, v.Error)
				}
			} else if err != nil || got != v.Text {
				t.Errorf("FormatDecimal(%s, %q) = %q, %v; want %q", kind, v.Value, got, err, v.Text)
			}
		case v.Error != "":
			if got, err := publicid.ParseDecimal(kind, v.Text); reason(err) != publicid.Reason(v.Error) {
				t.Errorf("ParseDecimal(%s, %q) = %q, %v; want the reason %s", kind, v.Text, got, err, v.Error)
			}
			if !wide(kind) {
				if got, err := publicid.Parse(kind, v.Text); reason(err) != publicid.Reason(v.Error) {
					t.Errorf("Parse(%s, %q) = %d, %v; want the reason %s", kind, v.Text, got, err, v.Error)
				}
			}
		default:
			got, err := publicid.ParseDecimal(kind, v.Text)
			if err != nil || got != v.Value {
				t.Errorf("ParseDecimal(%s, %q) = %q, %v; want %s", kind, v.Text, got, err, v.Value)
			}
			if back, err := publicid.FormatDecimal(kind, v.Value); err != nil || back != v.Text {
				t.Errorf("FormatDecimal(%s, %s) = %q, %v; want %q", kind, v.Value, back, err, v.Text)
			}
			if value, err := strconv.ParseUint(v.Value, 10, 64); err == nil {
				if got, err := publicid.Parse(kind, v.Text); err != nil || got != value {
					t.Errorf("Parse(%s, %q) = %d, %v; want %d", kind, v.Text, got, err, value)
				}
				if back := publicid.Format(kind, value); back != v.Text {
					t.Errorf("Format(%s, %d) = %q; want %q", kind, value, back, v.Text)
				}
			}
		}
		checked++
	}
	if checked < 50 {
		t.Fatalf("checked %d vectors; the contract publishes more", checked)
	}
}

// Format and Parse invert each other over the whole range of a kind.
func TestFormatAndParseRoundTrip(t *testing.T) {
	for _, value := range []uint64{0, 1, 57, 58, 1_000_000, 10411407366224533270, ^uint64(0)} {
		text := publicid.Format(publicid.Order, value)
		got, err := publicid.Parse(publicid.Order, text)
		if err != nil || got != value {
			t.Errorf("Parse(Order, Format(Order, %d) = %q) = %d, %v", value, text, got, err)
		}
	}
	if got := publicid.Format(publicid.Order, 10411407366224533270); got != "ord_RAi47sggXAD" {
		t.Errorf("Format(Order, 10411407366224533270) = %q; want ord_RAi47sggXAD", got)
	}
	max128 := new(big.Int).Sub(new(big.Int).Lsh(big.NewInt(1), 128), big.NewInt(1))
	for _, value := range []string{"0", "1", "77001", "18446744073709551616", max128.String()} {
		text, err := publicid.FormatDecimal(publicid.Transfer, value)
		if err != nil {
			t.Fatalf("FormatDecimal(Transfer, %s): %v", value, err)
		}
		got, err := publicid.ParseDecimal(publicid.Transfer, text)
		if err != nil || got != value {
			t.Errorf("ParseDecimal(Transfer, %q) = %q, %v; want %s", text, got, err, value)
		}
	}
}

// A public ID of another kind, a bare one and a malformed one are refused
// with the reason, the expected prefix and the prefix found.
func TestParseRefusesAnotherKindAndABareID(t *testing.T) {
	cases := []struct {
		text   string
		reason publicid.Reason
		got    string
	}{
		{"trg_LcyS6x5DzfH", publicid.WrongKind, "trg"},
		{"RAi47sggXAD", publicid.MissingKind, ""},
		{"xyz_2", publicid.UnknownKind, "xyz"},
		{"ord_1RAi47sggXAD", publicid.Malformed, ""},
		{" ord_RAi47sggXAD", publicid.Malformed, ""},
		{"ord_jpXCZedGfVR", publicid.OutOfRange, ""},
	}
	for _, tc := range cases {
		_, err := publicid.Parse(publicid.Order, tc.text)
		var e *publicid.Error
		if !stderrors.As(err, &e) || e.Reason != tc.reason || e.Kind != publicid.Order || e.Got != tc.got {
			t.Errorf("Parse(Order, %q) error = %#v; want reason %s, kind Order, got %q", tc.text, err, tc.reason, tc.got)
		}
	}
}
