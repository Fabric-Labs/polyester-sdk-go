package codecs

import (
	"fmt"
	"math"
	"regexp"
	"slices"
	"sync"
	"time"
	"unicode/utf8"

	validate "buf.build/gen/go/bufbuild/protovalidate/protocolbuffers/go/buf/validate"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"

	"github.com/Fabric-Labs/polyester-sdk-go/errors"
	chaindepositv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/chain/deposit/v1"
	guardv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/chain/guard/v1"
	chainlifecyclev1 "github.com/Fabric-Labs/polyester-sdk-go/gen/chain/lifecycle/v1"
	chainwithdrawv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/chain/withdraw/v1"
	ledgerrdv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/ledger/read/v1"
	marketdatav1 "github.com/Fabric-Labs/polyester-sdk-go/gen/marketdata/v1"
	transferv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/transfer/v1"
	triggersv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/triggers/v1"
)

// TWAP, ladder and POV ranges, read from the public contract's validation
// rules on TwapTrigger, LadderTrigger, LadderRange, LadderPrices and
// PovTrigger. A bound the contract leaves out is the wire type's own. A value
// outside them is refused before sending.
var (
	TwapDurationMsMin, TwapDurationMsMax           = contractInt64Range(&triggersv1.TwapTrigger{}, "duration_ms")
	TwapSliceIntervalMsMin, TwapSliceIntervalMsMax = contractInt64Range(&triggersv1.TwapTrigger{}, "slice_interval_ms")
	// TwapSliceSizeVarianceBpsMin and TwapSliceSizeVarianceBpsMax bound a
	// TWAP's slice size variance (0 to 2000 basis points of the even slice).
	TwapSliceSizeVarianceBpsMin, TwapSliceSizeVarianceBpsMax = contractInt32Range(&triggersv1.TwapTrigger{}, "slice_size_variance_bps")
	// LadderLevelsMin and LadderLevelsMax bound a ladder range's number of
	// orders, both endpoints included (2 to 100).
	LadderLevelsMin, LadderLevelsMax = contractInt32Range(&triggersv1.LadderRange{}, "levels")
	// LadderPricesMin and LadderPricesMax bound the number of individually
	// chosen ladder prices (2 to 100).
	LadderPricesMin, LadderPricesMax = contractRepeatedItems(&triggersv1.LadderPrices{}, "price_ticks")
	// LadderRatioBpsMin and LadderRatioBpsMax bound an EXPONENTIAL ladder's
	// adjacent weight ratio in basis points (1000 to 100000). The contract
	// also refuses LadderRatioBpsEven, 10000, for which EVEN is the
	// distribution to use.
	LadderRatioBpsMin, LadderRatioBpsMax = contractUint32Range(contractFieldRules(&triggersv1.LadderTrigger{}, "ratio_bps").GetUint32())
	// PovParticipationRateBpsMin and PovParticipationRateBpsMax bound a POV's
	// target share of the eligible volume, in basis points (100 to 5000).
	PovParticipationRateBpsMin, PovParticipationRateBpsMax = contractInt32Range(&triggersv1.PovTrigger{}, "participation_rate_bps")
	// PovDurationMsMin and PovDurationMsMax bound a POV's duration, in
	// milliseconds (one minute to 24 hours).
	PovDurationMsMin, PovDurationMsMax = contractInt64Range(&triggersv1.PovTrigger{}, "duration_ms")
	// TrailingDistanceTicksMin is the smallest trailing stop distance in
	// ticks the contract takes (its gt 0 rule on trailing_distance_ticks).
	TrailingDistanceTicksMin, _ = contractInt64Range(&triggersv1.TrailingStopTrigger{}, "trailing_distance_ticks")
	// ModifyTrailingDistanceTicksMin is the smallest trailing distance in
	// ticks a trigger modify takes (its gt 0 rule on trailing_distance_ticks).
	ModifyTrailingDistanceTicksMin, _ = contractInt64Range(&triggersv1.ModifyTriggerRequest{}, "trailing_distance_ticks")
)

// LadderRatioBpsEven is the ratio the contract refuses on an EXPONENTIAL
// ladder (its not_in rule on ratio_bps): equal weights are EVEN.
const LadderRatioBpsEven = 10000

// LadderWeightsBpsTotal is the total of a CUSTOM ladder's weights, 100
// percent in basis points.
const LadderWeightsBpsTotal = 10000

