package wire

import (
	"strconv"
	"strings"

	"buf.build/gen/go/bufbuild/protovalidate/protocolbuffers/go/buf/validate"
	"connectrpc.com/connect"
	aiv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/ai/v1"
	alertsv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/alerts/v1"
	authv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/auth/v1"
	lifecyclev1 "github.com/Fabric-Labs/polyester-sdk-go/gen/chain/lifecycle/v1"
	withdrawv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/chain/withdraw/v1"
	claimsv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/claims/v1"
	integratorsv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/integrators/v1"
	ledgerrdv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/ledger/read/v1"
	lendingv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/lending/v1"
	marketdatav1 "github.com/Fabric-Labs/polyester-sdk-go/gen/marketdata/v1"
	"github.com/Fabric-Labs/polyester-sdk-go/gen/marketdata/v1/marketdatav1connect"
	marketoverviewv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/marketoverview/v1"
	notificationsv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/notifications/v1"
	orderbookv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/orderbook/v1"
	orderv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/orders/v1"
	"github.com/Fabric-Labs/polyester-sdk-go/gen/orders/v1/ordersv1connect"
	ratelimitv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/polyester/ratelimit/v1"
	strategiesv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/strategies/v1"
	quickswapv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/swap/quickswap/v1"
	swapv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/swap/v1"
	transferv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/transfer/v1"
	"github.com/Fabric-Labs/polyester-sdk-go/internal/ordercode"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
)

// CodeOutcome is what a reply carrying a service's typed error code says
// about the call, where the code alone decides it.
type CodeOutcome int

const (
	// CodeServiceReading: the code's own service mapping decides, as it
	// does for any other code.
	CodeServiceReading CodeOutcome = iota
	// CodeRetryLater: the server decided, and changed nothing; the same
	// request may succeed later.
	CodeRetryLater
	// CodeOutcomeUnknown: the call may have been applied.
	CodeOutcomeUnknown
)

// Proto packages whose ErrorDetail names a service's error code. The triggers
// service answers with orders.v1 details.
const (
	ordersPackage         = "orders.v1"
	withdrawPackage       = "chain.withdraw.v1"
	transferPackage       = "transfer.v1"
	ledgerPackage         = "ledger.read.v1"
	claimsPackage         = "claims.v1"
	alertsPackage         = "alerts.v1"
	aiPackage             = "ai.v1"
	swapPackage           = "swap.v1"
	quickSwapPackage      = "swap.quickswap.v1"
	strategiesPackage     = "strategies.v1"
	notificationsPackage  = "notifications.v1"
	marketOverviewPackage = "marketoverview.v1"
	marketDataPackage     = "marketdata.v1"
	orderBookPackage      = "orderbook.v1"
	authPackage           = "auth.v1"
)

// sharedAnyStatusRefusal reports whether code is an orders refusal that is
// retryable under any status (retryableRefusalCodes) and that a service other
// than orders (and triggers, which answer with the orders codes) also
// defines, by its name without the ERROR_CODE_ prefix: such a code an answer
// names without its service can be the other service's, which is not
// retryable so.
func sharedAnyStatusRefusal(code string) bool {
	name := strings.TrimPrefix(code, "ERROR_CODE_")
	if !retryableRefusalCodes[ordersPackage][name] {
		return false
	}
	for pkg, enums := range serviceCodes {
		if pkg == ordersPackage {
			continue
		}
		for _, enum := range enums {
			if _, ok := enum["ERROR_CODE_"+name]; ok {
				return true
			}
			if _, ok := enum[name]; ok {
				return true
			}
		}
	}
	return false
}

// serviceCodes holds every code each package's error enums name.
var serviceCodes = map[string][]map[string]int32{
	ordersPackage:         {orderv1.ErrorCode_value},
	withdrawPackage:       {withdrawv1.ErrorCode_value},
	transferPackage:       {transferv1.ErrorCode_value},
	ledgerPackage:         {ledgerrdv1.ErrorCode_value},
	claimsPackage:         {claimsv1.ErrorCode_value},
	alertsPackage:         {alertsv1.ErrorCode_value},
	aiPackage:             {aiv1.ErrorCode_value},
	swapPackage:           {swapv1.ErrorCode_value},
	quickSwapPackage:      {quickswapv1.ErrorCode_value},
	strategiesPackage:     {strategiesv1.ErrorCode_value},
	notificationsPackage:  {notificationsv1.ErrorCode_value},
	marketOverviewPackage: {marketoverviewv1.ErrorCode_value},
	// The price band codes among these are the price band read's alone: in a
	// REST problem (RESTCodeService), and as a ConnectRPC message with no
	// detail (isPriceBandRefusal).
	marketDataPackage: {marketdatav1.ErrorCode_value},
	orderBookPackage:  {orderbookv1.ErrorCode_value},
	authPackage:       {authv1.AuthErrorCode_value, authv1.ProfileErrorCode_value},
}

