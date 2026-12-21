package services

import (
	"context"
	stderrors "errors"
	"strings"
	"testing"
	"time"

	"github.com/Fabric-Labs/polyester-sdk-go/codecs"
	sdkerrors "github.com/Fabric-Labs/polyester-sdk-go/errors"
	"github.com/Fabric-Labs/polyester-sdk-go/models"
	"github.com/Fabric-Labs/polyester-sdk-go/realtime"
	"github.com/Fabric-Labs/polyester-sdk-go/transport"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
)

// The API names an account "acc_" and its base58 public ID (GET /v1/auth/me
// returns accountId so). Every account or sub-account input takes that form,
// and only that form: a bare base58 ID is refused.

func TestResolveAccountIDTakesTheRESTPrefix(t *testing.T) {
	bare := codecs.FormatID(42)
	prefixed := "acc_" + bare
	for name, tc := range map[string]struct{ value, def any }{
		"explicit string":         {prefixed, nil},
		"explicit pointer":        {&prefixed, nil},
		"explicit named string":   {accountIDNamedString(prefixed), nil},
		"default pointer":         {nil, &prefixed},
		"default string":          {nil, prefixed},
		"explicit over a default": {prefixed, stringPtr("acc_" + codecs.FormatID(7))},
	} {
		got, err := ResolveAccountID(tc.value, tc.def)
		if err != nil || got != prefixed {
			t.Errorf("%s: ResolveAccountID = %q, %v; want %q", name, got, err, prefixed)
		}
	}
	for name, tc := range map[string]struct{ value, def any }{
		"bare explicit": {bare, nil},
		"bare default":  {nil, bare},
	} {
		var validation *sdkerrors.ValidationError
		if got, err := ResolveAccountID(tc.value, tc.def); !stderrors.As(err, &validation) || !strings.Contains(err.Error(), "acc_") {
			t.Errorf("%s: ResolveAccountID = %q, %v; want a ValidationError naming acc_", name, got, err)
		}
	}
}

// Every private subscription names the account once, "acc_" and the bare
// ID, whether the account was given with the prefix or configured with it.
func TestAccountSubscribesTakeAPrefixedAccountID(t *testing.T) {
	fake := newFakeCentrifugo(t)
	rt := realtime.NewClient(fake.wsURL, fake.apiURL, accountIDTestCredentials(t), nil, 16)
	t.Cleanup(rt.Close)
	def := "acc_" + codecs.FormatID(7)
	for _, sub := range accountSubscribes(rt, &def) {
		cases := map[string]struct {
			value any
			want  string
		}{
			"explicit": {"acc_" + codecs.FormatID(42), codecs.FormatID(42)},
		}
		// SubscribeOpenFlows takes no default: without an account it is the
		// public feed.
		if sub.name != "Lifecycle.SubscribeOpenFlows" {
			cases["default"] = struct {
				value any
				want  string
			}{nil, codecs.FormatID(7)}
		}
		for name, tc := range cases {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			closeSub, err := sub.call(ctx, tc.value)
			cancel()
			channels, _ := fake.take()
			if err != nil {
				t.Errorf("%s(%s): %v", sub.name, name, err)
				continue
			}
			closeSub()
			want := strings.Replace(sub.template, "%s", tc.want, 1)
			if len(channels) != 1 || channels[0] != want || strings.Contains(channels[0], "acc_acc_") {
				t.Errorf("%s(%s) channels %v; want exactly %q", sub.name, name, channels, want)
			}
		}
	}
	// A configured default in any other spelling is refused before
	// connecting.
	for _, bad := range []string{codecs.FormatID(7), "ACC_" + codecs.FormatID(7), "acc_", "acc_acc_" + codecs.FormatID(7), "acc_" + codecs.FormatID(7) + " "} {
		balances := NewBalancesService(nil, nil, nil, rt, &bad)
		closeSub, err := opened(balances.Subscribe(context.Background(), nil))
		if closeSub != nil {
			closeSub()
		}
		_, requests := fake.take()
		var validation *sdkerrors.ValidationError
		if !stderrors.As(err, &validation) || requests != 0 {
			t.Errorf("default %q: %v after %d requests; want a ValidationError before connecting", bad, err, requests)
		}
	}
}