// Page sizes and batch sizes, read from the public contract's validation
// rules. A value outside them is refused before sending.
var (
	// BatchInternalTransferLegsMin and BatchInternalTransferLegsMax bound the
	// number of legs of one BatchCreateInternalTransfers request, as the
	// contract's rule states them. The contract states no maximum, so
	// BatchInternalTransferLegsMax is math.MaxInt: the API takes up to 500
	// legs and refuses more itself.
	BatchInternalTransferLegsMin, BatchInternalTransferLegsMax = contractRepeatedItems(&transferv1.BatchCreateInternalTransfersRequest{}, "legs")
	// BatchSignProtectedActionsMin and BatchSignProtectedActionsMax bound the
	// actions of one BatchSignProtectedActions request, as the contract's rule
	// states them (repeated min_items and max_items on actions).
	BatchSignProtectedActionsMin, BatchSignProtectedActionsMax = contractRepeatedItems(&guardv1.BatchSignProtectedActionsRequest{}, "actions")
	// ListAccountFlowsLimitMax is the largest ListAccountFlows page.
	ListAccountFlowsLimitMax = contractUint32Max(&chainlifecyclev1.ListAccountFlowsRequest{}, "limit")
	// ListAccountFlowsFilterIDsMax is the most IDs one ListAccountFlows ID
	// filter (Polyester Chain, zipped asset or unified asset IDs) takes.
	_, ListAccountFlowsFilterIDsMax = contractRepeatedItems(&chainlifecyclev1.ListAccountFlowsRequest{}, "unified_asset_ids")
	// ListFlowsFilterValuesMax is the most entries one ListFlows or
	// ListAccountFlows kind or state filter takes, repeats included. It is
	// read from one field; a test checks that all four filters share it.
	_, ListFlowsFilterValuesMax = contractRepeatedItems(&chainlifecyclev1.ListAccountFlowsRequest{}, "flow_kinds")
	// DustQuoteSourceAssetIDsMax is the most balances one dust quote can
	// select (QuoteDustConversionRequest.source_asset_ids).
	_, DustQuoteSourceAssetIDsMax = contractRepeatedItems(&transferv1.QuoteDustConversionRequest{}, "source_asset_ids")
	// ListDustConversionsLimitMax is the largest ListDustConversions page.
	ListDustConversionsLimitMax = contractUint32Max(&transferv1.ListDustConversionsRequest{}, "limit")
	// ListStatementExportsLimitMax is the largest ListStatementExports page.
	ListStatementExportsLimitMax = contractUint32Max(&ledgerrdv1.ListStatementExportsRequest{}, "limit")
	// AssetInfoIDMin and AssetInfoIDMax bound each ListAssetInfo asset ID
	// (the items rule on asset_ids); AssetInfoIDsMax is the most IDs one
	// request takes.
	AssetInfoIDMin, AssetInfoIDMax = contractUint32Range(contractFieldRules(&marketdatav1.ListAssetInfoRequest{}, "asset_ids").GetRepeated().GetItems().GetUint32())
	_, AssetInfoIDsMax             = contractRepeatedItems(&marketdatav1.ListAssetInfoRequest{}, "asset_ids")
	// DepositChainIDMin is the smallest chain ID CreateDepositAddress takes
	// (its gt 0 rule on chain_id).
	DepositChainIDMin, _ = contractUint32Range(contractFieldRules(&chaindepositv1.CreateDepositAddressRequest{}, "chain_id").GetUint32())
)

// CheckAssetInfoIDs refuses asset IDs ListAssetInfo does not take with a
// *errors.ValidationError naming asset_ids: more than AssetInfoIDsMax IDs, or
// an ID outside AssetInfoIDMin..AssetInfoIDMax. No IDs means all assets.
func CheckAssetInfoIDs(ids []uint32) error {
	if len(ids) > AssetInfoIDsMax {
		return &errors.ValidationError{Msg: fmt.Sprintf("asset_ids takes at most %d IDs, got %d", AssetInfoIDsMax, len(ids))}
	}
	for i, id := range ids {
		if id < AssetInfoIDMin || id > AssetInfoIDMax {
			return &errors.ValidationError{Msg: fmt.Sprintf("asset_ids[%d] %d is outside %d..%d", i, id, AssetInfoIDMin, AssetInfoIDMax)}
		}
	}
	return nil
}

// StatementExportMaxPeriod is the longest period one statement export
// covers. The contract states it only as a CEL rule on
// CreateStatementExportRequest; a unit test rebuilds that rule from it.
const StatementExportMaxPeriod = 8784 * time.Hour

// FlowListMaxRange is the longest window, from start to end, one ListFlows
// or ListAccountFlows request reads. The contract states it only in the
// start_ms comment; a longer window is refused with
// ERROR_CODE_TIME_RANGE_TOO_LONG.
const FlowListMaxRange = HistoryListMaxRange

