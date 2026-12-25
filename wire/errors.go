package wire

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	alertsv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/alerts/v1"
	"io"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"buf.build/gen/go/bufbuild/protovalidate/protocolbuffers/go/buf/validate"
	"connectrpc.com/connect"
	"github.com/Fabric-Labs/polyester-sdk-go/codecs"
	sdkerrors "github.com/Fabric-Labs/polyester-sdk-go/errors"
	authv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/auth/v1"
	withdrawv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/chain/withdraw/v1"
	claimsv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/claims/v1"
	ledgerrdv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/ledger/read/v1"
	marketdatav1 "github.com/Fabric-Labs/polyester-sdk-go/gen/marketdata/v1"
	"github.com/Fabric-Labs/polyester-sdk-go/gen/marketdata/v1/marketdatav1connect"
	orderv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/orders/v1"
	polyesterapiv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/polyester/api/v1"
	ratelimitv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/polyester/ratelimit/v1"
	swapv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/swap/v1"
	transferv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/transfer/v1"
	"github.com/Fabric-Labs/polyester-sdk-go/internal/ordercode"
	"github.com/Fabric-Labs/polyester-sdk-go/internal/redact"
	"github.com/Fabric-Labs/polyester-sdk-go/useragent"
)

var routeNotFoundMessages = map[string]struct{}{
	"not found":          {},
	"404 page not found": {},
	"404 not found":      {},
}

const emptyErrorMessage = "request failed without server error details"

// AnswerError is a ConnectRPC call's error together with what the transport
// recorded, in process, of the answer behind it: its HTTP status, and the
// procedure that was called ("" when not known). Nothing an answer sends, no
// header or trailer, supplies either; MapConnectError reads them from here
// only.
type AnswerError struct {
	Err       error
	Status    int
	Procedure string
}

func (e *AnswerError) Error() string { return e.Err.Error() }
func (e *AnswerError) Unwrap() error { return e.Err }

// answerOf returns the transport's record of the answer behind err, or nil.
func answerOf(err error) *AnswerError {
	var answer *AnswerError
	if errors.As(err, &answer) {
		return answer
	}
	return nil
}

func retryAfterSeconds(connectErr *connect.Error) *float64 {
	return RetryAfterHeaderSeconds(connectErr.Meta())
}

// RetryAfterHeaderSeconds reads the delay an answer asks for, in seconds:
// see errors.RetryAfterHeader.
func RetryAfterHeaderSeconds(header http.Header) *float64 {
	return sdkerrors.RetryAfterHeader(header)
}

func rateLimitDetailFromProto(msg *ratelimitv1.RateLimitDetail) *sdkerrors.RateLimitDetail {
	if msg == nil {
		return nil
	}
	enumName := func(names map[int32]string, raw int32, unknownPrefix string) string {
		if name, ok := names[raw]; ok {
			return name
		}
		return fmt.Sprintf("%s(%d)", unknownPrefix, raw)
	}
	out := &sdkerrors.RateLimitDetail{
		Reason:      enumName(ratelimitv1.FailureReason_name, int32(msg.GetReason()), "UNKNOWN_FAILURE_REASON"),
		OperationID: msg.GetOperationId(),
		PolicyClass: enumName(ratelimitv1.PolicyClass_name, int32(msg.GetPolicyClass()), "UNKNOWN_POLICY_CLASS"),
		Scope:       enumName(ratelimitv1.LimiterScope_name, int32(msg.GetScope()), "UNKNOWN_LIMITER_SCOPE"),
		RefillModel: enumName(ratelimitv1.RefillModel_name, int32(msg.GetRefillModel()), "UNKNOWN_REFILL_MODEL"),
	}
	if msg.Limit != nil {
		v := msg.GetLimit()
		out.Limit = &v
	}
	if msg.Remaining != nil {
		v := msg.GetRemaining()
		out.Remaining = &v
	}
	if msg.RetryAfterMs != nil {
		v := msg.GetRetryAfterMs()
		out.RetryAfterMs = &v
	}
	if msg.PolicyVersion != nil {
		v := msg.GetPolicyVersion()
		out.PolicyVersion = &v
	}
	return out
}

func rateLimitError(msg string, code string, detail *sdkerrors.RateLimitDetail, headerRetry *float64) *sdkerrors.RateLimitError {
	retryAfter := headerRetry
	if seconds := detail.RetryAfterSeconds(); seconds != nil {
		retryAfter = seconds
	}
	return &sdkerrors.RateLimitError{
		Msg:        msg,
		Code:       code,
		RetryAfter: retryAfter,
		Detail:     detail,
	}
}

// MapConnectError converts Connect errors into SDK error types.
//
// Every level of the error it returns is redacted (see redact.Text): an
// answer or a transport error can quote a URL with credentials, such as a
// proxy's, and the SDK error copies its text. Each level keeps its type, so
// errors.Is and errors.As still find it.
func MapConnectError(err error) error {
	mapped := mapConnectError(err)
	// A ConnectRPC error decoded from an answer keeps the answer's headers;
	// its metadata, the status ConnectRPC answers its code with and the delay
	// it asked for, is captured here once for whatever error it maps to. A
	// REST answer's was captured by the transport, and an error with no
	// answer behind it, such as a refused connection, has no headers.
	var connectErr *connect.Error
	if errors.As(err, &connectErr) {
		// The status is the answer's own, recorded by the transport in
		// process; it is never inferred from the code or read from what the
		// answer sent.
		status, procedure := 0, ""
		if answer := answerOf(err); answer != nil {
			status, procedure = answer.Status, answer.Procedure
		}
		sdkerrors.AttachAnswer(mapped, status, retryAfterSeconds(connectErr))
		// An unknown outcome is no refusal to explain, and another service's
		// detail explains nothing about this call.
		if !sdkerrors.MutationOutcomeUnknown(mapped) {
			attachMarketDataReason(mapped, connectErr, procedure)
			attachDustNotEligible(mapped, connectErr, procedure)
		}
	}
	redactChain(mapped)
	return mapped
}

// attachDustNotEligible sets the refused balances of the
// transfer.v1.DustNotEligibleDetail err carries on mapped, and whether the
// payout rounds down to zero instead.
func attachDustNotEligible(mapped error, err *connect.Error, procedure string) {
	var apiErr *sdkerrors.APIError
	if !errors.As(mapped, &apiErr) {
		return
	}
	for _, detail := range err.Details() {
		if detail == nil || isForeignDetail(detail, procedure) {
			continue
		}
		value, valueErr := detail.Value()
		dust, ok := value.(*transferv1.DustNotEligibleDetail)
		if valueErr != nil || !ok {
			continue
		}
		sources := make([]sdkerrors.DustIneligibleSource, 0, len(dust.GetSources()))
		for _, source := range dust.GetSources() {
			sources = append(sources, sdkerrors.DustIneligibleSource{
				AssetID:     source.GetAssetId(),
				Eligibility: dustEligibilityLabel(source.GetEligibility()),
			})
		}
		apiErr.DustNotEligible = sources
		apiErr.DustPayoutRoundsToZero = dust.GetPayoutRoundsToZero()
		return
	}
}