// genericOutcomeUnknownCodes are the generic set: generic codes with which a
// service can answer a write it may already have applied. From its own
// service such a code is an unknown outcome under any status, over ConnectRPC
// and REST alike, and both mappings read it before anything else an answer
// carries (see IsGenericOutcomeUnknownCode). Named per service, without the
// ERROR_CODE_ prefix; the triggers service answers with the orders codes.
var genericOutcomeUnknownCodes = map[string]map[string]bool{
	ordersPackage: {"UPSTREAM_ERROR": true, "UNAVAILABLE": true, "INTERNAL_ERROR": true},
	// The withdraw contract says to send the same withdrawal again with the
	// same idempotency key on each of these: an earlier attempt may have
	// moved the funds.
	withdrawPackage: {
		"SERVICE_UNAVAILABLE": true, "INTERNAL_ERROR": true,
		"CONFLICT": true, "FUNDS_LOCK_CONFLICT": true, "WITHDRAWAL_UNRESOLVED": true,
		"ACCOUNT_SHARD_UNAVAILABLE": true, "CAPITAL_VIEW_UNAVAILABLE": true,
		"DESTINATION_VALIDATION_UNAVAILABLE": true, "FEE_UNAVAILABLE": true,
		"STEP_UP_UNAVAILABLE": true, "SUPPLY_UNAVAILABLE": true,
	},
	// So does the internal transfer contract on these.
	transferPackage: {
		"SERVICE_UNAVAILABLE": true, "INTERNAL_ERROR": true, "FUNDS_LOCK_CONFLICT": true,
		"ACCOUNT_SHARD_UNAVAILABLE": true, "CAPITAL_VIEW_UNAVAILABLE": true, "STEP_UP_UNAVAILABLE": true,
	},
	claimsPackage: {"INTERNAL_ERROR": true},
	// A Swap request whose time limit passed: an earlier attempt with the same
	// idempotency key may have created the Swap, and a late cancel may still
	// apply.
	swapPackage:       {"SERVICE_UNAVAILABLE": true, "REQUEST_DEADLINE_EXCEEDED": true},
	aiPackage:         {"SERVICE_UNAVAILABLE": true},
	strategiesPackage: {"SERVICE_UNAVAILABLE": true},
	// The price alert service can answer it after its write committed.
	alertsPackage: {"SERVICE_UNAVAILABLE": true},
}

// IsGenericOutcomeUnknownCode reports whether code, with or without its
// ERROR_CODE_ prefix, is in the generic set of the service whose details are
// in proto package pkg: an unknown outcome whatever status answered it and
// whatever else the answer carries. Over ConnectRPC pkg is the typed
// detail's package; over REST it is the service the request path names
// (see RESTCodeService). The same name from any other service is not
// generic.
func IsGenericOutcomeUnknownCode(pkg, code string) bool {
	return genericOutcomeUnknownCodes[pkg][strings.TrimPrefix(code, "ERROR_CODE_")]
}

// IsFinalOrderCode reports whether code, with or without its ERROR_CODE_
// prefix, is one of the five order codes the contract marks final, answered
// by the service whose details are in proto package pkg: the orders service
// or the triggers service, which shares its codes. From them such a code is
// the server's refusal, not retryable, under any status and over ConnectRPC
// and REST alike: an admission limit the service checks before it writes
// anything, so no status makes it an unknown outcome. From any other
// service the name is unrecognised.
func IsFinalOrderCode(pkg, code string) bool {
	return pkg == ordersPackage && isFinalResourceCode(code)
}

// FinalOrderCode returns the code of an encoded orders.v1.ErrorDetail when
// it is one of the five final order codes (see IsFinalOrderCode), or "".
func FinalOrderCode(detailType string, value []byte) string {
	if detail, ok := decodeServiceDetail(detailType, value).(*orderv1.ErrorDetail); ok && isFinalResourceCode(detail.GetCode().String()) {
		return detail.GetCode().String()
	}
	return ""
}

// typedDetailCode reads the code of a decoded service ErrorDetail: the proto
// package of the service that answers with it, and the code as the mapped
// error carries it.
func typedDetailCode(detail any) (pkg, code string, ok bool) {
	switch d := detail.(type) {
	case *orderv1.ErrorDetail:
		return ordersPackage, ordercode.Name(d.GetCode()), true
	case *withdrawv1.ErrorDetail:
		return withdrawPackage, d.GetCode().String(), true
	case *transferv1.ErrorDetail:
		return transferPackage, d.GetCode().String(), true
	case *ledgerrdv1.ErrorDetail:
		return ledgerPackage, d.GetCode().String(), true
	case *claimsv1.ErrorDetail:
		return claimsPackage, d.GetCode().String(), true
	case *alertsv1.ErrorDetail:
		return alertsPackage, d.GetCode().String(), true
	}
	return serviceDetailCode(detail)
}

