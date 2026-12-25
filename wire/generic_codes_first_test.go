package wire

import (
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"

	"buf.build/gen/go/bufbuild/protovalidate/protocolbuffers/go/buf/validate"
	"connectrpc.com/connect"
	sdkerrors "github.com/Fabric-Labs/polyester-sdk-go/errors"
	aiv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/ai/v1"
	alertsv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/alerts/v1"
	authv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/auth/v1"
	withdrawv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/chain/withdraw/v1"
	claimsv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/claims/v1"
	orderv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/orders/v1"
	polyesterapiv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/polyester/api/v1"
	ratelimitv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/polyester/ratelimit/v1"
	strategiesv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/strategies/v1"
	swapv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/swap/v1"
	transferv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/transfer/v1"
	"google.golang.org/protobuf/proto"
)

// The generic set is exactly this: a code joins or leaves it here and in the
// documentation together. The triggers service answers with orders details.
func TestTheGenericSetIsTheDocumentedOne(t *testing.T) {
	want := map[string][]string{
		ordersPackage: {"INTERNAL_ERROR", "UNAVAILABLE", "UPSTREAM_ERROR"},
		withdrawPackage: {
			"ACCOUNT_SHARD_UNAVAILABLE", "CAPITAL_VIEW_UNAVAILABLE", "CONFLICT", "DESTINATION_VALIDATION_UNAVAILABLE",
			"FEE_UNAVAILABLE", "FUNDS_LOCK_CONFLICT", "INTERNAL_ERROR", "SERVICE_UNAVAILABLE", "STEP_UP_UNAVAILABLE",
			"SUPPLY_UNAVAILABLE", "WITHDRAWAL_UNRESOLVED",
		},
		transferPackage: {
			"ACCOUNT_SHARD_UNAVAILABLE", "CAPITAL_VIEW_UNAVAILABLE", "FUNDS_LOCK_CONFLICT", "INTERNAL_ERROR", "SERVICE_UNAVAILABLE", "STEP_UP_UNAVAILABLE",
		},
		claimsPackage:     {"INTERNAL_ERROR"},
		swapPackage:       {"REQUEST_DEADLINE_EXCEEDED", "SERVICE_UNAVAILABLE"},
		aiPackage:         {"SERVICE_UNAVAILABLE"},
		strategiesPackage: {"SERVICE_UNAVAILABLE"},
		alertsPackage:     {"SERVICE_UNAVAILABLE"},
	}
	got := map[string][]string{}
	for pkg, codes := range genericOutcomeUnknownCodes {
		got[pkg] = slices.Sorted(maps.Keys(codes))
	}
	if !maps.EqualFunc(got, want, slices.Equal[[]string]) {
		t.Fatalf("generic set = %v, want %v", got, want)
	}
}

// genericDetail builds the typed detail with which pkg's service answers the
// generic code name, and the code the mapped error carries.
func genericDetail(t *testing.T, pkg, name string) (proto.Message, string) {
	t.Helper()
	prefixed := "ERROR_CODE_" + name
	var (
		detail proto.Message
		code   string
		number int32
	)
	switch pkg {
	case ordersPackage:
		number, code = orderv1.ErrorCode_value[prefixed], prefixed
		detail = &orderv1.ErrorDetail{Code: orderv1.ErrorCode(number)}
	case withdrawPackage:
		number, code = withdrawv1.ErrorCode_value[prefixed], prefixed
		detail = &withdrawv1.ErrorDetail{Code: withdrawv1.ErrorCode(number)}
	case transferPackage:
		number, code = transferv1.ErrorCode_value[prefixed], prefixed
		detail = &transferv1.ErrorDetail{Code: transferv1.ErrorCode(number)}
	case claimsPackage:
		number, code = claimsv1.ErrorCode_value[prefixed], prefixed
		detail = &claimsv1.ErrorDetail{Code: claimsv1.ErrorCode(number)}
	case swapPackage:
		number, code = swapv1.ErrorCode_value[name], name
		detail = &swapv1.ErrorDetail{Code: swapv1.ErrorCode(number)}
	case aiPackage:
		number, code = aiv1.ErrorCode_value[name], name
		detail = &aiv1.ErrorDetail{Code: aiv1.ErrorCode(number)}
	case strategiesPackage:
		number, code = strategiesv1.ErrorCode_value[name], name
		detail = &strategiesv1.ErrorDetail{Code: strategiesv1.ErrorCode(number)}
	case alertsPackage:
		number, code = alertsv1.ErrorCode_value[name], name
		detail = &alertsv1.ErrorDetail{Code: alertsv1.ErrorCode(number)}
	default:
		t.Fatalf("no detail for package %s", pkg)
	}
	if number == 0 {
		t.Fatalf("%s does not define %s", pkg, name)
	}
	return detail, code
}