// dustEligibilityLabel names a DustAssetEligibility as a dust balance's
// eligibility reads: lowercase without its prefix, "unknown(n)" for a value
// newer than this SDK.
func dustEligibilityLabel(eligibility transferv1.DustAssetEligibility) string {
	name, ok := transferv1.DustAssetEligibility_name[int32(eligibility)]
	if !ok {
		return fmt.Sprintf("unknown(%d)", int32(eligibility))
	}
	return strings.ToLower(strings.TrimPrefix(name, "DUST_ASSET_ELIGIBILITY_"))
}

// attachMarketDataReason sets the reason of the marketdata.v1.ErrorDetail
// err carries on mapped, a refusal the caller can correct.
func attachMarketDataReason(mapped error, err *connect.Error, procedure string) {
	for _, detail := range err.Details() {
		if detail == nil || isForeignDetail(detail, procedure) {
			continue
		}
		value, valueErr := detail.Value()
		md, ok := value.(*marketdatav1.ErrorDetail)
		if valueErr != nil || !ok || md.GetReason() == "" {
			continue
		}
		var validationErr *sdkerrors.ValidationError
		var apiErr *sdkerrors.APIError
		switch {
		case errors.As(mapped, &validationErr):
			validationErr.Reason = md.GetReason()
		case errors.As(mapped, &apiErr):
			apiErr.Reason = md.GetReason()
		}
		return
	}
}

func mapConnectError(err error) error {
	if err == nil {
		return nil
	}
	// A call on a closed client was refused before it was signed or sent.
	if errors.Is(err, sdkerrors.ErrClientClosed) {
		return sdkerrors.ErrClientClosed
	}
	// An SDK error mapped from an answer is kept as it is, with the answer's
	// metadata, never rebuilt.
	var mappedTransport *sdkerrors.TransportError
	if errors.As(err, &mappedTransport) {
		return mappedTransport
	}
	// The caller cancelled or ran out of time: keep that answer reachable.
	if errors.Is(err, context.Canceled) {
		return &sdkerrors.TransportError{Msg: redact.Message(err.Error(), err), Err: context.Canceled}
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return &sdkerrors.TransportError{Msg: redact.Message(err.Error(), err), Err: context.DeadlineExceeded}
	}
	// Connect may wrap an interceptor-returned SDK error before it reaches the
	// service layer. Preserve client-side signing/authentication failures
	// instead of reclassifying them as transport or unknown API failures.
	var authErr *sdkerrors.AuthError
	if errors.As(err, &authErr) {
		return authErr
	}
	// The SDK refused the request before sending it, such as a signed GET.
	var validationErr *sdkerrors.ValidationError
	if errors.As(err, &validationErr) {
		return validationErr
	}
	// The HTTP client refused to follow a redirect of the signed request.
	var redirectErr *sdkerrors.RedirectRefusedError
	if errors.As(err, &redirectErr) {
		return redirectErr
	}
	var rateLimitErr *sdkerrors.RateLimitError
	if errors.As(err, &rateLimitErr) {
		return rateLimitErr
	}
	var serverErr *sdkerrors.ServerError
	if errors.As(err, &serverErr) {
		return serverErr
	}
	var skewErr *sdkerrors.TimestampSkewError
	if errors.As(err, &skewErr) {
		return skewErr
	}
	var notImplementedErr *sdkerrors.NotImplementedError
	if errors.As(err, &notImplementedErr) {
		return notImplementedErr
	}
	var routeErr *sdkerrors.RouteNotFoundError
	if errors.As(err, &routeErr) {
		return routeErr
	}
	var ownerLockedErr *sdkerrors.SubaccountOwnerRoleLockedError
	if errors.As(err, &ownerLockedErr) {
		return ownerLockedErr
	}
	var sessionErr *sdkerrors.SessionRequiredError
	if errors.As(err, &sessionErr) {
		return sessionErr
	}
	var problemErr *sdkerrors.ValidationError
	if errors.As(err, &problemErr) {
		return problemErr
	}
	var apiErr *sdkerrors.APIError
	if errors.As(err, &apiErr) {
		return apiErr
	}
	var connectErr *connect.Error
	if !errors.As(err, &connectErr) {
		return &sdkerrors.TransportError{Msg: redact.Message(err.Error(), err)}
	}
	if noAnswer(err, connectErr) {
		// The request may or may not have reached the server.
		return &sdkerrors.TransportError{Msg: redact.Message(connectErr.Message(), err), Err: connectErr.Unwrap()}
	}
	procedure := ""
	if answer := answerOf(err); answer != nil {
		procedure = answer.Procedure
	}
	return mapAnswer(connectErr, procedure)
}

// noAnswer reports whether a call failed before a complete HTTP answer: a
// connection refused or reset, a response lost, or a body cut short.
// connect-go codes such a failure unavailable or unknown itself, so it is
// no error decoded from the wire, the transport recorded no failed answer
// behind it, and its cause is the HTTP client's: a failed round trip (net/http
// reports every one as a *url.Error), a body cut short, or a network error.
func noAnswer(err error, connectErr *connect.Error) bool {
	code := connectErr.Code()
	if answerOf(err) != nil || connect.IsWireError(connectErr) ||
		(code != connect.CodeUnavailable && code != connect.CodeUnknown) {
		return false
	}
	cause := connectErr.Unwrap()
	var urlErr *url.Error
	var netErr net.Error
	return errors.As(cause, &urlErr) || errors.Is(cause, io.ErrUnexpectedEOF) || errors.As(cause, &netErr)
}