// HistoryListMaxRange is the longest window, both bounds inclusive, one
// history list reads per call: GetOrderHistory, GetUserTrades, ListTransfers
// and the flow lists. A longer one is refused with
// ERROR_CODE_TIME_RANGE_TOO_LONG.
const HistoryListMaxRange = 31 * 24 * time.Hour

// CheckContractString refuses value with a *errors.ValidationError when it
// breaks the contract's string rules on msg's field: its min_len and max_len
// in characters and its pattern. label names the field in the message.
func CheckContractString(msg proto.Message, field protoreflect.Name, value, label string) error {
	_, err := ContractStringViolation(msg, field, value, label)
	return err
}

// ContractStringViolation is CheckContractString that also returns the
// protovalidate rule ID of the rule value breaks first, as the API's request
// validation names it (string.min_len, string.max_len, string.pattern or
// string.in); "" with a nil error when value keeps them all.
func ContractStringViolation(msg proto.Message, field protoreflect.Name, value, label string) (ruleID string, err error) {
	rules := contractFieldRules(msg, field).GetString()
	if rules == nil {
		return "", nil
	}
	n := uint64(utf8.RuneCountInString(value))
	if rules.HasMinLen() && n < rules.GetMinLen() {
		if rules.GetMinLen() == 1 {
			return "string.min_len", &errors.ValidationError{Msg: label + " is required"}
		}
		return "string.min_len", &errors.ValidationError{Msg: fmt.Sprintf("%s must be at least %d characters", label, rules.GetMinLen())}
	}
	if rules.HasMaxLen() && n > rules.GetMaxLen() {
		return "string.max_len", &errors.ValidationError{Msg: fmt.Sprintf("%s must be at most %d characters", label, rules.GetMaxLen())}
	}
	if rules.HasPattern() && !contractPattern(rules.GetPattern()).MatchString(value) {
		return "string.pattern", &errors.ValidationError{Msg: fmt.Sprintf("%s must match %s", label, rules.GetPattern())}
	}
	if in := rules.GetIn(); len(in) > 0 && !slices.Contains(in, value) {
		return "string.in", &errors.ValidationError{Msg: fmt.Sprintf("%s must be one of %q; got %q", label, in, value)}
	}
	return "", nil
}

var contractPatterns sync.Map

func contractPattern(pattern string) *regexp.Regexp {
	if re, ok := contractPatterns.Load(pattern); ok {
		return re.(*regexp.Regexp)
	}
	re := regexp.MustCompile(pattern)
	contractPatterns.Store(pattern, re)
	return re
}

// CheckContractRepeated refuses a repeated field of n items with a
// *errors.ValidationError when n breaks the contract's min_items or
// max_items on msg's field. label names the field in the message.
func CheckContractRepeated(msg proto.Message, field protoreflect.Name, n int, label string) error {
	low, high := contractRepeatedItems(msg, field)
	if n < low || n > high {
		if high == math.MaxInt {
			return &errors.ValidationError{Msg: fmt.Sprintf("%s takes at least %d items, not %d", label, low, n)}
		}
		return &errors.ValidationError{Msg: fmt.Sprintf("%s takes %d to %d items, not %d", label, low, high, n)}
	}
	return nil
}

// CheckPageLimit refuses req with a *errors.ValidationError when its page
// limit breaks the public contract's rule on the request's limit field: above
// the rule's maximum, or below its minimum. A limit field with presence that
// is left unset is not checked: the server then applies its default page
// size. A limit field without presence is on the wire even at 0, so it is
// checked at 0 too; most such rules start at 0, where 0 asks for the default.
// A request without a limit field, or whose limit has no rule, passes.
func CheckPageLimit(req proto.Message) error {
	msg := req.ProtoReflect()
	field := msg.Descriptor().Fields().ByName("limit")
	if field == nil || field.Kind() != protoreflect.Uint32Kind || (field.HasPresence() && !msg.Has(field)) {
		return nil
	}
	rules := contractFieldRules(req, "limit").GetUint32()
	if rules == nil {
		return nil
	}
	value := uint32(msg.Get(field).Uint())
	low := uint32(0)
	switch bound := rules.GetGreaterThan().(type) {
	case *validate.UInt32Rules_Gte:
		low = bound.Gte
	case *validate.UInt32Rules_Gt:
		low = bound.Gt + 1
	}
	high := contractUint32Max(req, "limit")
	switch {
	case value > high:
		return &errors.ValidationError{Msg: fmt.Sprintf("limit %d exceeds %d", value, high)}
	case value < low && field.HasPresence():
		return &errors.ValidationError{Msg: fmt.Sprintf("limit %d is below %d; leave it unset for the server's default", value, low)}
	case value < low:
		return &errors.ValidationError{Msg: fmt.Sprintf("limit %d is below %d", value, low)}
	}
	return nil
}

