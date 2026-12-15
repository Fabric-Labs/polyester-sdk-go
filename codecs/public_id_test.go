package codecs

import (
	stderrors "errors"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	sdkerrors "github.com/Fabric-Labs/polyester-sdk-go/errors"
	lifecyclev1 "github.com/Fabric-Labs/polyester-sdk-go/gen/chain/lifecycle/v1"
	ledgerrdv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/ledger/read/v1"
	orderv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/orders/v1"
	privatewsv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/privatews/v1"
	transferv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/transfer/v1"
	triggersv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/triggers/v1"
	"github.com/Fabric-Labs/polyester-sdk-go/internal/refusalfault"
	"github.com/Fabric-Labs/polyester-sdk-go/publicid"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/reflect/protoregistry"
)

// A public ID field is written with the prefix of the kind its id_kind
// option names; an unset one is empty.
func TestPublicIDWritesTheFieldsKind(t *testing.T) {
	trigger := &triggersv1.Trigger{TriggerId: 42, SubaccountId: 42, ParentOrderId: new(uint64(42))}
	for field, want := range map[protoreflect.Name]string{
		"trigger_id":      "trg_j",
		"subaccount_id":   "acc_j",
		"parent_order_id": "ord_j",
		"order_list_id":   "",
	} {
		if got := PublicID(trigger, field); got != want {
			t.Errorf("PublicID(Trigger, %s) = %q; want %q", field, got, want)
		}
	}
	if got := PublicID((*triggersv1.Trigger)(nil), "trigger_id"); got != "" {
		t.Errorf("PublicID(nil Trigger) = %q; want empty", got)
	}
	if got := FormatFieldID((*orderv1.Order)(nil), "order_id", 10411407366224533270); got != "ord_RAi47sggXAD" {
		t.Errorf("FormatFieldID(Order.order_id) = %q; want ord_RAi47sggXAD", got)
	}
	if got := FormatFieldID((*orderv1.Order)(nil), "order_id", 0); got != "" {
		t.Errorf("FormatFieldID(Order.order_id, 0) = %q; want empty", got)
	}
	unit := &privatewsv1.Unavailable{OrderIds: []uint64{1, 57}}
	if got := PublicIDs(unit, "order_ids"); len(got) != 2 || got[0] != "ord_2" || got[1] != "ord_z" {
		t.Errorf("PublicIDs(Unavailable.order_ids) = %q; want [ord_2 ord_z]", got)
	}
	if got := PublicIDs(&privatewsv1.Unavailable{}, "order_ids"); got != nil {
		t.Errorf("PublicIDs(empty) = %q; want nil", got)
	}
}

// An unsigned 128-bit ID the wire carries as decimal text is written as
// its kind's public ID; text the API sends as a finished ID is kept.
func TestPublicIDWritesTextIDs(t *testing.T) {
	cases := []struct {
		msg   interface{ ProtoReflect() protoreflect.Message }
		field protoreflect.Name
		want  string
	}{
		{&ledgerrdv1.TransferRow{TransferId: "77001"}, "transfer_id", "xfr_Ptc"},
		{&ledgerrdv1.TransferRow{TransferId: "0"}, "transfer_id", ""},
		{&ledgerrdv1.TransferRow{}, "transfer_id", ""},
		{&transferv1.DustConversion{ConversionId: "77001"}, "conversion_id", "cnv_Ptc"},
		{&orderv1.OrderTransfer{TxId: "340282366920938463463374607431768211455"}, "tx_id", "xfr_YcVfxkQb6JRzqk5kF2tNLv"},
		{&lifecyclev1.FlowStepActivityView{LedgerTransferId: "not-decimal"}, "ledger_transfer_id", "not-decimal"},
		{&lifecyclev1.FlowSummaryView{FlowId: "flow_2"}, "flow_id", "flow_2"},
		{&transferv1.ResolvedDestination{RootAccountPublicId: "j"}, "root_account_public_id", "acc_j"},
		{&transferv1.ResolvedDestination{RootAccountPublicId: "acc_j"}, "root_account_public_id", "acc_j"},
	}
	for _, tc := range cases {
		msg := tc.msg.ProtoReflect().Interface()
		if got := PublicID(msg, tc.field); got != tc.want {
			t.Errorf("PublicID(%s, %s) = %q; want %q", msg.ProtoReflect().Descriptor().Name(), tc.field, got, tc.want)
		}
	}
}