// everyConnectCode is every ConnectRPC code an answer can carry.
func everyConnectCode() []connect.Code {
	codes := make([]connect.Code, 0, 16)
	for code := connect.CodeCanceled; code <= connect.CodeUnauthenticated; code++ {
		codes = append(codes, code)
	}
	return codes
}

// A shortcut is something else in the answer that, alone, decides how it
// reads: a backoff hint, field violations, or another detail that maps to a
// refusal on its own.
type shortcut struct {
	name string
	// details returns the answer's details, in order, around the generic one.
	details func(generic proto.Message) []proto.Message
}

func rateLimitHint() *ratelimitv1.RateLimitDetail {
	retryAfterMs := uint64(1500)
	return &ratelimitv1.RateLimitDetail{Reason: ratelimitv1.FailureReason(1), RetryAfterMs: &retryAfterMs}
}

func requestViolations() *validate.Violations {
	rule, message := "required", "price is required"
	return &validate.Violations{Violations: []*validate.Violation{{RuleId: &rule, Message: &message}}}
}

// shortcutsAround lists every shortcut for a generic detail: alone, then
// with each companion before and after it. An orders detail can also carry
// its hint and its violations itself.
func shortcutsAround(generic proto.Message) []shortcut {
	out := []shortcut{{"alone", func(g proto.Message) []proto.Message { return []proto.Message{g} }}}
	if _, ok := generic.(*orderv1.ErrorDetail); ok {
		for _, embedded := range []struct {
			name             string
			hint, violations bool
		}{{"its own rate_limit", true, false}, {"its own violations", false, true}, {"its own rate_limit and violations", true, true}} {
			out = append(out, shortcut{embedded.name, func(g proto.Message) []proto.Message {
				order := proto.Clone(g).(*orderv1.ErrorDetail)
				if embedded.hint {
					order.RateLimit = rateLimitHint()
				}
				if embedded.violations {
					order.Violations = []*orderv1.FieldViolation{{FieldPath: "price", RuleId: "required", Message: "price is required"}}
				}
				return []proto.Message{order}
			}})
		}
	}
	companions := []struct {
		name    string
		details []proto.Message
	}{
		{"a rate_limit detail", []proto.Message{rateLimitHint()}},
		{"request violations", []proto.Message{requestViolations()}},
		{"a rate_limit detail and request violations", []proto.Message{rateLimitHint(), requestViolations()}},
		{"a refused API key", []proto.Message{&authv1.AuthErrorDetail{Code: authv1.AuthErrorCode_AUTH_SIGNATURE_INVALID}}},
		{"replay capacity", []proto.Message{&authv1.AuthErrorDetail{Code: authv1.AuthErrorCode_AUTH_REPLAY_CAPACITY_EXHAUSTED}}},
		{"a timestamp skew", []proto.Message{&authv1.AuthErrorDetail{Code: authv1.AuthErrorCode_AUTH_TIMESTAMP_SKEW}}},
		{"a size refusal", []proto.Message{&polyesterapiv1.RequestErrorDetail{Code: polyesterapiv1.RequestErrorCode_REQUEST_TOO_LARGE, LimitBytes: 1024}}},
		{"an orders rate refusal", []proto.Message{&orderv1.ErrorDetail{Code: orderv1.ErrorCode_ERROR_CODE_RATE_LIMIT_EXCEEDED}}},
		{"a final order code", []proto.Message{&orderv1.ErrorDetail{Code: orderv1.ErrorCode_ERROR_CODE_ORDER_SEQUENCE_EXHAUSTED}}},
		{"an orders admission refusal", []proto.Message{&orderv1.ErrorDetail{Code: orderv1.ErrorCode_ERROR_CODE_FEE_SCHEDULE_UNAVAILABLE}}},
		{"a withdraw rate refusal", []proto.Message{&withdrawv1.ErrorDetail{Code: withdrawv1.ErrorCode_ERROR_CODE_RATE_LIMIT_EXCEEDED}}},
		{"a claims retry-later refusal", []proto.Message{&claimsv1.ErrorDetail{Code: claimsv1.ErrorCode_ERROR_CODE_CLAIM_TEMPORARILY_UNAVAILABLE}}},
	}
	for _, companion := range companions {
		out = append(out,
			shortcut{companion.name + " first", func(g proto.Message) []proto.Message { return append(slices.Clone(companion.details), g) }},
			shortcut{companion.name + " after", func(g proto.Message) []proto.Message { return append([]proto.Message{g}, companion.details...) }},
		)
	}
	return out
}