// mapAnswer maps a ConnectRPC error decoded from an answer. Its typed details
// are read together, under one rule, and their order never changes the result:
//
//  1. A null detail: a malformed answer, never read further. Its outcome is
//     unknown.
//  2. A detail that by itself leaves the outcome unknown, or a message that
//     is only an _OUTCOME_UNKNOWN code (unknownOutcomeError): a detail of
//     another service than the called one, whatever it says, an unknown
//     outcome code, a generic code of its own service, a backlog refusing a
//     whole order batch, a rate limiter that could not decide, or a detail
//     of a type this SDK reads whose bytes do not decode. An unknown outcome
//     under every ConnectRPC code.
//  3. Every other detail, each read by its own mapping (mapDetail). An empty
//     one of the called service says nothing. When any leaves the outcome unknown, such as a code
//     answered unavailable that is not its own status or, under a server
//     failure, a code number this SDK cannot name, the outcome is unknown.
//     When every one may be retried, the answer may be. Otherwise the
//     refusal is final.
//  4. Only when no detail said anything: the message and the ConnectRPC code
//     (mapByStatus).
//
// So no backoff hint, field violations, other detail, message or ConnectRPC
// code turns an unknown outcome into a refusal or a retry, or a final refusal
// into a retry. The transport package keeps the same rule for the answers it
// reads itself.
//
// procedure is the called one, "" when not known: then every detail speaks
// for the call.
func mapAnswer(connectErr *connect.Error, procedure string) error {
	headerRetry := retryAfterSeconds(connectErr)
	// A failed HTTP exchange arrives as a *url.Error, whose text quotes a URL:
	// for a redirect, the server-supplied Location.
	msg := redact.Message(connectErr.Message(), connectErr)
	if strings.TrimSpace(msg) == "" {
		msg = emptyErrorMessage
	}
	// Step 1. A null detail is a malformed answer, never one to read further.
	details := connectErr.Details()
	if slices.Contains(details, nil) {
		return &sdkerrors.ResponseContractError{Msg: "a ConnectRPC error with a null detail"}
	}
	details = orderedDetails(details)
	// Step 2.
	if unknown := unknownOutcomeError(details, procedure, msg, headerRetry); unknown != nil {
		return unknown
	}
	// Step 3.
	// A detail with no code says nothing about the outcome, but its field
	// violations still name what to fix on a recognised Connect code.
	var placeholderViolations []sdkerrors.FieldViolation
	var readings []detailReading
	for _, detail := range details {
		value, err := detail.Value()
		if err != nil {
			continue
		}
		if isPlaceholderDetail(value) {
			if orderDetail, ok := value.(*orderv1.ErrorDetail); ok {
				placeholderViolations = append(placeholderViolations, orderViolations(orderDetail)...)
			}
			continue
		}
		var mapped error
		if isServerFailureCode(connectErr.Code()) && hasFutureCode(value) {
			// A code this SDK can't name stands only behind a recognised
			// refusal.
			mapped = &sdkerrors.ServerError{Msg: msg, Code: futureCodeLabel(value)}
		} else {
			mapped = mapDetail(connectErr, procedure, value, msg, headerRetry)
		}
		if mapped != nil {
			readings = append(readings, newDetailReading(value, mapped))
		}
	}
	if len(readings) > 0 {
		return combineReadings(readings, connectErr.Code())
	}
	// Step 4.
	if connectErr.Message() == TimestampSkewCode {
		return &sdkerrors.TimestampSkewError{
			Msg: "API key timestamp is outside the allowed skew window",
		}
	}
	return mapByStatus(connectErr, procedure, msg, headerRetry, placeholderViolations)
}

// orderedDetails returns details in one fixed order, by code number, then type,
// then bytes, so an answer reads the same in whichever order it sent them, and
// of several codes that say the same the lowest is read first.
func orderedDetails(details []*connect.ErrorDetail) []*connect.ErrorDetail {
	number := func(detail *connect.ErrorDetail) int32 {
		value, err := detail.Value()
		if err != nil {
			return 0
		}
		return codeNumber(value)
	}
	return slices.SortedStableFunc(slices.Values(details), func(a, b *connect.ErrorDetail) int {
		return cmp.Or(cmp.Compare(number(a), number(b)), strings.Compare(a.Type(), b.Type()), bytes.Compare(a.Bytes(), b.Bytes()))
	})
}

// detailReading is what one typed detail of an answer, read alone, says.
type detailReading struct {
	err  error
	rank detailRank
	// code is the code of the called service's own detail, "" for another.
	code string
}

// detailRank orders the details that say the same about the outcome: the
// first gives the answer its error.
type detailRank int

const (
	finalOrderRank detailRank = iota
	serviceRank
	authRank
	requestRank
	violationsRank
	rateLimitRank
)

func newDetailReading(value any, mapped error) detailReading {
	switch detail := value.(type) {
	case *authv1.AuthErrorDetail:
		return detailReading{err: mapped, rank: authRank}
	case *polyesterapiv1.RequestErrorDetail:
		return detailReading{err: mapped, rank: requestRank}
	case *validate.Violations:
		return detailReading{err: mapped, rank: violationsRank}
	case *ratelimitv1.RateLimitDetail:
		return detailReading{err: mapped, rank: rateLimitRank}
	case *orderv1.ErrorDetail:
		if isFinalResourceCode(detail.GetCode().String()) {
			return detailReading{err: mapped, rank: finalOrderRank}
		}
	}
	_, code, _ := typedDetailCode(value)
	return detailReading{err: mapped, rank: serviceRank, code: code}
}

// combineReadings is the error of an answer whose details read, each alone, as
// readings: unknown when any is, retryable when every one is, final otherwise.
func combineReadings(readings []detailReading, status connect.Code) error {
	slices.SortStableFunc(readings, func(a, b detailReading) int { return cmp.Compare(a.rank, b.rank) })
	for _, reading := range readings {
		if sdkerrors.MutationOutcomeUnknown(reading.err) {
			return reading.err
		}
	}
	final := slices.IndexFunc(readings, func(r detailReading) bool { return !sdkerrors.IsRetryable(r.err) })
	if final < 0 {
		return retryableReading(readings)
	}
	chosen := readings[final]
	requestViolations := slices.IndexFunc(readings, func(r detailReading) bool { return r.rank == violationsRank })
	if requestViolations < 0 {
		return chosen.err
	}
	refused := readings[requestViolations].err.(*sdkerrors.ValidationError)
	if chosen.rank < requestRank {
		// A request validation refusal that a service's error interceptor
		// also coded reads with the service's code.
		return withRequestViolations(chosen.err, refused.Violations, status)
	}
	if chosen.rank == violationsRank && readings[0].code != "" {
		// Sent again, the same request is refused by its violations,
		// whatever the service's code says.
		refused.Code = readings[0].code
	}
	return chosen.err
}

// retryableReading is the first of readings, all retryable, with the delay and
// the rate limit the others name where it names none.
func retryableReading(readings []detailReading) error {
	first := readings[0].err
	for _, other := range readings[1:] {
		sdkerrors.AttachAnswer(first, 0, sdkerrors.RetryAfter(other.err))
		var rate, limit *sdkerrors.RateLimitError
		if errors.As(first, &rate) && errors.As(other.err, &limit) && rate.Detail == nil {
			rate.Detail = limit.Detail
		}
	}
	return first
}

// orderViolations are the field violations an orders detail names.
func orderViolations(detail *orderv1.ErrorDetail) []sdkerrors.FieldViolation {
	var violations []sdkerrors.FieldViolation
	for _, violation := range detail.GetViolations() {
		violations = append(violations, sdkerrors.FieldViolation{
			FieldPath: violation.GetFieldPath(),
			RuleID:    violation.GetRuleId(),
			Message:   violation.GetMessage(),
		})
	}
	return violations
}