// unavailableStatusCodes are the codes whose contract status is HTTP 503,
// ConnectRPC unavailable. TestUnavailableStatusCodesAreTheContracts checks
// them against the contract's code table.
var unavailableStatusCodes = map[string]bool{
	"ACCOUNT_ROUTING_INVALID":                true,
	"ACCOUNT_SHARD_UNAVAILABLE":              true,
	"AUCTION_STALE":                          true,
	"AUCTION_UNKNOWN":                        true,
	"BATCH_OUTCOME_UNAVAILABLE":              true,
	"CAPITAL_VIEW_UNAVAILABLE":               true,
	"CELL_BACKLOGGED":                        true,
	"CELL_BOOK_FULL":                         true,
	"DESTINATION_VALIDATION_UNAVAILABLE":     true,
	"FEE_SCHEDULE_UNAVAILABLE":               true,
	"FEE_UNAVAILABLE":                        true,
	"INDEX_PRICE_STALE":                      true,
	"LENDING_POOL_UNAVAILABLE":               true,
	"ORDER_MODIFY_IN_PROGRESS":               true,
	"ORDER_PLACEMENT_PENDING":                true,
	"PAIR_BACKLOGGED":                        true,
	"POLICY_UNAVAILABLE":                     true,
	"PRICE_BAND_STALE":                       true,
	"PRICE_BAND_UNKNOWN":                     true,
	"QUICKSWAP_ACCOUNT_OWNER_UNKNOWN":        true,
	"QUICKSWAP_BROKER_ACCOUNT_UNAVAILABLE":   true,
	"QUICKSWAP_BROKER_FEE_TERMS_UNAVAILABLE": true,
	"RATE_LIMIT_POLICY_UNAVAILABLE":          true,
	"SERVICE_UNAVAILABLE":                    true,
	"SETTLEMENT_BACKLOGGED":                  true,
	"SHARD_BACKLOGGED":                       true,
	"STEP_UP_UNAVAILABLE":                    true,
	"SUPPLY_UNAVAILABLE":                     true,
	"TRIGGER_CONTROLS_BUSY":                  true,
	"TRIGGER_CONTROL_IN_PROGRESS":            true,
	"UNAVAILABLE":                            true,
	"UPSTREAM_ERROR":                         true,
}

// unavailableRefusalServices are the services whose code, answered with its
// own unavailable status, is a refusal that changed nothing: those whose
// codes the contract's code table gives a status (orders and triggers,
// withdraw, internal transfers, ledger, and the market data and order book
// reads). The other services' codes, auth, claims and alerts codes included,
// read as their mappings read them.
var unavailableRefusalServices = map[string]bool{
	ordersPackage:     true,
	withdrawPackage:   true,
	transferPackage:   true,
	ledgerPackage:     true,
	marketDataPackage: true,
	orderBookPackage:  true,
}

// retryableRefusalCodes are refusals that changed nothing and may be retried,
// read so only from the service that defines them.
var retryableRefusalCodes = map[string]map[string]bool{
	ordersPackage: {
		"ACCOUNT_REPAIRING": true, "BORROW_CAPACITY_UNAVAILABLE": true, "CAPITAL_VIEW_UNAVAILABLE": true,
		"INDEX_PRICE_STALE": true, "LENDING_POOL_UNAVAILABLE": true, "REQUEST_DEADLINE_EXCEEDED": true,
		"REQUEST_TIMESTAMP_AHEAD": true,
	},
	transferPackage: {"DUST_BUSY": true},
}

// attemptRefusedCodes are refusals of one attempt alone, under any status: a
// request whose time limit passed before it was committed. This attempt moved
// no funds and changed nothing, but an earlier one with the same idempotency
// key may have moved them, so the same request is sent again with the same
// key, never a new one. ConnectRPC answers them deadline_exceeded and REST
// HTTP 503. The orders code of the same name is in retryableRefusalCodes.
var attemptRefusedCodes = map[string]map[string]bool{
	withdrawPackage: {"REQUEST_DEADLINE_EXCEEDED": true},
	transferPackage: {"REQUEST_DEADLINE_EXCEEDED": true},
}

// IsAttemptRefusedCode reports whether code, with or without its ERROR_CODE_
// prefix, refuses one attempt alone, answered by the service whose details are
// in proto package pkg (see attemptRefusedCodes).
func IsAttemptRefusedCode(pkg, code string) bool {
	return attemptRefusedCodes[pkg][strings.TrimPrefix(code, "ERROR_CODE_")]
}

// AttemptRefusedCode returns the code of an encoded detail when it refuses
// one attempt alone (see IsAttemptRefusedCode), or "".
func AttemptRefusedCode(detailType string, value []byte) string {
	if pkg, code, ok := typedDetailCode(decodeServiceDetail(detailType, value)); ok && IsAttemptRefusedCode(pkg, code) {
		return code
	}
	return ""
}