// The generic set, as a class. A generic code in a typed detail of its own service is an
// unknown outcome and never retryable, whatever else the answer carries:
// under every ConnectRPC code, with or without a rate_limit hint, field
// violations, a Retry-After header, another detail that alone would read as
// a refusal, before or after it, and whatever the message names.
func TestGenericCodeIsAnUnknownOutcomeBeforeEveryShortcut(t *testing.T) {
	messages := []string{"refused", "", "TIMESTAMP_SKEW", "RATE_LIMIT_EXCEEDED", "ERROR_CODE_FEE_SCHEDULE_UNAVAILABLE", "ERROR_CODE_ACCOUNT_ROUTING_INVALID", "404 page not found"}
	for pkg, names := range genericOutcomeUnknownCodes {
		for name := range names {
			t.Run(pkg+"/"+name, func(t *testing.T) {
				generic, wantCode := genericDetail(t, pkg, name)
				cases, failures := 0, 0
				for _, status := range everyConnectCode() {
					for _, sc := range shortcutsAround(generic) {
						for _, message := range messages {
							for _, retryAfter := range []string{"", "2"} {
								cases++
								connectErr := connect.NewError(status, errors.New(message))
								for _, detail := range sc.details(generic) {
									encoded, err := connect.NewErrorDetail(detail)
									if err != nil {
										t.Fatal(err)
									}
									connectErr.AddDetail(encoded)
								}
								if retryAfter != "" {
									connectErr.Meta().Set("Retry-After", retryAfter)
								}
								mapped := MapConnectError(connectErr)
								var server *sdkerrors.ServerError
								if errors.As(mapped, &server) && server.OutcomeUnknown && server.Code == wantCode &&
									sdkerrors.MutationOutcomeUnknown(mapped) && !sdkerrors.IsRetryable(mapped) {
									continue
								}
								failures++
								if failures <= 6 {
									t.Errorf("%s, %s, message %q, Retry-After %q: %T code %q unknown=%v retryable=%v, want an unknown-outcome *errors.ServerError carrying %s",
										status, sc.name, message, retryAfter, mapped, typedCode(mapped),
										sdkerrors.MutationOutcomeUnknown(mapped), sdkerrors.IsRetryable(mapped), wantCode)
								}
							}
						}
					}
				}
				if failures > 0 {
					t.Errorf("%d of %d answers did not read as an unknown outcome", failures, cases)
				}
			})
		}
	}
}

// An explicit _OUTCOME_UNKNOWN code is read before the generic set and before
// every shortcut too: an orders or claims detail naming one, or a message
// that is only such a code, is an unknown outcome that keeps that code,
// wherever it sits among the details.
func TestExplicitOutcomeUnknownCodeIsReadBeforeEveryShortcut(t *testing.T) {
	explicit := []struct {
		detail proto.Message
		code   string
	}{
		{&orderv1.ErrorDetail{Code: orderv1.ErrorCode_ERROR_CODE_ORDER_CREATE_OUTCOME_UNKNOWN}, "ERROR_CODE_ORDER_CREATE_OUTCOME_UNKNOWN"},
		{&claimsv1.ErrorDetail{Code: claimsv1.ErrorCode_ERROR_CODE_CLAIM_OUTCOME_UNKNOWN, ClaimId: "claim-1"}, "ERROR_CODE_CLAIM_OUTCOME_UNKNOWN"},
	}
	for _, tc := range explicit {
		for _, status := range everyConnectCode() {
			for _, sc := range shortcutsAround(tc.detail) {
				connectErr := connect.NewError(status, errors.New("refused"))
				for _, detail := range sc.details(tc.detail) {
					encoded, err := connect.NewErrorDetail(detail)
					if err != nil {
						t.Fatal(err)
					}
					connectErr.AddDetail(encoded)
				}
				mapped := MapConnectError(connectErr)
				var api *sdkerrors.APIError
				if !errors.As(mapped, &api) || api.Code != tc.code || !sdkerrors.MutationOutcomeUnknown(mapped) || sdkerrors.IsRetryable(mapped) {
					t.Fatalf("%s under %s, %s: %T %+v", tc.code, status, sc.name, mapped, mapped)
				}
				if claim, ok := tc.detail.(*claimsv1.ErrorDetail); ok && api.ClaimID != claim.GetClaimId() {
					t.Fatalf("%s under %s, %s: claim %q", tc.code, status, sc.name, api.ClaimID)
				}
			}
		}
	}
	// A message that is only the code, beside a generic detail: the explicit
	// code is kept.
	generic, _ := genericDetail(t, ordersPackage, "UPSTREAM_ERROR")
	connectErr := connect.NewError(connect.CodeUnavailable, errors.New("ORDER_CANCEL_OUTCOME_UNKNOWN"))
	encoded, err := connect.NewErrorDetail(generic)
	if err != nil {
		t.Fatal(err)
	}
	connectErr.AddDetail(encoded)
	mapped := MapConnectError(connectErr)
	var api *sdkerrors.APIError
	if !errors.As(mapped, &api) || api.Code != "ERROR_CODE_ORDER_CANCEL_OUTCOME_UNKNOWN" || !sdkerrors.MutationOutcomeUnknown(mapped) || sdkerrors.IsRetryable(mapped) {
		t.Fatalf("%T %+v", mapped, mapped)
	}
}