// mapDetail maps an answer by one typed detail alone, one that does not by
// itself leave the outcome unknown under every status (step 2 of mapAnswer).
// Nil for a detail that says nothing: a type this SDK does not read, or one
// with nothing it names.
//
// A service detail reads a final order code first, then a backoff hint or a
// rate code, then a code answered with its own unavailable status (definite
// and retryable), then any other code under unavailable (it proves no
// refusal), then its violations, then its refusal.
func mapDetail(connectErr *connect.Error, procedure string, value any, msg string, headerRetry *float64) error {
	if order, ok := value.(*orderv1.ErrorDetail); ok && isFinalResourceCode(order.GetCode().String()) {
		return orderOutcomeError(order, msg)
	}
	if requestDetail, ok := value.(*polyesterapiv1.RequestErrorDetail); ok {
		code := requestDetail.GetCode()
		if code == polyesterapiv1.RequestErrorCode_REQUEST_TOO_LARGE {
			// A request over the API's size limit, refused before it was
			// read: the same body is refused again, so it is no rate refusal
			// to wait out. The contract sets the limit on every such
			// refusal: one without it is malformed, not a size refusal to
			// act on.
			if requestDetail.GetLimitBytes() == 0 {
				return &sdkerrors.ResponseContractError{Msg: "a REQUEST_TOO_LARGE refusal without its limit_bytes"}
			}
			return &sdkerrors.APIError{Msg: msg, Code: sdkerrors.CodeRequestTooLarge, LimitBytes: requestDetail.GetLimitBytes()}
		}
		// Any other code this SDK names, such as SDK_VERSION_UNSUPPORTED,
		// is the refusal's code, as REST's problem code is. A code it
		// does not name reads as the plain refusal.
		if name, known := polyesterapiv1.RequestErrorCode_name[int32(code)]; known && code != polyesterapiv1.RequestErrorCode_CODE_UNSPECIFIED {
			return &sdkerrors.APIError{Msg: msg, Code: name}
		}
	}
	if authDetail, ok := value.(*authv1.AuthErrorDetail); ok {
		codeName := authDetail.GetCode().String()
		detailMsg := authDetail.GetMessage()
		if detailMsg == "" {
			detailMsg = msg
		}
		switch authDetail.GetCode() {
		case authv1.AuthErrorCode_AUTH_SUBACCOUNT_OWNER_ROLE_LOCKED:
			return &sdkerrors.SubaccountOwnerRoleLockedError{Msg: detailMsg}
		case authv1.AuthErrorCode_AUTH_SESSION_KIND_NOT_ALLOWED:
			return &sdkerrors.SessionRequiredError{Msg: detailMsg}
		case authv1.AuthErrorCode_AUTH_TIMESTAMP_SKEW:
			return &sdkerrors.TimestampSkewError{Msg: detailMsg, Window: timestampWindowFromProto(authDetail.GetTimestampWindow())}
		case authv1.AuthErrorCode_AUTH_REPLAY_CAPACITY_EXHAUSTED:
			// Valid credentials, not processed: a retryable rate refusal.
			return rateLimitError(detailMsg, codeName, nil, headerRetry)
		}
		if credentialRefusalCodes[authDetail.GetCode()] {
			return &sdkerrors.AuthError{Msg: detailMsg, Code: codeName}
		}
		apiErr := &sdkerrors.APIError{Msg: detailMsg, Code: codeName}
		if authDetail.RetryAfter != nil {
			retryAt := authDetail.GetRetryAfter().AsTime()
			apiErr.RetryAt = &retryAt
		}
		return apiErr
	}
	if rl, ok := value.(*ratelimitv1.RateLimitDetail); ok {
		return rateLimitError(msg, "", rateLimitDetailFromProto(rl), headerRetry)
	}
	if orderDetail, ok := value.(*orderv1.ErrorDetail); ok {
		// An unknown outcome, explicit or generic, was read in step 2: a
		// backoff hint here is never one of those.
		rl := rateLimitDetailFromProto(orderDetail.GetRateLimit())
		cause := ladderLevelCause(orderDetail)
		if rl != nil || isRetryableAdmissionCode(orderDetail.GetCode().String()) {
			rateErr := rateLimitError(msg, ordercode.Name(orderDetail.GetCode()), rl, headerRetry)
			rateErr.LadderLevelCause = cause
			return rateErr
		}
		code := ordercode.Name(orderDetail.GetCode())
		if mapped := unavailableRefusal(ordersPackage, code, msg, connectErr.Code()); mapped != nil {
			return mapped
		}
		// Answered unavailable, a code whose own status is another proves
		// no refusal.
		if connectErr.Code() == connect.CodeUnavailable && code != "ERROR_CODE_ACCOUNT_ROUTING_INVALID" {
			return &sdkerrors.ServerError{Msg: msg, Code: code}
		}
		if len(orderDetail.GetViolations()) > 0 {
			violations := orderViolations(orderDetail)
			return &sdkerrors.ValidationError{
				Msg: msg, Code: code, Metadata: sdkerrors.ViolationMetadata(violations), Violations: violations, LadderLevelCause: cause,
				Retryable: retryLater(ordersPackage, code, connectErr.Code()),
			}
		}
		if isAuthLikeErrorCode(code, connectErr.Code()) {
			return &sdkerrors.AuthError{Msg: msg, Code: code}
		}
		retryable := retryLater(ordersPackage, code, connectErr.Code())
		if connectErr.Code() == connect.CodeUnimplemented && !retryable {
			// The same error as the REST problem at HTTP 501
			// (ERROR_CODE_ATTACHED_RISK_NOT_SUPPORTED).
			return &sdkerrors.NotImplementedError{Msg: msg, Code: code}
		}
		apiErr := &sdkerrors.APIError{Msg: msg, Code: code, LadderLevelCause: cause, Retryable: retryable}
		if orderDetail.ExistingOrderId != nil {
			apiErr.ExistingOrderID = codecs.PublicID(orderDetail, "existing_order_id")
		}
		if horizon := orderDetail.GetDeadlineHorizon(); horizon != nil {
			apiErr.DeadlineHorizon = &sdkerrors.DeadlineHorizon{
				ServerTimeMs: horizon.GetServerTimeMs(), DeadlineMs: horizon.GetDeadlineMs(), MaxDeadlineAheadMs: horizon.GetMaxDeadlineAheadMs(),
			}
		}
		return apiErr
	}
	if requestViolations, ok := value.(*validate.Violations); ok && len(requestViolations.GetViolations()) > 0 {
		violations := fieldViolations(requestViolations)
		return &sdkerrors.ValidationError{
			Msg: msg, Code: connectErr.Code().String(), Metadata: sdkerrors.ViolationMetadata(violations), Violations: violations,
		}
	}
	if withdrawDetail, ok := value.(*withdrawv1.ErrorDetail); ok {
		code := withdrawDetail.GetCode().String()
		if code == withdrawv1.ErrorCode_ERROR_CODE_RATE_LIMIT_EXCEEDED.String() {
			return rateLimitError(msg, code, nil, headerRetry)
		}
		if IsAttemptRefusedCode(withdrawPackage, code) {
			// This attempt alone, under any status, unavailable included.
			return &sdkerrors.APIError{Msg: msg, Code: code, Retryable: true}
		}
		if mapped := unavailableRefusal(withdrawPackage, code, msg, connectErr.Code()); mapped != nil {
			return mapped
		}
		if connectErr.Code() == connect.CodeUnavailable {
			return &sdkerrors.ServerError{Msg: msg, Code: code}
		}
		if isAuthLikeErrorCode(code, connectErr.Code()) {
			return &sdkerrors.AuthError{Msg: msg, Code: code}
		}
		apiErr := &sdkerrors.APIError{Msg: msg, Code: code, FieldPath: withdrawDetail.GetFieldPath(), Retryable: retryLater(withdrawPackage, code, connectErr.Code())}
		if floor := withdrawDetail.GetMinFloorE18(); floor != nil {
			apiErr.MinFloorE18 = codecs.U128ToStr(floor.GetHi(), floor.GetLo())
		}
		if withdrawDetail.PayableFrom != nil {
			payable := withdrawDetail.GetPayableFrom().AsTime()
			apiErr.PayableFrom = &payable
		}
		return apiErr
	}
	if alertDetail, ok := value.(*alertsv1.ErrorDetail); ok {
		code := alertDetail.GetCode().String()
		if mapped := unavailableRefusal(alertsPackage, code, msg, connectErr.Code()); mapped != nil {
			return mapped
		}
		switch alertDetail.GetCode() {
		case alertsv1.ErrorCode_PRICE_UNAVAILABLE:
			// No current price to record: nothing was created or changed.
			return &sdkerrors.ServerError{Msg: msg, Code: code, AdmissionRefused: true}
		case alertsv1.ErrorCode_SUBACCOUNT_KEY_REFUSED:
			return &sdkerrors.AuthError{Msg: msg, Code: code}
		}
		return &sdkerrors.APIError{Msg: msg, Code: code}
	}
	if ledgerDetail, ok := value.(*ledgerrdv1.ErrorDetail); ok {
		code := ledgerDetail.GetCode().String()
		if mapped := unavailableRefusal(ledgerPackage, code, msg, connectErr.Code()); mapped != nil {
			return mapped
		}
		if connectErr.Code() == connect.CodeUnavailable {
			return &sdkerrors.ServerError{Msg: msg, Code: code}
		}
		if isAuthLikeErrorCode(code, connectErr.Code()) {
			return &sdkerrors.AuthError{Msg: msg, Code: code}
		}
		apiErr := &sdkerrors.APIError{Msg: msg, Code: code}
		if ledgerDetail.HistoryAvailableFrom != nil {
			from := ledgerDetail.GetHistoryAvailableFrom().AsTime()
			apiErr.HistoryAvailableFrom = &from
		}
		return apiErr
	}
	if transferDetail, ok := value.(*transferv1.ErrorDetail); ok {
		code := transferDetail.GetCode().String()
		if code == transferv1.ErrorCode_ERROR_CODE_RATE_LIMIT_EXCEEDED.String() {
			return rateLimitError(msg, code, nil, headerRetry)
		}
		if IsAttemptRefusedCode(transferPackage, code) {
			// This attempt alone, under any status, unavailable included.
			return &sdkerrors.APIError{Msg: msg, Code: code, Retryable: true}
		}
		if mapped := unavailableRefusal(transferPackage, code, msg, connectErr.Code()); mapped != nil {
			return mapped
		}
		if connectErr.Code() == connect.CodeUnavailable {
			return &sdkerrors.ServerError{Msg: msg, Code: code}
		}
		if isAuthLikeErrorCode(code, connectErr.Code()) {
			return &sdkerrors.AuthError{Msg: msg, Code: code}
		}
		return &sdkerrors.APIError{Msg: msg, Code: code, Retryable: retryLater(transferPackage, code, connectErr.Code())}
	}
	if claimDetail, ok := value.(*claimsv1.ErrorDetail); ok {
		code := claimDetail.GetCode().String()
		switch claimDetail.GetCode() {
		case claimsv1.ErrorCode_ERROR_CODE_RATE_LIMIT_EXCEEDED:
			return rateLimitError(msg, code, nil, headerRetry)
		case claimsv1.ErrorCode_ERROR_CODE_CLAIM_TEMPORARILY_UNAVAILABLE,
			claimsv1.ErrorCode_ERROR_CODE_CLAIM_PAYOUT_UNAVAILABLE:
			// Answered unavailable, but the contract states the outcome:
			// nothing is paid now (see ClaimPayoutDelayCode). A known
			// refusal; CLAIM_TEMPORARILY_UNAVAILABLE says to try again
			// later.
			return &sdkerrors.APIError{Msg: msg, Code: code, Retryable: retryLater(claimsPackage, code, connectErr.Code())}
		}
		if mapped := unavailableRefusal(claimsPackage, code, msg, connectErr.Code()); mapped != nil {
			return mapped
		}
		if connectErr.Code() == connect.CodeUnavailable {
			return &sdkerrors.ServerError{Msg: msg, Code: code}
		}
		if isAuthLikeErrorCode(code, connectErr.Code()) {
			return &sdkerrors.AuthError{Msg: msg, Code: code}
		}
		return &sdkerrors.APIError{Msg: msg, Code: code, Retryable: retryLater(claimsPackage, code, connectErr.Code())}
	}
	if swapDetail, ok := value.(*swapv1.ErrorDetail); ok && swapDetail.GetCode() == swapv1.ErrorCode_INTERNAL_ERROR {
		// Swap INTERNAL_ERROR changed nothing, as its contract says: no
		// Swap was created, reserved or canceled. A definite failure,
		// which retrying does not resolve.
		return &sdkerrors.APIError{Msg: msg, Code: swapDetail.GetCode().String()}
	}
	if pkg, code, ok := serviceDetailCode(value); ok {
		// A market data or order book read answered with its code's own
		// unavailable status may be read again. As the answer to any
		// other call, such as an order create, the code proves nothing.
		if marketReadAnswers(procedure, pkg, code) {
			if mapped := unavailableRefusal(pkg, code, msg, connectErr.Code()); mapped != nil {
				return mapped
			}
		}
		// Another published service's detail. Its generic code was read in
		// step 2; any other reads by the reply's status and keeps its code.
		// Unavailable proves no refusal, whatever the message names.
		if connectErr.Code() == connect.CodeUnavailable {
			return &sdkerrors.ServerError{Msg: msg, Code: code}
		}
		mapped := mapByStatus(connectErr, procedure, msg, headerRetry, nil)
		surfaceCode(mapped, code)
		return mapped
	}
	return nil
}

