package services

import (
	"context"
	stderrors "errors"
	"math"
	"reflect"
	"strings"
	"testing"

	sdkerrors "github.com/Fabric-Labs/polyester-sdk-go/errors"
	ledger "github.com/Fabric-Labs/polyester-sdk-go/gen/ledger/read/v1"
)

// The API's ledger read service validates a transfer listing first, its
// message rule and then its fields in declaration order (limit, transfer_code,
// page_token last), and its handler then checks the time bounds (ts_min_us
// before ts_max_us) before it authorises the sub-account. ListWith refuses a
// request with several mistakes for the first one the API meets: a page token
// over 512 characters at its schema rank, and a bound above the API's maximum
// before a sub-account of 0.
func TestTransfersListWithRefusesInTheOrderTheAPIChecks(t *testing.T) {
	ptr := func(v int64) *int64 { return &v }
	str := func(v string) *string { return &v }
	const maxUs = math.MaxInt64 / 1_000 // 9223372036854775
	bound := func(field, value string) string {
		return field + "=" + value + " is outside the supported range 0 to 9223372036854775 Unix microseconds (through 2262-04-11T23:47:16.854775Z)"
	}
	const (
		tokenMsg = "page_token must be at most 512 characters"
		subMsg   = "sub_account_id must be a non-zero \"acc_\" public ID"
		rangeMsg = "until must not be before since"
	)
	tokenRule := []sdkerrors.FieldViolation{{FieldPath: "page_token", RuleID: "string.max_len", Message: "must be at most 512 characters"}}
	rangeRule := []sdkerrors.FieldViolation{{FieldPath: "", RuleID: "list_transfers.timestamp_range_valid", Message: "ts_max_us must be >= ts_min_us when both are set"}}
	long := strings.Repeat("t", 513)
	sub0 := str("acc_1")
	for _, tc := range []struct {
		name       string
		params     ListTransfersParams
		msg        string
		violations []sdkerrors.FieldViolation
	}{
		// A bound above the maximum, with a sub-account of 0: the handler
		// refuses the bound, with its own message and no code.
		{name: "since above the maximum and a sub-account of 0", params: ListTransfersParams{Since: ptr(maxUs + 1), SubAccountID: sub0}, msg: bound("ts_min_us", "9223372036854776")},
		{name: "until above the maximum and a sub-account of 0", params: ListTransfersParams{Until: ptr(maxUs + 1), SubAccountID: sub0}, msg: bound("ts_max_us", "9223372036854776")},
		{name: "the largest until and a sub-account of 0", params: ListTransfersParams{Until: ptr(math.MaxInt64), SubAccountID: sub0}, msg: bound("ts_max_us", "9223372036854775807")},
		{name: "both bounds above the maximum and a sub-account of 0", params: ListTransfersParams{Since: ptr(maxUs + 1), Until: ptr(math.MaxInt64), SubAccountID: sub0}, msg: bound("ts_min_us", "9223372036854776")},
		{name: "since above the maximum, until 0 and a sub-account of 0", params: ListTransfersParams{Since: ptr(math.MaxInt64), Until: ptr(0), SubAccountID: sub0}, msg: bound("ts_min_us", "9223372036854775807")},
		{name: "bounds at the maximum and a sub-account of 0", params: ListTransfersParams{Since: ptr(maxUs), Until: ptr(maxUs), SubAccountID: sub0}, msg: subMsg},
		// Request validation comes before the handler's bound check.
		{name: "until before since above the maximum and a sub-account of 0", params: ListTransfersParams{Since: ptr(maxUs + 2), Until: ptr(maxUs + 1), SubAccountID: sub0}, msg: rangeMsg, violations: rangeRule},
		{name: "a limit over the maximum, since above it and a sub-account of 0", params: ListTransfersParams{Limit: 1001, Since: ptr(maxUs + 1), SubAccountID: sub0}, msg: "limit 1001 exceeds 1000"},
		{name: "a long page token, since above the maximum and a sub-account of 0", params: ListTransfersParams{PageToken: long, Since: ptr(maxUs + 1), SubAccountID: sub0}, msg: tokenMsg, violations: tokenRule},
		// A page token over 512 characters: the schema's rule on page_token,
		// counted in characters.
		{name: "a page token of 513 characters", params: ListTransfersParams{PageToken: long}, msg: tokenMsg, violations: tokenRule},
		{name: "a page token of 513 two-byte characters", params: ListTransfersParams{PageToken: strings.Repeat("é", 513)}, msg: tokenMsg, violations: tokenRule},
		{name: "a page token of 5000 characters", params: ListTransfersParams{PageToken: strings.Repeat("t", 5000)}, msg: tokenMsg, violations: tokenRule},
		{name: "a long page token and a sub-account of 0", params: ListTransfersParams{PageToken: long, SubAccountID: sub0}, msg: tokenMsg, violations: tokenRule},
		{name: "a long page token and an account of sub-account 0", params: ListTransfersParams{PageToken: long, Account: "acc_1"}, msg: tokenMsg, violations: tokenRule},
		{name: "a long page token and an account dict of sub-account 0", params: ListTransfersParams{PageToken: long, Account: map[string]string{"subaccountId": "acc_1"}}, msg: tokenMsg, violations: tokenRule},
		{name: "since above the maximum and an account of sub-account 0", params: ListTransfersParams{Since: ptr(maxUs + 1), Account: "acc_1"}, msg: bound("ts_min_us", "9223372036854776")},
		// What comes before page_token: what the request can't carry, the
		// message rule, and the limit (field 2).
		{name: "a long page token and a limit over the maximum", params: ListTransfersParams{PageToken: long, Limit: 1001}, msg: "limit 1001 exceeds 1000"},
		{name: "a long page token and a transfer code outside int32", params: ListTransfersParams{PageToken: long, TransferCode: -1}, msg: "transfer_code must be a ledger.v1.TransferCode value, or 0 for every reason"},
		{name: "a long page token and a sub-account that is no public ID", params: ListTransfersParams{PageToken: long, SubAccountID: str("acc_not-an-id")}, msg: "sub_account_id must be a \"acc_\" public ID in canonical base58, as the API writes it (no spaces, no leading 1)"},
		{name: "a long page token and a negative since", params: ListTransfersParams{PageToken: long, Since: ptr(-1)}, msg: "since must be non-negative (UTC epoch microseconds)"},
		{name: "a long page token and until before since", params: ListTransfersParams{PageToken: long, Since: ptr(2), Until: ptr(1)}, msg: rangeMsg, violations: rangeRule},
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
		var wantMetadata map[string]string
		if tc.violations != nil {
			wantMetadata = sdkerrors.ViolationMetadata(tc.violations)
		}
		if !reflect.DeepEqual(validation.Metadata, wantMetadata) {
			t.Errorf("%s: Metadata = %v, want %v", tc.name, validation.Metadata, wantMetadata)
		}
		if len(h.calls) != 0 {
			t.Errorf("%s: calls = %d, want none", tc.name, len(h.calls))
		}
	}
}

