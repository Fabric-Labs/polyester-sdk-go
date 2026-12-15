package services

import (
	"context"
	stderrors "errors"
	"math"
	"reflect"
	"testing"

	sdkerrors "github.com/Fabric-Labs/polyester-sdk-go/errors"
	ledger "github.com/Fabric-Labs/polyester-sdk-go/gen/ledger/read/v1"
)

// ListWith sends Until as ts_max_us, exactly as given: the bound is
// inclusive, so neither edge is rounded. An Until of 0 is sent as an explicit
// 0, which the API answers with an empty page, and a nil Until sends no
// upper bound. A page continues with the same Until.
func TestTransfersListWithSendsUntilAsTheUpperBound(t *testing.T) {
	ptr := func(v int64) *int64 { return &v }
	for _, wire := range []string{"binary", "json"} {
		t.Run(wire, func(t *testing.T) {
			for _, tc := range []struct {
				name         string
				since, until *int64
				wantMin      uint64
				wantMax      *uint64
			}{
				{name: "both bounds", since: ptr(1_700_000_000_000_000), until: ptr(1_700_000_086_399_999), wantMin: 1_700_000_000_000_000, wantMax: new(uint64(1_700_000_086_399_999))},
				{name: "one microsecond", since: ptr(1_700_000_000_000_001), until: ptr(1_700_000_000_000_001), wantMin: 1_700_000_000_000_001, wantMax: new(uint64(1_700_000_000_000_001))},
				{name: "until alone", until: ptr(1), wantMax: new(uint64(1))},
				// The largest bound the API accepts: math.MaxInt64 nanoseconds,
				// in whole microseconds.
				{name: "largest accepted bounds", since: ptr(math.MaxInt64 / 1_000), until: ptr(math.MaxInt64 / 1_000), wantMin: math.MaxInt64 / 1_000, wantMax: new(uint64(math.MaxInt64 / 1_000))},
				{name: "until 0 after since", since: ptr(5), until: ptr(0), wantMin: 5, wantMax: new(uint64(0))},
				{name: "no until", since: ptr(5), wantMin: 5},
			} {
				h := &readPreservationHandler{}
				factory, _ := newReadPreservationServices(t, h, wire)
				service := NewTransfersService(factory, nil, nil, nil)
				params := ListTransfersParams{Since: tc.since, Until: tc.until}
				first, err := service.ListWith(context.Background(), params)
				if err != nil {
					t.Fatalf("%s: %v", tc.name, err)
				}
				params.PageToken = first.NextPageToken
				if _, err := service.ListWith(context.Background(), params); err != nil {
					t.Fatalf("%s: second page: %v", tc.name, err)
				}
				if len(h.calls) != 2 {
					t.Fatalf("%s: calls = %d, want 2", tc.name, len(h.calls))
				}
				for i, call := range h.calls {
					req := call.(*ledger.ListTransfersRequest)
					if req.GetTsMinUs() != tc.wantMin || !reflect.DeepEqual(req.TsMaxUs, tc.wantMax) {
						t.Fatalf("%s: call %d sent ts_min_us=%d ts_max_us=%v, want %d and %v", tc.name, i, req.GetTsMinUs(), req.TsMaxUs, tc.wantMin, tc.wantMax)
					}
				}
			}
		})
	}
}