// fieldViolations are the field violations of request validation's
// buf.validate.Violations.
func fieldViolations(requestViolations *validate.Violations) []sdkerrors.FieldViolation {
	violations := make([]sdkerrors.FieldViolation, 0, len(requestViolations.GetViolations()))
	for _, violation := range requestViolations.GetViolations() {
		violations = append(violations, sdkerrors.FieldViolation{
			FieldPath: protovalidateFieldPath(violation.GetField()),
			RuleID:    violation.GetRuleId(),
			Message:   violation.GetMessage(),
		})
	}
	return violations
}

// withRequestViolations gives mapped, the mapping of a request validation
// refusal by its service's detail, the request violations when that detail
// named none: a *errors.ValidationError keeps them, and an invalid_argument
// refusal that maps to an *errors.APIError reads as the
// *errors.ValidationError it read as before, with the service's code. An
// unknown outcome, a final code and any other error are returned as they
// are.
func withRequestViolations(mapped error, violations []sdkerrors.FieldViolation, status connect.Code) error {
	switch e := mapped.(type) {
	case *sdkerrors.ValidationError:
		if len(e.Violations) == 0 {
			e.Violations, e.Metadata = violations, sdkerrors.ViolationMetadata(violations)
		}
		return e
	case *sdkerrors.APIError:
		// An unknown outcome and a final code keep their error.
		if status != connect.CodeInvalidArgument || sdkerrors.MutationOutcomeUnknown(mapped) || isFinalResourceCode(e.Code) {
			return mapped
		}
		return &sdkerrors.ValidationError{
			Status: e.Status, RetryAfter: e.RetryAfter, Problem: e.Problem, Msg: e.Msg, Code: e.Code,
			Metadata: sdkerrors.ViolationMetadata(violations), Violations: violations,
			Retryable: e.Retryable, LadderLevelCause: e.LadderLevelCause,
		}
	}
	return mapped
}