// ClassifyCode says what a reply carrying code, a code that the error enums
// of the service whose details are in proto package pkg name, says about the
// call, where the code alone decides it. status is the ConnectRPC code of the
// reply (for REST, as AnswerCode names the HTTP status).
//
//   - A code ending in _OUTCOME_UNKNOWN, or a generic code of
//     genericOutcomeUnknownCodes, is an unknown outcome under any status.
//     Both mappings read these first, before they ask anything else.
//   - A code whose own contract status is unavailable, answered unavailable,
//     changed nothing and may be retried, except ACCOUNT_ROUTING_INVALID,
//     which the contract marks not retryable.
//   - A code of attemptRefusedCodes may be retried with the same request,
//     under any status.
//   - Claims CONFLICT answered aborted ("Retry the request.") and
//     CLAIM_TEMPORARILY_UNAVAILABLE ("Please try again later.") may be
//     retried, as may a code of retryableRefusalCodes answered with any
//     status but unavailable.
//
// Any other code, and any code under another status, reads as its service's
// mapping reads it (CodeServiceReading).
func ClassifyCode(pkg, code string, status connect.Code) CodeOutcome {
	name := strings.TrimPrefix(code, "ERROR_CODE_")
	switch {
	case strings.HasSuffix(name, "_OUTCOME_UNKNOWN") || genericOutcomeUnknownCodes[pkg][name]:
		return CodeOutcomeUnknown
	case attemptRefusedCodes[pkg][name]:
		return CodeRetryLater
	case status == connect.CodeUnavailable && unavailableRefusalServices[pkg] &&
		unavailableStatusCodes[name] && name != "ACCOUNT_ROUTING_INVALID":
		return CodeRetryLater
	case pkg == claimsPackage && (name == "CLAIM_TEMPORARILY_UNAVAILABLE" || (name == "CONFLICT" && status == connect.CodeAborted)):
		return CodeRetryLater
	case status != connect.CodeUnavailable && retryableRefusalCodes[pkg][name]:
		return CodeRetryLater
	}
	return CodeServiceReading
}

// AnswerCode is the ConnectRPC code ClassifyCode reads for an HTTP status:
// unavailable for 503, aborted for 409, and internal for any other 5xx.
// Any other status names none (0).
func AnswerCode(status int) connect.Code {
	switch {
	case status == 503:
		return connect.CodeUnavailable
	case status == 409:
		return connect.CodeAborted
	case status >= 500:
		return connect.CodeInternal
	}
	return 0
}

// RESTCodeService resolves a REST problem code from the request path: the
// proto package of the service procedure names (a URL path ending
// "/package.Service/Method"), and whether that service's error enums name
// the code. A code the service does not name, or any code of a path that
// names no service with typed codes, is unrecognised: never read as another
// service's code. The triggers service shares the orders service's codes. The
// price band and auction codes are recognised only from the read that answers
// them, never from another market data call (marketReadAnswers).
func RESTCodeService(procedure, code string) (pkg string, recognised bool) {
	pkg = ProcedurePackage(procedure)
	if isPriceBandRoute(procedure) {
		pkg = marketDataPackage
	}
	if name := strings.TrimPrefix(code, "ERROR_CODE_"); (isPriceBandCode(name) || isAuctionCode(name)) && !marketReadAnswers(procedure, pkg, name) {
		return pkg, false
	}
	return pkg, pkg != "" && namesCode(pkg, code)
}

// isPriceBandCode reports whether code is one the price band read answers
// unavailable when no band is current.
func isPriceBandCode(code string) bool {
	return code == "PRICE_BAND_STALE" || code == "PRICE_BAND_UNKNOWN"
}

// isAuctionCode reports whether code is one the auction read answers
// unavailable when no auction state is current.
func isAuctionCode(code string) bool {
	return code == "AUCTION_STALE" || code == "AUCTION_UNKNOWN"
}

// marketReadAnswers reports whether procedure is a read that answers code, a
// code of the market data or order book service pkg: the price band read for
// its codes, over its procedure or its REST route, the auction read for its
// own, and any read of pkg's service for another. Named by the answer to any
// other call, or to one not known, a write above all, the code proves nothing,
// even in a typed detail.
func marketReadAnswers(procedure, pkg, code string) bool {
	called := strings.TrimRight(procedure, "/")
	switch {
	case isPriceBandCode(code):
		return isPriceBandRoute(procedure) || strings.HasSuffix(called, marketdatav1connect.MarketDataServiceGetPriceBandProcedure)
	case isAuctionCode(code):
		return strings.HasSuffix(called, marketdatav1connect.MarketDataServiceGetAuctionProcedure)
	}
	return ProcedurePackage(procedure) == pkg
}

// isPriceBandRoute reports whether path is the price band read's REST route,
// GET /v1/spot/markets/{symbol}/price-band, the one that answers market
// data's codes.
func isPriceBandRoute(path string) bool {
	parts := strings.Split(strings.Trim(path, "/"), "/")
	n := len(parts)
	return n >= 5 && parts[n-5] == "v1" && parts[n-4] == "spot" && parts[n-3] == "markets" &&
		parts[n-2] != "" && parts[n-1] == "price-band"
}

// statusEchoCodes are status names a REST problem can carry as its code
// without naming any service's code: the generic echo of its status, which
// says no more than the status does.
var statusEchoCodes = map[string]bool{
	"UNAVAILABLE":       true,
	"DEADLINE_EXCEEDED": true,
	"ABORTED":           true,
	"INTERNAL":          true,
	"UNKNOWN":           true,
	"DATA_LOSS":         true,
}

// IsStatusEchoCode reports whether a REST problem code only echoes a status.
func IsStatusEchoCode(code string) bool { return statusEchoCodes[code] }