// An Until the API's request schema refuses, or that can't be put on the
// wire, is refused before sending. A negative Until is no UTC epoch
// microsecond and is refused as a negative Since is. An Until before Since
// breaks the request's message rule list_transfers.timestamp_range_valid,
// which names no field, and the API checks it before its fields: before a
// limit above the page maximum. An Until of 0 is no bound for that rule. A
// mistake that can't be put on the wire (a transfer code outside int32, a
// sub-account ID that is no public ID) is refused before any of them; a
// sub-account of 0, which the API refuses in its handler, after them.
func TestTransfersListWithRefusesAnUntilTheAPIRefuses(t *testing.T) {
	ptr := func(v int64) *int64 { return &v }
	const rangeMsg = "until must not be before since"
	// The violation reads as the API's request validation names it.
	rangeRule := []sdkerrors.FieldViolation{{FieldPath: "", RuleID: "list_transfers.timestamp_range_valid", Message: "ts_max_us must be >= ts_min_us when both are set"}}
	const (
		transferCodeMsg = "transfer_code must be a ledger.v1.TransferCode value, or 0 for every reason"
		notAnIDMsg      = "sub_account_id must be a \"acc_\" public ID in canonical base58, as the API writes it (no spaces, no leading 1)"
	)
	str := func(v string) *string { return &v }
	for _, tc := range []struct {
		name       string
		params     ListTransfersParams
		msg        string
		violations []sdkerrors.FieldViolation
	}{
		{name: "negative until", params: ListTransfersParams{Until: ptr(-1)}, msg: "until must be non-negative (UTC epoch microseconds)"},
		{name: "negative until and since after it", params: ListTransfersParams{Since: ptr(10), Until: ptr(-1)}, msg: "until must be non-negative (UTC epoch microseconds)"},
		{name: "until before since", params: ListTransfersParams{Since: ptr(1_700_000_000_000_001), Until: ptr(1_700_000_000_000_000)}, msg: rangeMsg, violations: rangeRule},
		{name: "until before since and a limit over the maximum", params: ListTransfersParams{Since: ptr(2), Until: ptr(1), Limit: 1001}, msg: rangeMsg, violations: rangeRule},
		{name: "until before since and a transfer code outside int32", params: ListTransfersParams{Since: ptr(2), Until: ptr(1), TransferCode: math.MaxInt32 + 1}, msg: transferCodeMsg},
		{name: "until before since and a sub-account that is no public ID", params: ListTransfersParams{Since: ptr(2), Until: ptr(1), SubAccountID: str("acc_not-an-id")}, msg: notAnIDMsg},
		{name: "a limit over the maximum and a transfer code outside int32", params: ListTransfersParams{Limit: 1001, TransferCode: -1}, msg: transferCodeMsg},
		{name: "a negative since and a limit over the maximum", params: ListTransfersParams{Since: ptr(-1), Limit: 1001}, msg: "since must be non-negative (UTC epoch microseconds)"},
		{name: "until before since and a sub-account of 0", params: ListTransfersParams{Since: ptr(2), Until: ptr(1), SubAccountID: str("acc_1")}, msg: rangeMsg, violations: rangeRule},
		{name: "a limit over the maximum and a sub-account of 0", params: ListTransfersParams{Limit: 1001, SubAccountID: str("acc_1")}, msg: "limit 1001 exceeds 1000"},
		{name: "a sub-account of 0", params: ListTransfersParams{SubAccountID: str("acc_1")}, msg: "sub_account_id must be a non-zero \"acc_\" public ID"},
	} {
		h := &readPreservationHandler{}
		factory, _ := newReadPreservationServices(t, h, "binary")
		service := NewTransfersService(factory, nil, nil, nil)
		_, err := service.ListWith(context.Background(), tc.params)
		var validation *sdkerrors.ValidationError
		if !stderrors.As(err, &validation) {
			t.Errorf("%s: err = %v, want a ValidationError", tc.name, err)
			continue
		}
		if validation.Code != "" || validation.Msg != tc.msg || !reflect.DeepEqual(validation.Violations, tc.violations) {
			t.Errorf("%s: (Code, Msg, Violations) = (%q, %q, %+v), want (\"\", %q, %+v)", tc.name, validation.Code, validation.Msg, validation.Violations, tc.msg, tc.violations)
		}
		if tc.violations != nil && !reflect.DeepEqual(validation.Metadata, sdkerrors.ViolationMetadata(tc.violations)) {
			t.Errorf("%s: Metadata = %v, want the violation's", tc.name, validation.Metadata)
		}
		if len(h.calls) != 0 {
			t.Errorf("%s: calls = %d, want none", tc.name, len(h.calls))
		}
	}
}