// surfaceCode sets code on the SDK error err is, when its type carries one.
func surfaceCode(err error, code string) {
	switch e := err.(type) {
	case *sdkerrors.APIError:
		e.Code = code
	case *sdkerrors.NotImplementedError:
		e.Code = code
	case *sdkerrors.ServerError:
		e.Code = code
	case *sdkerrors.RateLimitError:
		e.Code = code
	case *sdkerrors.AuthError:
		e.Code = code
	case *sdkerrors.ValidationError:
		e.Code = code
	}
}

// mapByStatus maps a ConnectRPC error that no typed detail decided, by its
// message, its code and the called procedure.
func mapByStatus(connectErr *connect.Error, procedure, msg string, headerRetry *float64, placeholderViolations []sdkerrors.FieldViolation) error {
	if useragent.IsCloudflareBrowserBan(msg) {
		return &sdkerrors.TransportError{Msg: useragent.Cloudflare1010Message()}
	}
	messageCode := strings.TrimSpace(msg)
	if IsPlaceholderCode(messageCode) {
		messageCode = ""
	}
	namedCode := ordercode.FromName(messageCode)
	if connectErr.Code() == connect.CodeUnavailable && namedCode == "ERROR_CODE_ACCOUNT_ROUTING_INVALID" {
		return &sdkerrors.APIError{Msg: msg, Code: namedCode}
	}
	if connectErr.Code() == connect.CodeUnavailable && isSpecificAdmissionRefusal(namedCode) {
		return &sdkerrors.ServerError{Msg: msg, Code: namedCode, AdmissionRefused: true}
	}
	if connectErr.Code() == connect.CodeUnavailable && isPriceBandRefusal(procedure, messageCode) {
		return &sdkerrors.ServerError{Msg: msg, Code: messageCode, AdmissionRefused: true}
	}
	if connectErr.Code() == connect.CodeResourceExhausted {
		if isRetryableAdmissionCode(namedCode) {
			return rateLimitError(msg, namedCode, nil, headerRetry)
		}
		// Only the typed RequestErrorDetail or the REST problem is the size
		// refusal: a message that reads REQUEST_TOO_LARGE stays a rate refusal.
		if _, known := orderv1.ErrorCode_value[namedCode]; known || (isServiceCodeMessage(messageCode) && messageCode != sdkerrors.CodeRequestTooLarge) {
			// A message names no service: an orders refusal that is
			// retryable under any status, such as CAPITAL_VIEW_UNAVAILABLE,
			// is not read so when another service defines the same name.
			// Every other code keeps its reading.
			return &sdkerrors.APIError{Msg: msg, Code: namedCode, Retryable: known && !sharedAnyStatusRefusal(namedCode) && retryLater(ordersPackage, namedCode, connectErr.Code())}
		}
	}

	switch connectErr.Code() {
	case connect.CodeUnauthenticated:
		return &sdkerrors.AuthError{Msg: msg, Code: "unauthenticated"}
	case connect.CodePermissionDenied:
		return &sdkerrors.AuthError{Msg: msg, Code: "permission_denied"}
	case connect.CodeUnavailable, connect.CodeInternal, connect.CodeUnknown, connect.CodeDataLoss:
		// The contract never uses unknown or data_loss, and neither says a
		// request was refused.
		return &sdkerrors.ServerError{Msg: msg}
	case connect.CodeResourceExhausted:
		code := ordercode.FromName(messageCode)
		if _, known := orderv1.ErrorCode_value[code]; !known {
			code = ""
		}
		return rateLimitError(msg, code, nil, headerRetry)
	case connect.CodeCanceled, connect.CodeDeadlineExceeded:
		return &sdkerrors.TransportError{Msg: msg}
	case connect.CodeInvalidArgument, connect.CodeFailedPrecondition, connect.CodeOutOfRange:
		return &sdkerrors.ValidationError{
			Msg: msg, Code: connectErr.Code().String(), Metadata: sdkerrors.ViolationMetadata(placeholderViolations), Violations: placeholderViolations,
		}
	case connect.CodeUnimplemented:
		if _, ok := routeNotFoundMessages[strings.ToLower(strings.TrimSpace(msg))]; ok {
			return &sdkerrors.RouteNotFoundError{}
		}
		return &sdkerrors.NotImplementedError{Msg: msg}
	}
	return &sdkerrors.APIError{Msg: msg, Code: connectErr.Code().String()}
}

