package services

import (
	"context"
	stderrors "errors"
	"testing"

	sdkerrors "github.com/Fabric-Labs/polyester-sdk-go/errors"
	"github.com/Fabric-Labs/polyester-sdk-go/transport"
)

// A supplied enum value must name a member. Only a nil pointer (or, for a
// plain string parameter, its zero value "") leaves the field out; an empty,
// blank or unknown supplied value is refused before anything is sent, never
// read as "no filter" or "the server default".
func TestSuppliedEnumValuesThatNameNoMemberAreRefusedBeforeSending(t *testing.T) {
	ctx := context.Background()
	type call func(*transport.Factory) error
	cases := map[string]struct {
		values []string
		call   func(value string) call
	}{
		"AddressBook.ListEntries kind": {
			values: []string{"", " "},
			call: func(v string) call {
				return func(f *transport.Factory) error {
					_, err := NewAddressBookService(f, nil, nil, nil).ListEntries(ctx, nil, nil, &v, 10, nil)
					return err
				}
			},
		},
		"AddressBook.ListTransferCounterparties direction": {
			values: []string{"", " "},
			call: func(v string) call {
				return func(f *transport.Factory) error {
					_, err := NewAddressBookService(f, nil, nil, nil).ListTransferCounterparties(ctx, nil, nil, &v, nil, 10)
					return err
				}
			},
		},
		"AddressBook.ListTransferCounterparties kind": {
			values: []string{"", " "},
			call: func(v string) call {
				return func(f *transport.Factory) error {
					_, err := NewAddressBookService(f, nil, nil, nil).ListTransferCounterparties(ctx, nil, nil, nil, &v, 10)
					return err
				}
			},
		},
		"Triggers.ListEvents eventType": {
			values: []string{"", " ", "fire"},
			call: func(v string) call {
				return func(f *transport.Factory) error {
					_, err := NewTriggersService(f, nil, nil, nil, nil, nil, nil).ListEvents(ctx, nil, "9", nil, 10, &v, nil)
					return err
				}
			},
		},
		"SocialVerification.Start method": {
			values: []string{" ", "dms", "both"},
			call: func(v string) call {
				return func(f *transport.Factory) error {
					_, err := NewSocialVerificationService(f).Start(ctx, "twitter", v, "@alice")
					return err
				}
			},
		},
		"SocialVerification.Start provider": {
			values: []string{"", " ", "twiter"},
			call: func(v string) call {
				return func(f *transport.Factory) error {
					_, err := NewSocialVerificationService(f).Start(ctx, v, "profile", "@alice")
					return err
				}
			},
		},
		"SocialVerification.MarkReady provider": {
			values: []string{"", "twiter"},
			call: func(v string) call {
				return func(f *transport.Factory) error {
					_, err := NewSocialVerificationService(f).MarkReady(ctx, v)
					return err
				}
			},
		},
		"SocialVerification.Get provider": {
			values: []string{"", "twiter"},
			call: func(v string) call {
				return func(f *transport.Factory) error {
					_, err := NewSocialVerificationService(f).Get(ctx, v)
					return err
				}
			},
		},
	}
	for name, tc := range cases {
		for _, value := range tc.values {
			t.Run(name+"="+value, func(t *testing.T) {
				factory, captures := scopeCaptureFactory(t)
				err := tc.call(value)(factory)
				var validation *sdkerrors.ValidationError
				if !stderrors.As(err, &validation) {
					t.Fatalf("err = %v, want *errors.ValidationError", err)
				}
				select {
				case req := <-captures:
					t.Fatalf("sent %v despite a value that names no member", req)
				default:
				}
			})
		}
	}
}

// An order cancel's side narrows it only when it names a side: a supplied
// empty, blank or unknown side is refused, never read as both sides. This
// already holds; the test guards it.
func TestCancelAllSidesThatNameNoSideAreRefusedBeforeSending(t *testing.T) {
	ctx := context.Background()
	for _, value := range []string{"", " ", "both", "0"} {
		side := value
		calls := map[string]func(*transport.Factory) error{
			"Orders.CancelAllWith": func(f *transport.Factory) error {
				_, err := NewOrdersService(f, nil, nil, nil, nil, nil, nil).CancelAllWith(ctx, nil, CancelAllParams{Side: &side, DryRun: true})
				return err
			},
			"Orders.CancelAllAfterWith": func(f *transport.Factory) error {
				_, err := NewOrdersService(f, nil, nil, nil, nil, nil, nil).CancelAllAfterWith(ctx, nil, CancelAllAfterParams{TimeoutSec: 15, Side: &side})
				return err
			},
			"Triggers.CancelAll": func(f *transport.Factory) error {
				_, err := NewTriggersService(f, nil, nil, nil, nil, nil, nil).CancelAll(ctx, nil, CancelAllTriggersParams{Side: &side, DryRun: true})
				return err
			},
		}
		for name, call := range calls {
			t.Run(name+"="+value, func(t *testing.T) {
				factory, captures := scopeCaptureFactory(t)
				err := call(factory)
				var validation *sdkerrors.ValidationError
				if !stderrors.As(err, &validation) || validation.Msg != "side must be buy or sell" {
					t.Fatalf("err = %v, want side must be buy or sell", err)
				}
				select {
				case req := <-captures:
					t.Fatalf("sent %v despite a side that names no side", req)
				default:
				}
			})
		}
	}
}