// namesCode reports whether one of pkg's error enums names code, with or
// without its ERROR_CODE_ or AUTH_ prefix.
func namesCode(pkg, code string) bool {
	name := strings.TrimPrefix(code, "ERROR_CODE_")
	for _, enum := range serviceCodes[pkg] {
		for _, candidate := range []string{name, "ERROR_CODE_" + name, "AUTH_" + name} {
			if _, ok := enum[candidate]; ok {
				return true
			}
		}
	}
	return false
}

// ProcedurePackage returns the proto package whose ErrorDetail the service
// of procedure (a URL path ending "/package.Service/Method") answers with,
// or "" for a service with no typed error code.
func ProcedurePackage(procedure string) string {
	pkg := calledPackage(procedure)
	if pkg == "triggers.v1" {
		return ordersPackage
	}
	if _, ok := serviceCodes[pkg]; !ok {
		return ""
	}
	return pkg
}

// calledPackage is the proto package of the service procedure calls, "" for a
// path that names none.
func calledPackage(procedure string) string {
	parts := strings.Split(strings.TrimRight(procedure, "/"), "/")
	if len(parts) < 2 {
		return ""
	}
	service := parts[len(parts)-2]
	dot := strings.LastIndexByte(service, '.')
	if dot < 0 {
		return ""
	}
	return service[:dot]
}

// isForeignDetail reports whether detail is another service's than the one
// procedure calls. Its type name says so, whether or not this SDK can name its
// code. The triggers service's own details include the orders ones.
// Authentication, rate-limit, request-size and request-validation details
// belong to no service: every one answers them. False when the call is not
// known (""), and for a type this SDK does not know that is no ErrorDetail. One
// with no code, or whose bytes do not decode, is another service's still.
func isForeignDetail(detail *connect.ErrorDetail, procedure string) bool {
	name := detail.Type()
	if procedure == "" || name == "auth.v1.AuthErrorDetail" {
		return false
	}
	for _, shared := range []string{"polyester.", "buf.", "google."} {
		if strings.HasPrefix(name, shared) {
			return false
		}
	}
	for _, own := range []string{ProcedurePackage(procedure), calledPackage(procedure)} {
		if own != "" && strings.HasPrefix(name, own+".") {
			return false
		}
	}
	_, err := detail.Value()
	return err == nil || strings.HasSuffix(name, "ErrorDetail") || isKnownDetail(name)
}

// isKnownDetail reports whether this SDK reads error details of type name.
// One whose bytes do not decode is a malformed answer that could have said
// anything.
func isKnownDetail(name string) bool {
	switch name {
	case "polyester.api.v1.RequestErrorDetail", "transfer.v1.DustNotEligibleDetail":
		return true
	}
	return decodeServiceDetail(name, nil) != nil
}

// codeNumber is the number of the code a decoded error detail carries, 0 for
// one that carries none.
func codeNumber(detail proto.Message) int32 {
	if detail == nil {
		return 0
	}
	message := detail.ProtoReflect()
	field := message.Descriptor().Fields().ByName("code")
	if field == nil || field.Kind() != protoreflect.EnumKind {
		return 0
	}
	return int32(message.Get(field).Enum())
}

// isBatchBacklog reports whether code, an orders code, refuses the whole batch
// create or cancel procedure calls because of a backlog: other items may be in
// effect, so the outcome is unknown. From a single-order call the same code is
// a refusal that changed nothing.
func isBatchBacklog(procedure string, code orderv1.ErrorCode) bool {
	switch code {
	case orderv1.ErrorCode_ERROR_CODE_PAIR_BACKLOGGED, orderv1.ErrorCode_ERROR_CODE_CELL_BACKLOGGED, orderv1.ErrorCode_ERROR_CODE_SHARD_BACKLOGGED:
		return strings.HasSuffix(procedure, ordersv1connect.OrdersServiceBatchCreateOrdersProcedure) ||
			strings.HasSuffix(procedure, ordersv1connect.OrdersServiceBatchCancelOrdersProcedure)
	}
	return false
}

// outcomeUnknownCode is the code with which procedure, an order or trigger
// write, says that its own outcome is unknown, unspecified for any other call.
func outcomeUnknownCode(procedure string) orderv1.ErrorCode {
	service, method, _ := strings.Cut(strings.Trim(procedure, "/"), "/")
	switch {
	case service == "triggers.v1.TriggersService" && strings.HasPrefix(method, "Create"):
		return orderv1.ErrorCode_ERROR_CODE_TRIGGER_CREATE_OUTCOME_UNKNOWN
	case service == "triggers.v1.TriggersService":
		return orderv1.ErrorCode_ERROR_CODE_TRIGGER_CONTROL_OUTCOME_UNKNOWN
	case service != "orders.v1.OrdersService":
		return orderv1.ErrorCode_ERROR_CODE_UNSPECIFIED
	case strings.Contains(method, "Cancel"):
		return orderv1.ErrorCode_ERROR_CODE_ORDER_CANCEL_OUTCOME_UNKNOWN
	case strings.Contains(method, "Modify"), strings.Contains(method, "Replace"):
		return orderv1.ErrorCode_ERROR_CODE_ORDER_MODIFY_OUTCOME_UNKNOWN
	case strings.Contains(method, "Create"):
		return orderv1.ErrorCode_ERROR_CODE_ORDER_CREATE_OUTCOME_UNKNOWN
	}
	return orderv1.ErrorCode_ERROR_CODE_UNSPECIFIED
}