// unknownOutcomeError is the first thing read from a well-formed ConnectRPC
// answer (step 2 of mapAnswer): the unknown outcome one of its details, or its
// message, names by itself, or nil. It looks at every detail, so nothing else
// the answer carries hides one.
//
// Which error it is, when several apply: the called service's explicit code,
// an orders detail's _OUTCOME_UNKNOWN or a claims CLAIM_OUTCOME_UNKNOWN,
// which names its claim; a message that is only such a code, when no detail is
// another service's; a backlog refusing a whole order batch (isBatchBacklog);
// the called service's generic code; another service's
// detail, by its code; a rate limiter that could not decide; a detail that does
// not decode. Of several explicit orders codes, the called procedure's own is
// read; of any other several, the lowest, the first of details.
func unknownOutcomeError(details []*connect.ErrorDetail, procedure, msg string, headerRetry *float64) error {
	var (
		order              *orderv1.ErrorDetail
		claim              *claimsv1.ErrorDetail
		genericCode        string
		foreignCode        string
		foreign, undecided bool
		undecodable        bool
		backlogCode        string
		backlogRetry       *float64
	)
	for _, detail := range details {
		value, err := detail.Value()
		if isForeignDetail(detail, procedure) {
			foreign = true
			if err == nil && foreignCode == "" && !isPlaceholderDetail(value) {
				_, foreignCode, _ = typedDetailCode(value)
			}
			continue
		}
		if err != nil {
			undecodable = undecodable || isKnownDetail(detail.Type())
			continue
		}
		switch typed := value.(type) {
		case *orderv1.ErrorDetail:
			called := outcomeUnknownCode(procedure)
			if strings.HasSuffix(typed.GetCode().String(), "_OUTCOME_UNKNOWN") &&
				(order == nil || (typed.GetCode() == called && order.GetCode() != called)) {
				order = typed
			}
			if backlogCode == "" && isBatchBacklog(procedure, typed.GetCode()) {
				backlogCode = ordercode.Name(typed.GetCode())
				backlogRetry = rateLimitDetailFromProto(typed.GetRateLimit()).RetryAfterSeconds()
			}
		case *claimsv1.ErrorDetail:
			if claim == nil && typed.GetCode() == claimsv1.ErrorCode_ERROR_CODE_CLAIM_OUTCOME_UNKNOWN {
				claim = typed
			}
		case *ratelimitv1.RateLimitDetail:
			undecided = undecided || typed.GetReason() == ratelimitv1.FailureReason_AUTHORITY_UNAVAILABLE
		}
		if pkg, code, ok := typedDetailCode(value); ok && genericCode == "" &&
			(IsGenericOutcomeUnknownCode(pkg, code) || strings.HasSuffix(code, "OUTCOME_UNKNOWN")) {
			genericCode = code
		}
	}
	switch {
	case order != nil:
		return orderOutcomeError(order, msg)
	case claim != nil:
		// Recorded and submitted, result unconfirmed: an unknown outcome
		// naming its claim, whatever the message says.
		return &sdkerrors.APIError{Msg: msg, Code: claim.GetCode().String(), ClaimID: claim.GetClaimId()}
	case !foreign && strings.HasSuffix(strings.TrimSpace(msg), "_OUTCOME_UNKNOWN"):
		return &sdkerrors.APIError{Msg: msg, Code: ordercode.FromName(strings.TrimSpace(msg))}
	case backlogCode != "":
		return &sdkerrors.ServerError{Msg: msg, Code: backlogCode, OutcomeUnknown: true, RetryAfter: backlogRetry}
	case genericCode != "":
		return &sdkerrors.ServerError{Msg: msg, Code: genericCode, OutcomeUnknown: true}
	case foreign:
		// The code is kept for diagnosis only: no reading of it is about
		// this call.
		return &sdkerrors.ServerError{Msg: msg, Code: foreignCode, OutcomeUnknown: true}
	case undecided:
		// The rate limiter could not decide, which proves nothing about the
		// write: the same error as the REST problem.
		return &sdkerrors.ServerError{Msg: msg, Code: sdkerrors.CodeRateLimitAuthorityUnavailable, RetryAfter: headerRetry}
	case undecodable:
		return &sdkerrors.ServerError{Msg: msg, OutcomeUnknown: true}
	}
	return nil
}

// orderOutcomeError is the error of an orders detail whose code decides the
// answer before any other detail: an _OUTCOME_UNKNOWN code or a final one.
func orderOutcomeError(order *orderv1.ErrorDetail, msg string) error {
	mapped := &sdkerrors.APIError{Msg: msg, Code: ordercode.Name(order.GetCode()), LadderLevelCause: ladderLevelCause(order)}
	if order.ExistingOrderId != nil {
		mapped.ExistingOrderID = codecs.PublicID(order, "existing_order_id")
	}
	return mapped
}

// unavailableRefusal returns the refusal of a reply carrying code, a code of
// pkg's service, answered with the unavailable status that is the code's
// own: it changed nothing and may be retried (see ClassifyCode). Otherwise
// nil, and the service's mapping decides.
func unavailableRefusal(pkg, code, msg string, status connect.Code) error {
	if status == connect.CodeUnavailable && ClassifyCode(pkg, code, status) == CodeRetryLater {
		return &sdkerrors.ServerError{Msg: msg, Code: code, AdmissionRefused: true}
	}
	return nil
}

// retryLater reports whether a refusal carrying code, a code of pkg's
// service, answered with status, may be retried later (see ClassifyCode).
func retryLater(pkg, code string, status connect.Code) bool {
	return ClassifyCode(pkg, code, status) == CodeRetryLater
}

// timestampWindowFromProto decodes a timestamp-skew refusal's window; nil
// when the refusal names none.
func timestampWindowFromProto(msg *authv1.TimestampWindow) *sdkerrors.TimestampWindow {
	if msg == nil {
		return nil
	}
	return &sdkerrors.TimestampWindow{ServerTimeMs: msg.GetServerTimeMs(), RecvWindowMs: msg.GetRecvWindowMs(), MaxFutureMs: msg.GetMaxFutureMs()}
}

// ladderLevelCause reads why a ladder order can't be placed from an order
// ErrorDetail: its cause_code in the form of the detail's code, and its
// level_index with presence kept, since 0 is the first order.
func ladderLevelCause(detail *orderv1.ErrorDetail) sdkerrors.LadderLevelCause {
	var cause sdkerrors.LadderLevelCause
	if detail.GetCauseCode() != orderv1.ErrorCode_ERROR_CODE_UNSPECIFIED {
		cause.CauseCode = ordercode.Name(detail.GetCauseCode())
	}
	if detail.LevelIndex != nil {
		index := detail.GetLevelIndex()
		cause.LevelIndex = &index
	}
	return cause
}