func contractUint32Max(msg proto.Message, name protoreflect.Name) uint32 {
	rules := contractFieldRules(msg, name).GetUint32()
	switch bound := rules.GetLessThan().(type) {
	case *validate.UInt32Rules_Lte:
		return bound.Lte
	case *validate.UInt32Rules_Lt:
		return bound.Lt - 1
	}
	return math.MaxUint32
}

func contractUint32Range(rules *validate.UInt32Rules) (low, high uint32) {
	low, high = 0, math.MaxUint32
	switch bound := rules.GetGreaterThan().(type) {
	case *validate.UInt32Rules_Gte:
		low = bound.Gte
	case *validate.UInt32Rules_Gt:
		low = bound.Gt + 1
	}
	switch bound := rules.GetLessThan().(type) {
	case *validate.UInt32Rules_Lte:
		high = bound.Lte
	case *validate.UInt32Rules_Lt:
		high = bound.Lt - 1
	}
	return low, high
}

func contractRepeatedItems(msg proto.Message, name protoreflect.Name) (low, high int) {
	rules := contractFieldRules(msg, name).GetRepeated()
	low, high = 0, math.MaxInt
	if rules.HasMinItems() {
		low = int(rules.GetMinItems())
	}
	if rules.HasMaxItems() {
		high = int(rules.GetMaxItems())
	}
	return low, high
}

// withdrawIdempotencyKeyMinLen is the contract's min_len on a trading
// withdraw's idempotency_key, in characters. The key is signed as given.
var withdrawIdempotencyKeyMinLen = int32(contractFieldRules(&chainwithdrawv1.TradingWithdrawIntentPayload{}, "idempotency_key").GetString().GetMinLen())

// Dead-man-switch timeouts the contract accepts besides 0, which disarms
// it. The contract states this range only as a CEL rule on
// CancelAllAfterRequest; a unit test rebuilds that rule from these constants.
const (
	CancelAllAfterMinTimeoutSec = 10
	CancelAllAfterMaxTimeoutSec = 120
)

func contractFieldRules(msg proto.Message, name protoreflect.Name) *validate.FieldRules {
	field := msg.ProtoReflect().Descriptor().Fields().ByName(name)
	rules, _ := proto.GetExtension(field.Options(), validate.E_Field).(*validate.FieldRules)
	return rules
}

func contractInt64Range(msg proto.Message, name protoreflect.Name) (low, high int64) {
	rules := contractFieldRules(msg, name).GetInt64()
	low, high = math.MinInt64, math.MaxInt64
	switch bound := rules.GetGreaterThan().(type) {
	case *validate.Int64Rules_Gte:
		low = bound.Gte
	case *validate.Int64Rules_Gt:
		low = bound.Gt + 1
	}
	switch bound := rules.GetLessThan().(type) {
	case *validate.Int64Rules_Lte:
		high = bound.Lte
	case *validate.Int64Rules_Lt:
		high = bound.Lt - 1
	}
	return low, high
}

func contractInt32Range(msg proto.Message, name protoreflect.Name) (low, high int32) {
	rules := contractFieldRules(msg, name).GetInt32()
	low, high = math.MinInt32, math.MaxInt32
	switch bound := rules.GetGreaterThan().(type) {
	case *validate.Int32Rules_Gte:
		low = bound.Gte
	case *validate.Int32Rules_Gt:
		low = bound.Gt + 1
	}
	switch bound := rules.GetLessThan().(type) {
	case *validate.Int32Rules_Lte:
		high = bound.Lte
	case *validate.Int32Rules_Lt:
		high = bound.Lt - 1
	}
	return low, high
}

// requiredInRange returns *value when it is set and within low..high.
// Left out, a field is 0 on the wire, which these contract ranges refuse.
func requiredInRange[T int32 | int64](value *T, name, strategy string, low, high T) (T, error) {
	if value == nil {
		return 0, &errors.ValidationError{Msg: fmt.Sprintf("%s is required for a %s", name, strategy)}
	}
	if *value < low || *value > high {
		return 0, &errors.ValidationError{Msg: fmt.Sprintf("%s %d is outside %d..%d", name, *value, low, high)}
	}
	return *value, nil
}