// serviceDetailCode reads the code of an ErrorDetail this package has no
// dedicated mapping for (ai, swap, QuickSwap, strategies, notifications,
// market overview, market data, order book, lending, lifecycle, integrator and
// profile details): the proto package it belongs to, and the code's enum name,
// or its number for a code this SDK cannot name.
func serviceDetailCode(detail any) (pkg, code string, ok bool) {
	switch detail.(type) {
	case *aiv1.ErrorDetail, *swapv1.ErrorDetail, *quickswapv1.ErrorDetail, *strategiesv1.ErrorDetail,
		*notificationsv1.ErrorDetail, *marketoverviewv1.ErrorDetail, *marketdatav1.ErrorDetail,
		*orderbookv1.ErrorDetail, *lendingv1.ErrorDetail, *lifecyclev1.ErrorDetail,
		*integratorsv1.IntegratorErrorDetail, *authv1.ProfileErrorDetail:
	default:
		return "", "", false
	}
	message := detail.(proto.Message).ProtoReflect()
	field := message.Descriptor().Fields().ByName("code")
	if field == nil || field.Kind() != protoreflect.EnumKind {
		return "", "", false
	}
	number := message.Get(field).Enum()
	code = strconv.Itoa(int(number))
	if value := field.Enum().Values().ByNumber(number); value != nil {
		code = string(value.Name())
	}
	return string(message.Descriptor().ParentFile().Package()), code, true
}

// restOnlyCodes are contract REST codes that no generated error enum names.
var restOnlyCodes = map[string]struct{}{
	"API_KEY_ACTION_DENY":                  {},
	"API_KEY_POLICY_NOT_FOUND":             {},
	"INVALID_BEFORE_TS_NS":                 {},
	"INVALID_DEPTH":                        {},
	"INVALID_END_TIME":                     {},
	"INVALID_LIMIT":                        {},
	"INVALID_OFFSET":                       {},
	"INVALID_ORDER_STATUS":                 {},
	"INVALID_PAGE_TOKEN":                   {},
	"INVALID_START_TIME":                   {},
	"INVALID_SYMBOL":                       {},
	"INVALID_TRIGGER_ID":                   {},
	"INVALID_TRIGGER_STATUS":               {},
	"ORDER_ID_REQUIRED":                    {},
	"REQUEST_TOO_LARGE":                    {},
	"ROLE_ACTION_DENY":                     {},
	"ROLE_SPOT_TRADE_DENY":                 {},
	"SDK_VERSION_UNSUPPORTED":              {},
	"SERVER_ERROR":                         {},
	"SUBACCOUNT_POLICY_DENY":               {},
	"TRAILING_STOP_ORDER_TYPE_UNSUPPORTED": {},
	"TRIGGER_ID_REQUIRED":                  {},
}

// IsPlaceholderCode reports whether code is an enum's zero value: "no code was
// provided", never a code of its own.
func IsPlaceholderCode(code string) bool {
	switch code {
	case "UNSPECIFIED", "ERROR_UNSPECIFIED", "ERROR_CODE_UNSPECIFIED", "AUTH_UNSPECIFIED":
		return true
	}
	return false
}

// isPlaceholderDetail reports whether a decoded service detail says nothing: no
// code and no backoff. Field violations alone name what to fix, not an outcome.
func isPlaceholderDetail(detail any) bool {
	switch d := detail.(type) {
	case *authv1.AuthErrorDetail:
		return d.GetCode() == authv1.AuthErrorCode_AUTH_UNSPECIFIED
	case *orderv1.ErrorDetail:
		return d.GetCode() == orderv1.ErrorCode_ERROR_CODE_UNSPECIFIED && proto.Size(d.GetRateLimit()) == 0
	case *withdrawv1.ErrorDetail:
		return d.GetCode() == 0
	case *transferv1.ErrorDetail:
		return d.GetCode() == 0
	case *ledgerrdv1.ErrorDetail:
		return d.GetCode() == 0
	case *claimsv1.ErrorDetail:
		return d.GetCode() == 0
	case *alertsv1.ErrorDetail:
		return d.GetCode() == 0
	case *ratelimitv1.RateLimitDetail:
		return proto.Size(d) == 0
	case *validate.Violations:
		return len(d.GetViolations()) == 0
	}
	if _, code, ok := serviceDetailCode(detail); ok {
		return code == "0" || strings.HasSuffix(code, "UNSPECIFIED")
	}
	return false
}

