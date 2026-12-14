package services

import (
	"context"
	stderrors "errors"
	"strings"
	"testing"

	"google.golang.org/protobuf/proto"

	"github.com/Fabric-Labs/polyester-sdk-go/errors"
	lifecyclev1 "github.com/Fabric-Labs/polyester-sdk-go/gen/chain/lifecycle/v1"
)

// txLookupCalls looks a transaction up through each transaction lookup with a
// lookup kind, returning the request it sent (nil when it sent none) and its
// error.
func txLookupCalls() map[string]func(t *testing.T, kind string) (proto.Message, error) {
	txHash := "0x" + strings.Repeat("ab", 32)
	sent := func(captures chan proto.Message) proto.Message {
		select {
		case msg := <-captures:
			return msg
		default:
			return nil
		}
	}
	return map[string]func(t *testing.T, kind string) (proto.Message, error){
		"ListFlowsByTx": func(t *testing.T, kind string) (proto.Message, error) {
			factory, captures := scopeCaptureFactory(t)
			_, err := NewLifecycleService(factory, nil, nil).ListFlowsByTx(context.Background(), txHash, kind, 50, nil)
			return sent(captures), err
		},
		"GetFlowByTx": func(t *testing.T, kind string) (proto.Message, error) {
			factory, captures := scopeCaptureFactory(t)
			_, err := NewLifecycleService(factory, nil, nil).GetFlowByTx(context.Background(), txHash, kind, 50)
			return sent(captures), err
		},
	}
}

// A lookup kind other than "source" or "any" is refused before sending, never
// read as the wider "any" search. The kind is a required argument, so "" is a
// value like any other, not an omitted option.
func TestTxLookupsRefuseAKindThatIsNotSourceOrAny(t *testing.T) {
	for name, call := range txLookupCalls() {
		for _, kind := range []string{
			"soruce", "source ", " any", "", " ", "destination", "nonsense",
			"unspecified", "TX_UNSPECIFIED", "TX_SOURCE", "TX_ANY", "SOURCE", "Any", "tx-source",
		} {
			msg, err := call(t, kind)
			if msg != nil {
				t.Errorf("%s(%q) sent %v", name, kind, msg)
			}
			var validation *errors.ValidationError
			if !stderrors.As(err, &validation) || validation.Msg != "lookup_kind must be 'source' or 'any'" {
				t.Errorf("%s(%q) = %v, want the lookup_kind refusal", name, kind, err)
			}
		}
	}
}

func TestTxLookupsSendSourceOrAny(t *testing.T) {
	for name, call := range txLookupCalls() {
		for kind, want := range map[string]lifecyclev1.TxLookupKind{
			"source": lifecyclev1.TxLookupKind_TX_SOURCE,
			"any":    lifecyclev1.TxLookupKind_TX_ANY,
		} {
			msg, _ := call(t, kind)
			if msg == nil {
				t.Errorf("%s(%q) sent nothing", name, kind)
				continue
			}
			m := msg.ProtoReflect()
			got := m.Get(m.Descriptor().Fields().ByName("lookup_kind")).Enum()
			if lifecyclev1.TxLookupKind(got) != want {
				t.Errorf("%s(%q) sent lookup_kind %v, want %v", name, kind, got, want)
			}
		}
	}
}