// isServerFailureCode reports a Connect code that says the server failed, not
// that it refused the request.
func isServerFailureCode(code connect.Code) bool {
	switch code {
	case connect.CodeInternal, connect.CodeUnknown, connect.CodeDataLoss, connect.CodeCanceled, connect.CodeUnavailable, connect.CodeDeadlineExceeded:
		return true
	}
	return false
}

// credentialRefusalCodes are the auth.v1 reasons the request's credentials
// were refused, an API key's or a session's, other than AUTH_TIMESTAMP_SKEW
// (a TimestampSkewError). They map to *AuthError, as the same refusal does
// over REST (HTTP 401 or 403) and as the bare unauthenticated answer that
// preceded them did.
var credentialRefusalCodes = map[authv1.AuthErrorCode]bool{
	authv1.AuthErrorCode_AUTH_AUTHENTICATION_REQUIRED: true,
	authv1.AuthErrorCode_AUTH_SESSION_ENDED:           true,
	authv1.AuthErrorCode_AUTH_SIGNATURE_INVALID:       true,
	authv1.AuthErrorCode_AUTH_MISSING_HEADERS:         true,
	authv1.AuthErrorCode_AUTH_KEY_EXPIRED:             true,
	authv1.AuthErrorCode_AUTH_KEY_DISABLED:            true,
	authv1.AuthErrorCode_AUTH_IP_NOT_ALLOWED:          true,
	authv1.AuthErrorCode_AUTH_API_KEY_NOT_ACCEPTED:    true,
	authv1.AuthErrorCode_AUTH_RECV_WINDOW_INVALID:     true,
	authv1.AuthErrorCode_AUTH_REPLAY_DETECTED:         true,
}

// protovalidateFieldPath renders a buf.validate field path the way order
// ErrorDetail violations name fields: "items[2].limit_gtc.price_ticks".
func protovalidateFieldPath(path *validate.FieldPath) string {
	var b strings.Builder
	for _, element := range path.GetElements() {
		if b.Len() > 0 {
			b.WriteByte('.')
		}
		b.WriteString(element.GetFieldName())
		switch subscript := element.GetSubscript().(type) {
		case *validate.FieldPathElement_Index:
			fmt.Fprintf(&b, "[%d]", subscript.Index)
		case *validate.FieldPathElement_BoolKey:
			fmt.Fprintf(&b, "[%t]", subscript.BoolKey)
		case *validate.FieldPathElement_IntKey:
			fmt.Fprintf(&b, "[%d]", subscript.IntKey)
		case *validate.FieldPathElement_UintKey:
			fmt.Fprintf(&b, "[%d]", subscript.UintKey)
		case *validate.FieldPathElement_StringKey:
			fmt.Fprintf(&b, "[%q]", subscript.StringKey)
		}
	}
	return b.String()
}

// TimestampSkewCode is the API-key authentication code for a signature
// timestamp outside the server's skew window.
const TimestampSkewCode = "TIMESTAMP_SKEW"

// isAuthLikeErrorCode reports whether a service error code refuses the
// caller's credentials or their scope. A sub-account policy code is one only
// when the status says so (permission_denied or unauthenticated, such as
// POLICY_SPOT_TRADE_DENY): a policy cap such as POLICY_MAX_NOTIONAL or
// POLICY_MAX_OPEN_ORDERS is invalid_argument, an order refusal like any
// other, and keeps its code on the APIError.
func isAuthLikeErrorCode(code string, status connect.Code) bool {
	if strings.Contains(code, "UNAUTHENTICATED") ||
		strings.Contains(code, "PERMISSION") ||
		strings.Contains(code, "API_KEY") ||
		strings.Contains(code, "WALLET_BINDING") {
		return true
	}
	return strings.Contains(code, "POLICY") &&
		(status == connect.CodePermissionDenied || status == connect.CodeUnauthenticated)
}

// Unrecognized code-only messages must not inherit generic quota retryability.
func isServiceCodeMessage(msg string) bool {
	if msg == "" || msg[0] < 'A' || msg[0] > 'Z' {
		return false
	}
	for _, r := range msg[1:] {
		switch {
		case r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '_':
		default:
			return false
		}
	}
	return true
}

func isRetryableAdmissionCode(code string) bool {
	switch strings.TrimPrefix(code, "ERROR_CODE_") {
	case "OVERLOADED", "SYSTEM_RATE_LIMITED", "RATE_LIMIT_EXCEEDED", "PRICE_LEVELS_EXHAUSTED", "CLIENT_ORDER_IDS_EXHAUSTED", "CLIENT_ORDER_ID_CAPACITY_REACHED", "MARKET_LADDER_LIMIT_EXCEEDED", "MARKET_TRIGGER_LIMIT_EXCEEDED", "MARKET_TWAP_LIMIT_EXCEEDED", "NEW_ACCOUNT_CAPACITY_REACHED", "REQUEST_RECEIPTS_EXHAUSTED", "RESERVATION_CAPACITY_REACHED", "TRIGGER_CAPACITY_REACHED", "TRIGGER_CONTROL_SHARE_EXHAUSTED", "TWAP_CAPACITY_REACHED":
		return true
	default:
		return false
	}
}

// isPriceBandRefusal reports whether code, the message of an unavailable
// answer to procedure, says that no price band is current: read again after a
// second. A message names no service, so only the price band read's own answer
// reads so: named by the answer to any other call, a write above all, the code
// proves nothing.
func isPriceBandRefusal(procedure, code string) bool {
	return procedure == marketdatav1connect.MarketDataServiceGetPriceBandProcedure && isPriceBandCode(code)
}

func isSpecificAdmissionRefusal(code string) bool {
	switch strings.TrimPrefix(code, "ERROR_CODE_") {
	case "FEE_SCHEDULE_UNAVAILABLE", "POLICY_UNAVAILABLE", "RATE_LIMIT_POLICY_UNAVAILABLE", "PAIR_BACKLOGGED", "CELL_BACKLOGGED", "SHARD_BACKLOGGED", "CELL_BOOK_FULL", "SETTLEMENT_BACKLOGGED", "ORDER_MODIFY_IN_PROGRESS", "ORDER_PLACEMENT_PENDING", "TRIGGER_CONTROLS_BUSY", "TRIGGER_CONTROL_IN_PROGRESS", "QUICKSWAP_ACCOUNT_OWNER_UNKNOWN":
		return true
	default:
		return false
	}
}

func isFinalResourceCode(code string) bool {
	switch strings.TrimPrefix(code, "ERROR_CODE_") {
	case "ORDER_SEQUENCE_EXHAUSTED", "TRIGGER_FIRE_LIMIT_REACHED", "QUICKSWAP_CAPACITY_REACHED", "ACCOUNT_RESERVATION_LIMIT_REACHED", "TRIGGER_LIMIT_EXCEEDED":
		return true
	default:
		return false
	}
}