// futureCodeLabel returns the label of a code this SDK's enum can't name, or ""
// for any other detail. The detail's type shows that a service sent it, not what
// the code means: it could be a future refusal or a future unknown outcome.
func futureCodeLabel(detail any) string {
	known := true
	label := ""
	switch d := detail.(type) {
	case *authv1.AuthErrorDetail:
		_, known = authv1.AuthErrorCode_name[int32(d.GetCode())]
		label = d.GetCode().String()
	case *orderv1.ErrorDetail:
		_, known = orderv1.ErrorCode_name[int32(d.GetCode())]
		label = ordercode.Name(d.GetCode())
	case *withdrawv1.ErrorDetail:
		_, known = withdrawv1.ErrorCode_name[int32(d.GetCode())]
		label = d.GetCode().String()
	case *transferv1.ErrorDetail:
		_, known = transferv1.ErrorCode_name[int32(d.GetCode())]
		label = d.GetCode().String()
	case *ledgerrdv1.ErrorDetail:
		_, known = ledgerrdv1.ErrorCode_name[int32(d.GetCode())]
		label = d.GetCode().String()
	case *claimsv1.ErrorDetail:
		_, known = claimsv1.ErrorCode_name[int32(d.GetCode())]
		label = d.GetCode().String()
	case *alertsv1.ErrorDetail:
		_, known = alertsv1.ErrorCode_name[int32(d.GetCode())]
		label = d.GetCode().String()
	default:
		if _, code, ok := serviceDetailCode(detail); ok {
			if _, err := strconv.Atoi(code); err == nil {
				known, label = false, code
			}
		}
	}
	if known {
		return ""
	}
	return label
}

func hasFutureCode(detail any) bool { return futureCodeLabel(detail) != "" }

// CarriesContractCode reports whether an encoded error detail is a service detail
// with a code this SDK can name. One that is empty or undecodable proves nothing.
func CarriesContractCode(detailType string, value []byte) bool {
	detail := decodeServiceDetail(detailType, value)
	return detail != nil && !isPlaceholderDetail(detail) && !hasFutureCode(detail)
}

// OutcomeUnknownCode returns the code of an encoded order or claims detail
// (orders.v1.ErrorDetail or claims.v1.ErrorDetail) whose code ends in
// _OUTCOME_UNKNOWN, a write that may have applied, or "".
func OutcomeUnknownCode(detailType string, value []byte) string {
	var code string
	switch detail := decodeServiceDetail(detailType, value).(type) {
	case *orderv1.ErrorDetail:
		code = detail.GetCode().String()
	case *claimsv1.ErrorDetail:
		code = detail.GetCode().String()
	}
	if !strings.HasSuffix(code, "_OUTCOME_UNKNOWN") {
		return ""
	}
	return code
}

// ClaimID returns the claim an encoded claims.v1.ErrorDetail names, or "".
func ClaimID(detailType string, value []byte) string {
	if detail, ok := decodeServiceDetail(detailType, value).(*claimsv1.ErrorDetail); ok {
		return detail.GetClaimId()
	}
	return ""
}

// FutureCodeLabel returns the label of an encoded detail's code when this SDK's
// enum can't name it, or "". It is kept for diagnosis only.
func FutureCodeLabel(detailType string, value []byte) string {
	detail := decodeServiceDetail(detailType, value)
	if detail == nil {
		return ""
	}
	return futureCodeLabel(detail)
}

func decodeServiceDetail(detailType string, value []byte) proto.Message {
	var detail proto.Message
	switch detailType {
	case "auth.v1.AuthErrorDetail":
		detail = &authv1.AuthErrorDetail{}
	case "orders.v1.ErrorDetail":
		detail = &orderv1.ErrorDetail{}
	case "chain.withdraw.v1.ErrorDetail":
		detail = &withdrawv1.ErrorDetail{}
	case "transfer.v1.ErrorDetail":
		detail = &transferv1.ErrorDetail{}
	case "ledger.read.v1.ErrorDetail":
		detail = &ledgerrdv1.ErrorDetail{}
	case "claims.v1.ErrorDetail":
		detail = &claimsv1.ErrorDetail{}
	case "alerts.v1.ErrorDetail":
		detail = &alertsv1.ErrorDetail{}
	case "ai.v1.ErrorDetail":
		detail = &aiv1.ErrorDetail{}
	case "swap.v1.ErrorDetail":
		detail = &swapv1.ErrorDetail{}
	case "swap.quickswap.v1.ErrorDetail":
		detail = &quickswapv1.ErrorDetail{}
	case "strategies.v1.ErrorDetail":
		detail = &strategiesv1.ErrorDetail{}
	case "notifications.v1.ErrorDetail":
		detail = &notificationsv1.ErrorDetail{}
	case "marketoverview.v1.ErrorDetail":
		detail = &marketoverviewv1.ErrorDetail{}
	case "marketdata.v1.ErrorDetail":
		detail = &marketdatav1.ErrorDetail{}
	case "orderbook.v1.ErrorDetail":
		detail = &orderbookv1.ErrorDetail{}
	case "lending.v1.ErrorDetail":
		detail = &lendingv1.ErrorDetail{}
	case "chain.lifecycle.v1.ErrorDetail":
		detail = &lifecyclev1.ErrorDetail{}
	case "integrators.v1.IntegratorErrorDetail":
		detail = &integratorsv1.IntegratorErrorDetail{}
	case "auth.v1.ProfileErrorDetail":
		detail = &authv1.ProfileErrorDetail{}
	case "polyester.ratelimit.v1.RateLimitDetail":
		detail = &ratelimitv1.RateLimitDetail{}
	case "buf.validate.Violations":
		detail = &validate.Violations{}
	default:
		return nil
	}
	if proto.Unmarshal(value, detail) != nil {
		return nil
	}
	return detail
}