// onePrefixCapture returns the one request the capture server read, or fails.
func onePrefixCapture(t *testing.T, captures chan proto.Message) protoreflect.Message {
	t.Helper()
	if len(captures) != 1 {
		t.Fatalf("captured %d requests, want one", len(captures))
	}
	return (<-captures).ProtoReflect()
}

func uintField(t *testing.T, msg protoreflect.Message, name string) uint64 {
	t.Helper()
	field := msg.Descriptor().Fields().ByName(protoreflect.Name(name))
	if field == nil {
		t.Fatalf("%s has no field %s", msg.Descriptor().FullName(), name)
	}
	return msg.Get(field).Uint()
}

// A sub-account given or configured as "acc_" and its ID is sent as that
// sub-account, on reads, on orders writes and on handler-checked writes.
func TestConnectCallsTakeAPrefixedSubAccountID(t *testing.T) {
	ctx := context.Background()
	prefixed := func(id uint64) *string { return new("acc_" + codecs.FormatID(id)) }
	for name, tc := range map[string]struct {
		call func(t *testing.T, f *transport.Factory) error
		want map[string]uint64
	}{
		"Balances.List default": {
			call: func(t *testing.T, f *transport.Factory) error {
				_, err := NewBalancesService(f, nil, prefixed(42), nil, nil).List(ctx, nil, nil)
				return err
			},
			want: map[string]uint64{"subaccount_id": 42},
		},
		"Balances.List explicit": {
			call: func(t *testing.T, f *transport.Factory) error {
				_, err := NewBalancesService(f, nil, nil, nil, nil).List(ctx, nil, prefixed(44))
				return err
			},
			want: map[string]uint64{"subaccount_id": 44},
		},
		"Balances.List account selector": {
			call: func(t *testing.T, f *transport.Factory) error {
				_, err := NewBalancesService(f, nil, nil, nil, nil).List(ctx, *prefixed(44), nil)
				return err
			},
			want: map[string]uint64{"subaccount_id": 44},
		},
		"Orders.Create default": {
			call: func(t *testing.T, f *transport.Factory) error {
				_, err := NewOrdersService(f, auditCatalog(t), prefixed(42), nil, nil, nil, nil).Create(ctx, scopeOrder(nil), nil)
				return err
			},
			want: map[string]uint64{"subaccount_id": 42},
		},
		"Orders.CancelAll default": {
			call: func(t *testing.T, f *transport.Factory) error {
				_, err := NewOrdersService(f, auditCatalog(t), prefixed(42), nil, nil, nil, nil).CancelAll(ctx, nil, nil, nil, nil, false, nil)
				return err
			},
			want: map[string]uint64{"subaccount_id": 42},
		},
		"Withdraw default": {
			call: func(t *testing.T, f *transport.Factory) error {
				deadline := uint64(1000)
				// Session-only: its request is captured without API-key signing.
				_, err := NewWithdrawService(unsignedFactory(f), prefixed(42)).CreateWalletTradingWithdraw(ctx, "to_funding", 7, requestBuilderAmount(), "local", []byte("local"), "0x0000000000000000000000000000000000000001", nil, nil, 0, &deadline, "42", "", 0)
				return err
			},
			want: map[string]uint64{"subaccount_id": 42},
		},
		"InternalTransfers.Create destination account": {
			call: func(t *testing.T, f *transport.Factory) error {
				_, err := NewInternalTransfersService(f, auditCatalog(t), prefixed(42)).Create(ctx, 7, requestBuilderAmount(), "local", nil, nil, prefixed(8), nil, nil, nil)
				return err
			},
			want: map[string]uint64{"subaccount_id": 42, "destination_account_id": 8},
		},
		"InternalTransfers.Create destination sub-account": {
			call: func(t *testing.T, f *transport.Factory) error {
				_, err := NewInternalTransfersService(f, auditCatalog(t), nil).Create(ctx, 7, requestBuilderAmount(), "local", nil, prefixed(43), nil, prefixed(9), nil, nil)
				return err
			},
			want: map[string]uint64{"subaccount_id": 43, "destination_subaccount_id": 9},
		},
		"DailyClaims.Claim": {
			call: func(t *testing.T, f *transport.Factory) error {
				_, err := NewDailyClaimsService(f).Claim(ctx, ClaimDailyRewardParams{SubAccountID: prefixed(44)})
				return err
			},
			want: map[string]uint64{"subaccount_id": 44},
		},
	} {
		t.Run(name, func(t *testing.T) {
			factory, captures := scopeCaptureFactory(t)
			if err := tc.call(t, factory); err == nil {
				t.Fatal("the capture server answers an error; got none")
			}
			msg := onePrefixCapture(t, captures)
			for field, want := range tc.want {
				if got := uintField(t, msg, field); got != want {
					t.Errorf("%s = %d, want %d", field, got, want)
				}
			}
		})
	}
}