// A generic name is generic only from the services of the generic set: the
// same name in another service's detail keeps that service's reading.
func TestGenericNameFromAnotherServiceIsNotGeneric(t *testing.T) {
	for _, tc := range []struct {
		pkg, name string
		generic   bool
	}{
		{ledgerPackage, "UPSTREAM_ERROR", false},
		{claimsPackage, "SERVICE_UNAVAILABLE", false},
		{notificationsPackage, "SERVICE_UNAVAILABLE", false},
		{marketOverviewPackage, "UPSTREAM_ERROR", false},
		{marketOverviewPackage, "UNAVAILABLE", false},
		{authPackage, "INTERNAL_ERROR", false},
		{ordersPackage, "ERROR_CODE_UPSTREAM_ERROR", true},
		{withdrawPackage, "SERVICE_UNAVAILABLE", true},
		{withdrawPackage, "ERROR_CODE_CONFLICT", true},
		{withdrawPackage, "FUNDS_LOCK_CONFLICT", true},
		{withdrawPackage, "WITHDRAWAL_UNRESOLVED", true},
		{withdrawPackage, "WITHDRAWAL_NOT_ACCEPTED", false},
		{withdrawPackage, "WITHDRAWAL_CAPACITY_EXCEEDED", false},
		{withdrawPackage, "IDEMPOTENCY_CONFLICT", false},
		{transferPackage, "CONFLICT", false},
		{transferPackage, "FUNDS_LOCK_CONFLICT", true},
		{transferPackage, "ACCOUNT_SHARD_UNAVAILABLE", true},
		{transferPackage, "CAPITAL_VIEW_UNAVAILABLE", true},
		{transferPackage, "ERROR_CODE_STEP_UP_UNAVAILABLE", true},
		{transferPackage, "BATCH_OUTCOME_UNAVAILABLE", false},
		{transferPackage, "IDEMPOTENCY_KEY_ABANDONED", false},
		{ordersPackage, "CAPITAL_VIEW_UNAVAILABLE", false},
		{alertsPackage, "SERVICE_UNAVAILABLE", true},
	} {
		if got := ClassifyCode(tc.pkg, tc.name, connect.CodeFailedPrecondition) == CodeOutcomeUnknown; got != tc.generic {
			t.Fatalf("%s %s generic = %v, want %v", tc.pkg, tc.name, got, tc.generic)
		}
	}
}