// IsRecognisedRESTCode reports whether the contract defines this REST problem
// code. A mutation's unknown outcome is recognised by its suffix, including one
// added to the contract after this SDK was generated.
func IsRecognisedRESTCode(code string) bool {
	if code == "" || IsPlaceholderCode(code) {
		return false
	}
	if _, ok := restOnlyCodes[code]; ok || strings.HasSuffix(code, "_OUTCOME_UNKNOWN") {
		return true
	}
	for _, name := range []string{code, "ERROR_CODE_" + code} {
		for _, enum := range []map[string]int32{orderv1.ErrorCode_value, withdrawv1.ErrorCode_value, transferv1.ErrorCode_value, ledgerrdv1.ErrorCode_value} {
			if _, ok := enum[name]; ok {
				return true
			}
		}
	}
	for _, name := range []string{code, "AUTH_" + code} {
		if _, ok := authv1.AuthErrorCode_value[name]; ok {
			return true
		}
	}
	return false
}

// IsAuthCode reports whether code, with or without its AUTH_ prefix, is an
// auth.v1 code: an authentication answer any service can give.
func IsAuthCode(code string) bool {
	_, ok := authv1.AuthErrorCode_value["AUTH_"+strings.TrimPrefix(code, "AUTH_")]
	return ok
}

// OrderPermissionCodeFromREST names a REST 401 or 403 problem code as the
// orders.v1.ErrorCode its ConnectRPC detail carries, such as
// API_KEY_SPOT_TRADE_DENY as ERROR_CODE_API_KEY_SPOT_TRADE_DENY. Codes no
// order ErrorCode names, auth codes, and the generic UNAUTHENTICATED and
// PERMISSION_DENIED are returned unchanged.
func OrderPermissionCodeFromREST(code string) string {
	if code == "" || code == "UNAUTHENTICATED" || code == "PERMISSION_DENIED" || strings.HasPrefix(code, "ERROR_CODE_") {
		return code
	}
	if _, auth := authv1.AuthErrorCode_value["AUTH_"+code]; auth {
		return code
	}
	if _, ok := orderv1.ErrorCode_value["ERROR_CODE_"+code]; ok {
		return "ERROR_CODE_" + code
	}
	return code
}

// ErrorCodeFromREST names a REST problem code as its typed ConnectRPC detail
// does: SAME_SOURCE_DESTINATION reads ERROR_CODE_SAME_SOURCE_DESTINATION when
// any service's ErrorCode (orders, withdraw, transfer, ledger) names it. A
// non-order code the auth service also names, such as INVALID_REQUEST, can't
// be told apart over REST and is returned unchanged, so errors.AuthErrorCode
// still reads it. A code none of them names is returned unchanged.
func ErrorCodeFromREST(code string) string {
	prefixed := code
	if !strings.HasPrefix(code, "ERROR_CODE_") {
		prefixed = "ERROR_CODE_" + code
	}
	// An order code reads as every order path names it.
	if _, ok := orderv1.ErrorCode_value[ordercode.FromName(code)]; ok {
		return ordercode.FromName(code)
	}
	if _, ok := authv1.AuthErrorCode_value["AUTH_"+code]; ok {
		return code
	}
	for _, enum := range []map[string]int32{withdrawv1.ErrorCode_value, transferv1.ErrorCode_value, ledgerrdv1.ErrorCode_value} {
		if _, ok := enum[prefixed]; ok {
			return prefixed
		}
	}
	// A claims code reads as its ConnectRPC detail names it; every
	// service's size refusal stays REQUEST_TOO_LARGE.
	if _, ok := claimsv1.ErrorCode_value[prefixed]; ok && prefixed != "ERROR_CODE_REQUEST_TOO_LARGE" {
		return prefixed
	}
	return code
}

// ClaimPayoutDelayCode is the full claims.v1 name of code, with or without
// its ERROR_CODE_ prefix, when it is ERROR_CODE_CLAIM_TEMPORARILY_UNAVAILABLE
// or ERROR_CODE_CLAIM_PAYOUT_UNAVAILABLE, and "" for any other code. The
// contract states what happened on both: nothing is paid now, and a claim
// already recorded is paid automatically ("Today's claim is kept and paid
// automatically once payouts resume."). So both are refusals with a known
// outcome, never an unknown one.
func ClaimPayoutDelayCode(code string) string {
	prefixed := "ERROR_CODE_" + strings.TrimPrefix(code, "ERROR_CODE_")
	switch prefixed {
	case claimsv1.ErrorCode_ERROR_CODE_CLAIM_TEMPORARILY_UNAVAILABLE.String(),
		claimsv1.ErrorCode_ERROR_CODE_CLAIM_PAYOUT_UNAVAILABLE.String():
		return prefixed
	}
	return ""
}

// IsRouteNotFoundMessage reports whether message is a router's own answer for a
// path it doesn't know.
func IsRouteNotFoundMessage(message string) bool {
	_, ok := routeNotFoundMessages[strings.ToLower(strings.TrimSpace(message))]
	return ok
}
