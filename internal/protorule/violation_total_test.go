package protorule_test

import (
	"fmt"
	"strings"
	"testing"

	"buf.build/gen/go/bufbuild/protovalidate/protocolbuffers/go/buf/validate"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/reflect/protoregistry"

	// Every descriptor the SDK ships: the root package links all of gen but
	// these three, which are imported here on their own.
	_ "github.com/Fabric-Labs/polyester-sdk-go"
	_ "github.com/Fabric-Labs/polyester-sdk-go/gen/checkpoints/v1"
	_ "github.com/Fabric-Labs/polyester-sdk-go/gen/rewards/v1"
	_ "github.com/Fabric-Labs/polyester-sdk-go/gen/tradews/v1"
	"github.com/Fabric-Labs/polyester-sdk-go/internal/protorule"
)

// ruleNames is every rule name protovalidate defines: "required",
// "message.oneof", and "<kind>.<rule>" for each rule of each kind of field
// rules ("uint32.gt", "enum.not_in", "duration.lt", "repeated.items", ...),
// with a few that name nothing.
func ruleNames() []string {
	names := []string{"required", "message.oneof", "", ".", "unknown", "uint32", "uint32."}
	kinds := (&validate.FieldRules{}).ProtoReflect().Descriptor().Oneofs().ByName("type").Fields()
	for i := range kinds.Len() {
		kind := kinds.Get(i)
		names = append(names, string(kind.Name())+".")
		rules := kind.Message().Fields()
		for j := range rules.Len() {
			names = append(names, string(kind.Name())+"."+string(rules.Get(j).Name()))
		}
	}
	return names
}

// pathsOf is every path Violation reads on desc: the message itself, each
// field, an item of each repeated field, and each oneof.
func pathsOf(desc protoreflect.MessageDescriptor) []string {
	paths := []string{""}
	fields := desc.Fields()
	for i := range fields.Len() {
		field := fields.Get(i)
		paths = append(paths, string(field.Name()))
		if field.IsList() {
			paths = append(paths, string(field.Name())+"[0]")
		}
	}
	oneofs := desc.Oneofs()
	for i := range oneofs.Len() {
		paths = append(paths, string(oneofs.Get(i).Name()))
	}
	// Malformed segments: a closing bracket without its opening one.
	return append(paths, "x]", "]", "x]].y", "[0]")
}

// Violation answers every rule name on every path of every message the SDK
// ships, the rule's kind or not: a rule a field does not have is ok false,
// never a panic. A refusal names a rule of the contract, and the contract
// gains rules a release of the SDK has not seen.
func TestViolationNeverPanics(t *testing.T) {
	rules := ruleNames()
	var messages, calls int
	var panics []string
	protoregistry.GlobalTypes.RangeMessages(func(mt protoreflect.MessageType) bool {
		messages++
		msg := mt.Zero().Interface()
		for _, path := range pathsOf(mt.Descriptor()) {
			for _, rule := range rules {
				calls++
				func() {
					defer func() {
						if r := recover(); r != nil {
							panics = append(panics, fmt.Sprintf("%s %q %q: %v", mt.Descriptor().FullName(), path, rule, r))
						}
					}()
					protorule.Violation(msg, path, rule)
				}()
			}
		}
		return true
	})
	if messages < 1000 {
		t.Fatalf("walked %d messages: the SDK's descriptors are not all registered", messages)
	}
	if len(panics) > 0 {
		shown := panics
		if len(shown) > 10 {
			shown = shown[:10]
		}
		t.Fatalf("%d of %d calls panicked, among them:\n%s", len(panics), calls, strings.Join(shown, "\n"))
	}
	t.Logf("%d messages, %d calls", messages, calls)
}