// ListAccountActivity reads each listed sub-account as its "acc_" ID.
func TestListAccountActivityTakesPrefixedSubAccountIDs(t *testing.T) {
	factory, captures := scopeCaptureFactory(t)
	service := NewSubAccountsService(factory, nil, nil, nil)
	_, _ = service.ListAccountActivity(context.Background(), models.ListAccountActivityOptions{
		SubAccountIDs: []string{"acc_" + codecs.FormatID(44), "acc_" + codecs.FormatID(45)},
	})
	msg := onePrefixCapture(t, captures)
	list := msg.Get(msg.Descriptor().Fields().ByName("subaccount_ids")).List()
	if list.Len() != 2 || list.Get(0).Uint() != 44 || list.Get(1).Uint() != 45 {
		t.Errorf("subaccount_ids = %v, want [44 45]", list)
	}
}

// A configured sub-account in another spelling, bare included, is refused
// before sending.
func TestConnectCallsRefuseOtherPrefixes(t *testing.T) {
	for _, bad := range []string{codecs.FormatID(42), "ACC_" + codecs.FormatID(42), "acc_", "acc_acc_" + codecs.FormatID(42), " acc_" + codecs.FormatID(42)} {
		factory, captures := scopeCaptureFactory(t)
		_, err := NewBalancesService(factory, nil, &bad, nil, nil).List(context.Background(), nil, nil)
		var validation *sdkerrors.ValidationError
		if !stderrors.As(err, &validation) || len(captures) != 0 {
			t.Errorf("default sub-account %q: %v, %d sent; want a ValidationError before sending", bad, err, len(captures))
		}
		deadline := uint64(1000)
		_, err = NewWithdrawService(factory, &bad).CreateWalletTradingWithdraw(context.Background(), "to_funding", 7, requestBuilderAmount(), "local", []byte("local"), "0x0000000000000000000000000000000000000001", nil, nil, 0, &deadline, "42", "", 0)
		if err == nil || len(captures) != 0 {
			t.Errorf("withdraw with default sub-account %q: %v, %d sent; want a refusal before sending", bad, err, len(captures))
		}
	}
}

// IDs of other kinds are not account IDs: "acc_" before one is refused.
func TestNonAccountIDsRefuseTheAccountPrefix(t *testing.T) {
	factory, captures := scopeCaptureFactory(t)
	ctx := context.Background()
	id := "acc_" + codecs.FormatID(42)
	statements := NewStatementsService(factory, nil, nil)
	policies := NewPoliciesService(factory, nil, nil, nil, nil)
	for name, call := range map[string]func() error{
		"Statements.GetExport":            func() error { _, err := statements.GetExport(ctx, id); return err },
		"Statements.CancelExport":         func() error { _, err := statements.CancelExport(ctx, id); return err },
		"Statements.GetExportDownloadURL": func() error { _, err := statements.GetExportDownloadURL(ctx, id); return err },
		"Policies.GetSubaccountPolicy":    func() error { _, err := policies.GetSubaccountPolicy(ctx, id, nil, nil); return err },
		"Policies.GetAPIPolicy":           func() error { _, err := policies.GetAPIPolicy(ctx, id, nil); return err },
	} {
		var validation *sdkerrors.ValidationError
		if err := call(); !stderrors.As(err, &validation) || len(captures) != 0 {
			t.Errorf("%s(%q) = %v, %d sent; want a ValidationError before sending", name, id, err, len(captures))
		}
	}
}