// Claims ERROR_CODE_CONFLICT ("Retry the request.") is retryable only
// answered aborted, its own status. Under any other ConnectRPC code it is
// not retryable.
func TestClaimsConflictIsRetryableOnlyAnsweredAborted(t *testing.T) {
	detail := &claimsv1.ErrorDetail{Code: claimsv1.ErrorCode_ERROR_CODE_CONFLICT}
	for _, status := range everyConnectCode() {
		t.Run(status.String(), func(t *testing.T) {
			err := mappedWithDetail(t, status, detail)
			if got, want := sdkerrors.IsRetryable(err), status == connect.CodeAborted; got != want {
				t.Fatalf("%T %+v: retryable=%v, want %v", err, err, got, want)
			}
			if typedCode(err) != "ERROR_CODE_CONFLICT" {
				t.Fatalf("%T %+v: code %q", err, err, typedCode(err))
			}
			if status == connect.CodeAborted {
				var api *sdkerrors.APIError
				if !errors.As(err, &api) || !api.Retryable || sdkerrors.MutationOutcomeUnknown(err) {
					t.Fatalf("%T %+v", err, err)
				}
			}
		})
	}
	// The same name from withdraw is never retryable.
	for _, other := range []proto.Message{
		&withdrawv1.ErrorDetail{Code: withdrawv1.ErrorCode_ERROR_CODE_CONFLICT},
	} {
		for _, status := range everyConnectCode() {
			if err := mappedWithDetail(t, status, other); sdkerrors.IsRetryable(err) {
				t.Fatalf("%s: %T %+v is retryable", fmt.Sprintf("%T under %s", other, status), err, err)
			}
		}
	}
}

// The five final order codes are the orders service's refusal, not
// retryable, under every ConnectRPC code, whatever else the answer carries:
// a rate_limit hint, field violations, a Retry-After header or another
// detail, before or after it. Only an unknown outcome is read before one.
func TestFinalOrderCodeIsARefusalUnderEveryStatus(t *testing.T) {
	for _, final := range []orderv1.ErrorCode{
		orderv1.ErrorCode_ERROR_CODE_ORDER_SEQUENCE_EXHAUSTED, orderv1.ErrorCode_ERROR_CODE_TRIGGER_FIRE_LIMIT_REACHED,
		orderv1.ErrorCode_ERROR_CODE_QUICKSWAP_CAPACITY_REACHED, orderv1.ErrorCode_ERROR_CODE_ACCOUNT_RESERVATION_LIMIT_REACHED,
		orderv1.ErrorCode_ERROR_CODE_TRIGGER_LIMIT_EXCEEDED,
	} {
		if !IsFinalOrderCode(ordersPackage, final.String()) || IsFinalOrderCode(withdrawPackage, final.String()) {
			t.Fatalf("%s: final only from the orders service", final)
		}
		detail := &orderv1.ErrorDetail{Code: final}
		for _, status := range everyConnectCode() {
			for _, sc := range shortcutsAround(detail) {
				if strings.HasPrefix(sc.name, "a final order code") {
					// Two final codes: the first one sent is kept.
					continue
				}
				for _, retryAfter := range []string{"", "2"} {
					connectErr := connect.NewError(status, errors.New("refused"))
					for _, part := range sc.details(detail) {
						encoded, err := connect.NewErrorDetail(part)
						if err != nil {
							t.Fatal(err)
						}
						connectErr.AddDetail(encoded)
					}
					if retryAfter != "" {
						connectErr.Meta().Set("Retry-After", retryAfter)
					}
					mapped := MapConnectError(connectErr)
					var api *sdkerrors.APIError
					if !errors.As(mapped, &api) || api.Code != final.String() || api.Retryable ||
						sdkerrors.MutationOutcomeUnknown(mapped) || sdkerrors.IsRetryable(mapped) {
						t.Fatalf("%s under %s, %s, Retry-After %q: %T %+v", final, status, sc.name, retryAfter, mapped, mapped)
					}
				}
			}
		}
		// An unknown outcome beside it is read first: the generic set, and
		// an explicit code.
		for _, first := range []proto.Message{
			&orderv1.ErrorDetail{Code: orderv1.ErrorCode_ERROR_CODE_UPSTREAM_ERROR},
			&orderv1.ErrorDetail{Code: orderv1.ErrorCode_ERROR_CODE_ORDER_CREATE_OUTCOME_UNKNOWN},
		} {
			for _, details := range [][]proto.Message{{first, detail}, {detail, first}} {
				connectErr := connect.NewError(connect.CodeResourceExhausted, errors.New("refused"))
				for _, part := range details {
					encoded, err := connect.NewErrorDetail(part)
					if err != nil {
						t.Fatal(err)
					}
					connectErr.AddDetail(encoded)
				}
				if mapped := MapConnectError(connectErr); !sdkerrors.MutationOutcomeUnknown(mapped) || sdkerrors.IsRetryable(mapped) {
					t.Fatalf("%s beside %v: %T %+v", final, first, mapped, mapped)
				}
			}
		}
	}
}