// A parameter is read only as its field's kind writes it; every other
// spelling is refused before sending, naming the parameter and the prefix.
func TestParseFieldIDTakesOnlyTheFieldsKind(t *testing.T) {
	req := (*orderv1.CancelOrderRequest)(nil)
	if got, err := ParseFieldID(req, "order_id", "ord_RAi47sggXAD", "order_id"); err != nil || got != 10411407366224533270 {
		t.Fatalf("ParseFieldID(ord_RAi47sggXAD) = %d, %v", got, err)
	}
	for value, fault := range map[string]error{
		"RAi47sggXAD":      refusalfault.ErrMalformedID,
		"trg_RAi47sggXAD":  refusalfault.ErrMalformedID,
		"xyz_RAi47sggXAD":  refusalfault.ErrMalformedID,
		"ord_1RAi47sggXAD": refusalfault.ErrMalformedID,
		" ord_RAi47sggXAD": refusalfault.ErrMalformedID,
		"ord_jpXCZedGfVR":  refusalfault.ErrMalformedID,
		"":                 refusalfault.ErrMalformedID,
		"ord_1":            refusalfault.ErrZeroID,
	} {
		_, err := ParseFieldID(req, "order_id", value, "order_id")
		var validation *sdkerrors.ValidationError
		if !stderrors.As(err, &validation) || !stderrors.Is(err, fault) {
			t.Errorf("ParseFieldID(%q) = %v; want a ValidationError with %v", value, err, fault)
			continue
		}
		if !strings.HasPrefix(validation.Msg, "order_id ") || !strings.Contains(validation.Msg, "ord_") {
			t.Errorf("ParseFieldID(%q) refusal %q does not name order_id and ord_", value, validation.Msg)
		}
	}
	if _, err := ParseFieldID(req, "order_id", "trg_2", "order_id"); err == nil || !strings.Contains(err.Error(), `"trg_"`) {
		t.Errorf("ParseFieldID(trg_2) = %v; want a refusal naming the prefix it got", err)
	}
	if got, err := ParseFieldDecimalID((*transferv1.GetDustConversionRequest)(nil), "conversion_id", "cnv_Ptc", "conversion_id"); err != nil || got != "77001" {
		t.Errorf("ParseFieldDecimalID(cnv_Ptc) = %q, %v; want 77001", got, err)
	}
	if _, err := ParseFieldDecimalID((*transferv1.GetDustConversionRequest)(nil), "conversion_id", "77001", "conversion_id"); !stderrors.Is(err, refusalfault.ErrMalformedID) {
		t.Errorf("ParseFieldDecimalID(77001) = %v; want a malformed-ID refusal", err)
	}
	if _, err := ParseFieldDecimalID((*transferv1.GetDustConversionRequest)(nil), "conversion_id", "cnv_1", "conversion_id"); !stderrors.Is(err, refusalfault.ErrZeroID) {
		t.Errorf("ParseFieldDecimalID(cnv_1) = %v; want a zero-ID refusal", err)
	}
}

// A field without an id_kind option is no public ID field: naming one is a
// mistake in the SDK, which panics rather than writing an ID unprefixed.
func TestFieldKindPanicsOnAFieldWithoutAnIDKind(t *testing.T) {
	for _, name := range []protoreflect.Name{"client_order_id", "no_such_field"} {
		func() {
			defer func() {
				if recover() == nil {
					t.Errorf("FieldKind(Order, %s) did not panic", name)
				}
			}()
			FieldKind((*orderv1.Order)(nil), name)
		}()
	}
}

// publicIDFieldFuncs are the functions that name a public ID field by its
// proto name.
var publicIDFieldFuncs = map[string]bool{
	"PublicID": true, "PublicIDs": true, "FormatFieldID": true,
	"ParseFieldID": true, "ParseFieldDecimalID": true, "FieldKind": true,
}

// Every field name the SDK passes to these functions is a public ID field
// of the contract: a misspelt name, or one the contract no longer marks with
// id_kind, fails here rather than at run time.
func TestPublicIDFieldNamesAreAnnotatedFields(t *testing.T) {
	annotated := map[string]bool{}
	protoregistry.GlobalFiles.RangeFiles(func(fd protoreflect.FileDescriptor) bool {
		var walk func(protoreflect.MessageDescriptors)
		walk = func(ms protoreflect.MessageDescriptors) {
			for i := 0; i < ms.Len(); i++ {
				fields := ms.Get(i).Fields()
				for j := 0; j < fields.Len(); j++ {
					if _, ok := publicid.KindOf(fields.Get(j)); ok {
						annotated[string(fields.Get(j).Name())] = true
					}
				}
				walk(ms.Get(i).Messages())
			}
		}
		walk(fd.Messages())
		return true
	})
	checked := 0
	fset := token.NewFileSet()
	err := filepath.WalkDir("..", func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() && (d.Name() == "gen" || d.Name() == "testdata" || strings.HasPrefix(d.Name(), ".")) && path != ".." {
			return filepath.SkipDir
		}
		if d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		file, err := parser.ParseFile(fset, path, nil, 0)
		if err != nil {
			return err
		}
		ast.Inspect(file, func(node ast.Node) bool {
			call, ok := node.(*ast.CallExpr)
			if !ok || len(call.Args) < 2 {
				return true
			}
			var name string
			switch fn := call.Fun.(type) {
			case *ast.SelectorExpr:
				if pkg, ok := fn.X.(*ast.Ident); ok && pkg.Name == "codecs" {
					name = fn.Sel.Name
				}
			case *ast.Ident:
				if file.Name.Name == "codecs" {
					name = fn.Name
				}
			}
			if !publicIDFieldFuncs[name] {
				return true
			}
			lit, ok := call.Args[1].(*ast.BasicLit)
			if !ok {
				return true // the functions' own forwarding of a name
			}
			field, _ := strconv.Unquote(lit.Value)
			if !annotated[field] {
				t.Errorf("%s: %s names %q, which no message marks as a public ID field", fset.Position(call.Pos()), name, field)
			}
			checked++
			return true
		})
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if checked < 100 {
		t.Fatalf("checked %d field names; the SDK names more", checked)
	}
}