// A bound above the maximum without a sub-account of 0 is sent as given, for
// the API to refuse, and a page token of up to 512 characters is sent.
func TestTransfersListWithSendsWhatTheAPIChecksItself(t *testing.T) {
	ptr := func(v int64) *int64 { return &v }
	for _, tc := range []struct {
		name   string
		params ListTransfersParams
	}{
		{name: "bounds above the maximum", params: ListTransfersParams{Since: ptr(math.MaxInt64/1_000 + 1), Until: ptr(math.MaxInt64)}},
		{name: "an empty page token", params: ListTransfersParams{}},
		{name: "a page token of 512 characters", params: ListTransfersParams{PageToken: strings.Repeat("t", 512)}},
		{name: "a page token of 512 two-byte characters", params: ListTransfersParams{PageToken: strings.Repeat("é", 512)}},
	} {
		h := &readPreservationHandler{}
		factory, _ := newReadPreservationServices(t, h, "binary")
		service := NewTransfersService(factory, nil, nil, nil)
		if _, err := service.ListWith(context.Background(), tc.params); err != nil {
			t.Errorf("%s: %v", tc.name, err)
			continue
		}
		if len(h.calls) != 1 {
			t.Errorf("%s: calls = %d, want 1", tc.name, len(h.calls))
			continue
		}
		req := h.calls[0].(*ledger.ListTransfersRequest)
		var wantMin uint64
		if tc.params.Since != nil {
			wantMin = uint64(*tc.params.Since)
		}
		var wantMax *uint64
		if tc.params.Until != nil {
			wantMax = new(uint64(*tc.params.Until))
		}
		if req.GetPageToken() != tc.params.PageToken || req.GetTsMinUs() != wantMin || !reflect.DeepEqual(req.TsMaxUs, wantMax) {
			t.Errorf("%s: sent page_token of %d characters, ts_min_us=%d, ts_max_us=%v", tc.name, len([]rune(req.GetPageToken())), req.GetTsMinUs(), req.TsMaxUs)
		}
	}
}
