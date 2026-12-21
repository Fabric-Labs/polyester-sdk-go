package codecs

// The API's published order-check vectors, run against this SDK's own
// refusals.
//
// testdata/order_check_vectors.json is a copy of polyester-proto's
// descriptor/order-check-vectors.json (its "source" names the commit). Each
// vector is a wire request and the code, field path and rule ID the API
// answers for it. These tests build the same request through the SDK's
// encoders (CreateOrderToProto, PreviewOrderToProto, BatchCreateOrdersToProto,
// CreateTriggerToProto and CreateOcoToProto) and compare code, field path and
// rule ID only: messages are the SDK's own.
//
// Every vector has one outcome:
//   - match: the SDK refuses it before sending with the API's code, field path
//     and rule ID;
//   - sent: the SDK sends it for the API to answer, as a batch create item's
//     own mistake is (listed in vectorSent);
//   - not expressible: the SDK's inputs cannot state the request (listed in
//     vectorNotExpressible);
//   - mismatch: the SDK refuses it differently (listed in vectorMismatch).
//
// A vector whose outcome is not the one its list gives, a new vector not yet
// triaged, and a list entry that names no vector all fail. Each entry is the
// vector's "method:name" and a short reason. An enum number the API does not
// define (99) is given as a label that names nothing, the SDK's way to send an
// undefined value, and prices and quantities as decimals.

import (
	"encoding/json"
	stderrors "errors"
	"fmt"
	"os"
	"sort"
	"strconv"
	"strings"
	"testing"

	sdkerrors "github.com/Fabric-Labs/polyester-sdk-go/errors"
	"github.com/Fabric-Labs/polyester-sdk-go/models"
)

type orderCheckVector struct {
	Name      string         `json:"name"`
	Method    string         `json:"method"`
	Request   map[string]any `json:"request"`
	Code      string         `json:"code"`
	FieldPath string         `json:"field_path"`
	RuleID    string         `json:"rule_id"`
	Item      *int           `json:"item,omitempty"`
}

const (
	vectorPair       = "BTC-USDT"
	vectorPairID     = 1
	vectorBaseScale  = 8
	vectorQuoteScale = 6
	vectorPriceScale = 9
)

// vectorItemSent is why a batch create item's own mistake is sent.
const vectorItemSent = "an item's own mistake, sent for the API to reject that item"

// vectorSent lists the vectors the SDK sends for the API to answer:
// method:name and why.
var vectorSent = map[string]string{
	"BatchCreateOrders:side_missing":                      vectorItemSent,
	"BatchCreateOrders:base_quantity_zero":                vectorItemSent,
	"BatchCreateOrders:quote_debit_zero":                  vectorItemSent,
	"BatchCreateOrders:quote_proceeds_zero":               vectorItemSent,
	"BatchCreateOrders:client_order_id_format":            vectorItemSent,
	"BatchCreateOrders:sell_fee_in_base":                  vectorItemSent,
	"BatchCreateOrders:market_slippage_ticks_zero":        vectorItemSent,
	"BatchCreateOrders:market_slippage_bps_above_range":   vectorItemSent,
	"BatchCreateOrders:gtd_expiry_past":                   vectorItemSent,
	"BatchCreateOrders:gtd_expiry_missing":                vectorItemSent,
	"BatchCreateOrders:limit_price_zero":                  vectorItemSent,
	"BatchCreateOrders:take_profit_trigger_zero":          vectorItemSent,
	"BatchCreateOrders:take_profit_child_zero":            vectorItemSent,
	"BatchCreateOrders:stop_loss_trigger_zero":            vectorItemSent,
	"BatchCreateOrders:stop_loss_child_zero":              vectorItemSent,
	"BatchCreateOrders:trailing_distance_zero":            vectorItemSent,
	"BatchCreateOrders:trailing_distance_missing":         vectorItemSent,
	"BatchCreateOrders:trailing_slippage_ticks_zero":      vectorItemSent,
	"BatchCreateOrders:trailing_slippage_bps_zero":        vectorItemSent,
	"BatchCreateOrders:trailing_slippage_bps_above_range": vectorItemSent,
	"BatchCreateOrders:sell_trailing_with_maximum":        vectorItemSent,
	"BatchCreateOrders:buy_trailing_without_maximum":      vectorItemSent,
	"BatchCreateOrders:quantity_before_sell_base_fee":     vectorItemSent,
	"BatchCreateOrders:precise_fee_beside_generic_sizing": vectorItemSent,
	"BatchCreateOrders:leg_trigger_before_oco_shape":      vectorItemSent,
	"BatchCreateOrders:order_field_before_leg":            vectorItemSent,
	"BatchCreateOrders:quote_debit_on_sell":               vectorItemSent,
	"BatchCreateOrders:oco_without_stop":                  vectorItemSent,
	"BatchCreateOrders:execution_missing":                 vectorItemSent,
	"BatchCreateOrders:quote_proceeds_on_buy":             vectorItemSent,
	"BatchCreateOrders:quote_proceeds_with_attached_risk": vectorItemSent,
	"BatchCreateOrders:sizing_missing":                    vectorItemSent,
	"BatchCreateOrders:symbol_missing":                    vectorItemSent,
	"BatchCreateOrders:symbol_before_quantity":            vectorItemSent,
	"BatchCreateOrders:trailing_distance_bps_zero":        vectorItemSent,
	"BatchCreateOrders:trailing_distance_bps_above_range": vectorItemSent,
	"BatchCreateOrders:oco_without_take_profit":           vectorItemSent,
	"CreateOco:oco_legs_crossed":                          "the SDK does not check an OCO's leg prices against each other",
}

// vectorNotExpressible lists the vectors the SDK's inputs cannot state:
// method:name and why.
var vectorNotExpressible = map[string]string{
	"CreateOrder:take_profit_child_missing":       "a leg without a child is the SDK's market child",
	"PreviewOrder:take_profit_child_missing":      "a leg without a child is the SDK's market child",
	"BatchCreateOrders:take_profit_child_missing": "a leg without a child is the SDK's market child",
	"CreateOrder:stop_loss_child_missing":         "a child with no one execution is the SDK's market child",
	"PreviewOrder:stop_loss_child_missing":        "a child with no one execution is the SDK's market child",
	"BatchCreateOrders:stop_loss_child_missing":   "a child with no one execution is the SDK's market child",
	"BatchCreateOrders:batch_request_id_missing":  "the SDK generates a request ID for an empty one",
}

// vectorMismatch lists the vectors the SDK refuses differently today:
// method:name and what it answers.
var vectorMismatch = map[string]string{
	"CreateOrder:side_unknown":                                "SDK answers INVALID_SIDE, no violation",
	"PreviewOrder:side_unknown":                               "SDK answers INVALID_SIDE, no violation",
	"BatchCreateOrders:side_unknown":                          "SDK answers INVALID_SIDE, no violation",
	"CreateOrder:side_missing":                                "SDK answers INVALID_SIDE order.side / defined",
	"PreviewOrder:side_missing":                               "SDK answers INVALID_SIDE order.side / defined",
	"CreateOrder:fee_asset_unknown":                           "SDK refuses it with no code",
	"PreviewOrder:fee_asset_unknown":                          "SDK refuses it with no code",
	"BatchCreateOrders:fee_asset_unknown":                     "SDK refuses it with no code",
	"CreateOrder:stp_unknown":                                 "SDK answers INVALID_STP_MODE, no violation",
	"PreviewOrder:stp_unknown":                                "SDK answers INVALID_STP_MODE, no violation",
	"BatchCreateOrders:stp_unknown":                           "SDK answers INVALID_STP_MODE, no violation",
	"CreateOrder:market_reference_zero":                       "SDK answers BAD_PRICE, no violation",
	"PreviewOrder:market_reference_zero":                      "SDK answers BAD_PRICE, no violation",
	"BatchCreateOrders:market_reference_zero":                 "SDK answers BAD_PRICE, no violation",
	"CreateOrder:take_profit_source_unknown":                  "SDK answers TRIGGER_PRICE_SOURCE_UNSUPPORTED, no violation",
	"PreviewOrder:take_profit_source_unknown":                 "SDK answers TRIGGER_PRICE_SOURCE_UNSUPPORTED, no violation",
	"BatchCreateOrders:take_profit_source_unknown":            "SDK answers TRIGGER_PRICE_SOURCE_UNSUPPORTED, no violation",
	"CreateOrder:trailing_activation_negative":                "SDK answers TRIGGER_ACTIVATION_PRICE_INVALID, no violation",
	"PreviewOrder:trailing_activation_negative":               "SDK answers TRIGGER_ACTIVATION_PRICE_INVALID, no violation",
	"BatchCreateOrders:trailing_activation_negative":          "SDK answers TRIGGER_ACTIVATION_PRICE_INVALID, no violation",
	"CreateOrder:trailing_source_unknown":                     "SDK answers TRIGGER_PRICE_SOURCE_UNSUPPORTED, no violation",
	"PreviewOrder:trailing_source_unknown":                    "SDK answers TRIGGER_PRICE_SOURCE_UNSUPPORTED, no violation",
	"BatchCreateOrders:trailing_source_unknown":               "SDK answers TRIGGER_PRICE_SOURCE_UNSUPPORTED, no violation",
	"CreateOrder:trailing_limit_negative":                     "SDK refuses it with no code",
	"PreviewOrder:trailing_limit_negative":                    "SDK refuses it with no code",
	"BatchCreateOrders:trailing_limit_negative":               "SDK refuses it with no code",
	"CreateOrder:side_before_quantity":                        "SDK answers INVALID_SIDE, no violation",
	"PreviewOrder:side_before_quantity":                       "SDK answers INVALID_SIDE, no violation",
	"BatchCreateOrders:side_before_quantity":                  "SDK answers INVALID_SIDE, no violation",
	"BatchCreateOrders:quantity_before_unknown_fee":           "SDK refuses it with no code",
	"BatchCreateOrders:client_order_id_before_stp":            "SDK answers INVALID_STP_MODE, no violation",
	"CreateOrder:fee_before_market_reference":                 "SDK refuses it with no code",
	"PreviewOrder:fee_before_market_reference":                "SDK refuses it with no code",
	"BatchCreateOrders:fee_before_market_reference":           "SDK refuses it with no code",
	"CreateOrder:precise_stp_beside_generic_sizing":           "SDK answers INVALID_STP_MODE, no violation",
	"PreviewOrder:precise_stp_beside_generic_sizing":          "SDK answers INVALID_STP_MODE, no violation",
	"BatchCreateOrders:precise_stp_beside_generic_sizing":     "SDK answers INVALID_STP_MODE, no violation",
	"BatchCreateOrders:precise_price_beside_negative_display": "SDK refuses it with no code",
	"BatchCreateOrders:leg_child_before_source":               "SDK answers TRIGGER_PRICE_SOURCE_UNSUPPORTED, no violation",
	"BatchCreateOrders:trailing_distance_before_source":       "SDK answers TRIGGER_PRICE_SOURCE_UNSUPPORTED, no violation",
	"CreateOrder:negative_display":                            "SDK refuses it with no code",
	"PreviewOrder:negative_display":                           "SDK refuses it with no code",
	"BatchCreateOrders:negative_display":                      "SDK refuses it with no code",
	"CreateOrder:stop_loss_source_unknown":                    "SDK answers TRIGGER_PRICE_SOURCE_UNSUPPORTED, no violation",
	"PreviewOrder:stop_loss_source_unknown":                   "SDK answers TRIGGER_PRICE_SOURCE_UNSUPPORTED, no violation",
	"BatchCreateOrders:stop_loss_source_unknown":              "SDK answers TRIGGER_PRICE_SOURCE_UNSUPPORTED, no violation",
	"CreateOrder:symbol_missing":                              "SDK answers VALIDATION_ERROR order.symbol_id / required",
	"PreviewOrder:symbol_missing":                             "SDK answers VALIDATION_ERROR order.symbol_id / required",
	"CreateOrder:symbol_before_quantity":                      "SDK answers VALIDATION_ERROR order.symbol_id / required",
	"PreviewOrder:symbol_before_quantity":                     "SDK answers VALIDATION_ERROR order.symbol_id / required",
	"CreateOrder:symbol_before_side":                          "SDK answers VALIDATION_ERROR order.symbol_id / required",
	"PreviewOrder:symbol_before_side":                         "SDK answers VALIDATION_ERROR order.symbol_id / required",
	"BatchCreateOrders:symbol_before_side":                    "SDK answers INVALID_SIDE, no violation",
	"BatchCreateOrders:quantity_before_peg_offset":            "SDK answers INVALID_PEG items[1].peg / combination",
	"BatchCreateOrders:batch_too_large":                       "SDK answers BATCH_TOO_LARGE, no violation",
	"CreateTrigger:trigger_stop_sell_market_full_slippage":    "SDK answers MAX_SLIPPAGE_INVALID, no violation",
	"CreateTrigger:trigger_sell_fee_in_base":                  "SDK answers FEE_ASSET_NOT_ALLOWED, no violation",
	"CreateTrigger:trigger_trailing_sell_distance_full":       "SDK answers TRAILING_DISTANCE_INVALID, no violation",
	"CreateTrigger:trigger_twap_duration_short":               "SDK answers TWAP_DURATION_INVALID, no violation",
	"CreateTrigger:trigger_twap_interval_above_duration":      "SDK answers TWAP_INTERVAL_INVALID, no violation",
	"CreateTrigger:trigger_pov_side_unknown":                  "SDK answers INVALID_SIDE, no violation",
	"CreateTrigger:trigger_pov_side_missing":                  "SDK answers INVALID_SIDE, no violation",
	"CreateTrigger:trigger_pov_sell_fee_in_base":              "SDK answers FEE_ASSET_NOT_ALLOWED, no violation",
	"CreateTrigger:trigger_pov_fee_asset_unknown":             "SDK answers FEE_ASSET_INVALID, no violation",
	"CreateTrigger:trigger_pov_stp_unknown":                   "SDK answers INVALID_STP_MODE, no violation",
}

// errNotExpressible marks a request the SDK's inputs cannot state.
var errNotExpressible = stderrors.New("not expressible")

func loadOrderCheckVectors(t *testing.T) []orderCheckVector {
	t.Helper()
	raw, err := os.ReadFile("../testdata/order_check_vectors.json")
	if err != nil {
		t.Fatal(err)
	}
	var file struct {
		Source  string             `json:"source"`
		Vectors []orderCheckVector `json:"vectors"`
	}
	if err := json.Unmarshal(raw, &file); err != nil {
		t.Fatal(err)
	}
	if file.Source == "" || len(file.Vectors) == 0 {
		t.Fatal("the vendored vectors name no source or hold no vector")
	}
	return file.Vectors
}

func vectorKey(v orderCheckVector) string {
	return v.Method[strings.LastIndex(v.Method, "/")+1:] + ":" + v.Name
}

// vectorDecimal is scaled, a wire integer as text or a JSON number, as a
// decimal of scale places.
func vectorDecimal(scaled any, scale int) string {
	text := fmt.Sprint(scaled)
	negative := strings.HasPrefix(text, "-")
	digits := strings.TrimPrefix(text, "-")
	for len(digits) <= scale {
		digits = "0" + digits
	}
	out := digits[:len(digits)-scale]
	if frac := strings.TrimRight(digits[len(digits)-scale:], "0"); frac != "" {
		out += "." + frac
	}
	if negative && out != "0" {
		out = "-" + out
	}
	return out
}

// vectorLabel is an enum as the SDK's label: a wire name lowercased, an
// undefined number as a label that names nothing.
func vectorLabel(value any) string {
	return strings.ToLower(fmt.Sprint(value))
}

func vectorInt64(value any) int64 {
	n, err := strconv.ParseInt(fmt.Sprint(value), 10, 64)
	if err != nil {
		panic(err)
	}
	return n
}

func vectorPrice(value any) *models.PriceInput {
	price := models.PriceFromDecimal(vectorDecimal(value, vectorPriceScale))
	return &price
}

func vectorMap(value any) map[string]any {
	m, _ := value.(map[string]any)
	return m
}

// vectorUnknown refuses a request that names a field outside known.
func vectorUnknown(fields map[string]any, known ...string) error {
	allowed := map[string]bool{}
	for _, name := range known {
		allowed[name] = true
	}
	var extra []string
	for name := range fields {
		if !allowed[name] {
			extra = append(extra, name)
		}
	}
	if len(extra) > 0 {
		sort.Strings(extra)
		return fmt.Errorf("%w: no input for %v", errNotExpressible, extra)
	}
	return nil
}

// vectorLeg is an attached or OCO leg: its trigger price, and a limit child's
// price. The SDK has no child of its own: a leg without a limit price is a
// market child.
func vectorLeg(leg map[string]any) (models.RiskLegInput, error) {
	if err := vectorUnknown(leg, "triggerPriceTicks", "triggerPriceSource", "child"); err != nil {
		return models.RiskLegInput{}, err
	}
	child, ok := leg["child"].(map[string]any)
	if !ok {
		return models.RiskLegInput{}, fmt.Errorf("%w: a leg without a child is the SDK's market child", errNotExpressible)
	}
	var out models.RiskLegInput
	if ticks, ok := leg["triggerPriceTicks"]; ok {
		out.TriggerPrice = *vectorPrice(ticks)
	}
	if source, ok := leg["triggerPriceSource"]; ok {
		out.TriggerPriceSource = vectorLabel(source)
	}
	switch {
	case child["limitGtc"] != nil && child["marketIoc"] == nil:
		limit := vectorMap(child["limitGtc"])
		if err := vectorUnknown(limit, "priceTicks"); err != nil {
			return out, err
		}
		if ticks, ok := limit["priceTicks"]; ok {
			out.LimitPrice = vectorPrice(ticks)
		} else {
			return out, fmt.Errorf("%w: a limit child without a price", errNotExpressible)
		}
	case child["marketIoc"] != nil && child["limitGtc"] == nil:
		if len(vectorMap(child["marketIoc"])) > 0 {
			return out, fmt.Errorf("%w: a market child with fields", errNotExpressible)
		}
	default:
		return out, fmt.Errorf("%w: a child with no one execution is the SDK's market child", errNotExpressible)
	}
	return out, nil
}

func vectorTrailing(trailing map[string]any) (*models.TrailingStopInput, error) {
	if err := vectorUnknown(trailing, "trailingDistanceTicks", "trailingDistanceBps", "maxSlippageTicks", "maxSlippageBps",
		"activationPriceTicks", "limitPriceTicks", "triggerPriceSource"); err != nil {
		return nil, err
	}
	out := &models.TrailingStopInput{}
	if v, ok := trailing["trailingDistanceTicks"]; ok {
		n := vectorInt64(v)
		out.DistanceTicks = &n
	}
	if v, ok := trailing["trailingDistanceBps"]; ok {
		n := int32(vectorInt64(v))
		out.DistanceBps = &n
	}
	if v, ok := trailing["maxSlippageTicks"]; ok {
		n := vectorInt64(v)
		out.MaxSlippageTicks = &n
	}
	if v, ok := trailing["maxSlippageBps"]; ok {
		n := int32(vectorInt64(v))
		out.MaxSlippageBps = &n
	}
	if v, ok := trailing["activationPriceTicks"]; ok {
		out.ActivationPrice = vectorPrice(v)
	}
	if v, ok := trailing["limitPriceTicks"]; ok {
		out.LimitPrice = vectorPrice(v)
	}
	if v, ok := trailing["triggerPriceSource"]; ok {
		out.TriggerPriceSource = vectorLabel(v)
	}
	return out, nil
}

var vectorExecutions = map[string][2]string{
	"marketIoc": {"market", ""},
	"limitGtc":  {"limit", "gtc"},
	"limitIoc":  {"limit", "ioc"},
	"limitFok":  {"limit", "fok"},
	"limitGtd":  {"limit", "gtd"},
}

// vectorOrder is an OrderIntent as the SDK's create request.
func vectorOrder(intent map[string]any) (models.CreateOrderRequest, error) {
	var req models.CreateOrderRequest
	if err := vectorUnknown(intent, "symbolId", "side", "baseQtyScaled", "maxQuoteDebitScaled", "quoteProceedsScaled",
		"clientOrderId", "feeAsset", "selfTradePreventionMode", "attachedRisk", "peg",
		"marketIoc", "limitGtc", "limitIoc", "limitFok", "limitGtd"); err != nil {
		return req, err
	}
	if v, ok := intent["symbolId"]; ok {
		id := uint32(vectorInt64(v))
		req.SymbolID = &id
		if id == vectorPairID {
			pair := vectorPair
			req.Symbol = &pair
		}
	}
	if v, ok := intent["side"]; ok {
		req.Side = vectorLabel(v)
	}
	if v, ok := intent["baseQtyScaled"]; ok {
		req.Qty = models.QtyFromDecimal(vectorDecimal(v, vectorBaseScale))
	}
	if v, ok := intent["maxQuoteDebitScaled"]; ok {
		req.MaxQuoteDebitScaled = models.QtyFromQuoteDecimal(vectorDecimal(v, vectorQuoteScale))
	}
	if v, ok := intent["quoteProceedsScaled"]; ok {
		req.QuoteProceedsScaled = models.QtyFromQuoteDecimal(vectorDecimal(v, vectorQuoteScale))
	}
	if v, ok := intent["clientOrderId"]; ok {
		id := fmt.Sprint(v)
		req.ClientOrderID = &id
	}
	if v, ok := intent["feeAsset"]; ok {
		label := vectorLabel(v)
		req.FeeAsset = &label
	}
	if v, ok := intent["selfTradePreventionMode"]; ok {
		label := vectorLabel(v)
		req.SelfTradePreventionMode = &label
	}
	if v, ok := intent["peg"]; ok {
		peg := vectorMap(v)
		req.Peg = &models.OrderPeg{}
		if ref, ok := peg["reference"]; ok {
			req.Peg.Reference = vectorLabel(ref)
		}
		if offset, ok := peg["offsetIncrements"]; ok {
			req.Peg.OffsetIncrements = vectorInt64(offset)
		}
	}
	if v, ok := intent["attachedRisk"]; ok {
		risk := vectorMap(v)
		if err := vectorUnknown(risk, "takeProfit", "stopLoss", "trailingStop", "oco"); err != nil {
			return req, err
		}
		req.AttachedRisk = &models.AttachedRiskInput{OCO: risk["oco"] == true}
		for name, dst := range map[string]**models.RiskLegInput{"takeProfit": &req.AttachedRisk.TakeProfit, "stopLoss": &req.AttachedRisk.StopLoss} {
			if leg, ok := risk[name]; ok {
				in, err := vectorLeg(vectorMap(leg))
				if err != nil {
					return req, err
				}
				*dst = &in
			}
		}
		if trailing, ok := risk["trailingStop"]; ok {
			in, err := vectorTrailing(vectorMap(trailing))
			if err != nil {
				return req, err
			}
			req.AttachedRisk.TrailingStop = in
		}
	}
	var executions []string
	for name := range vectorExecutions {
		if _, ok := intent[name]; ok {
			executions = append(executions, name)
		}
	}
	if len(executions) > 1 {
		return req, fmt.Errorf("%w: two executions", errNotExpressible)
	}
	if len(executions) == 1 {
		name := executions[0]
		req.OrderType = vectorExecutions[name][0]
		if tif := vectorExecutions[name][1]; tif != "" {
			req.TIF = &tif
		}
		execution := vectorMap(intent[name])
		if err := vectorUnknown(execution, "priceTicks", "postOnly", "displayQtyScaled", "expireAt",
			"clientRefPriceTicks", "maxSlippageTicks", "maxSlippageBps"); err != nil {
			return req, err
		}
		if v, ok := execution["priceTicks"]; ok {
			req.Price = vectorPrice(v)
		}
		if v, ok := execution["postOnly"]; ok {
			req.PostOnly = v == true
		}
		if v, ok := execution["displayQtyScaled"]; ok {
			display := models.QtyFromDecimal(vectorDecimal(v, vectorBaseScale))
			req.DisplayQty = &display
		}
		if v, ok := execution["expireAt"]; ok {
			at := fmt.Sprint(v)
			req.ExpiresAt = &at
		}
		if v, ok := execution["clientRefPriceTicks"]; ok {
			req.MarketClientRefPrice = vectorPrice(v)
		}
		if v, ok := execution["maxSlippageTicks"]; ok {
			n := vectorInt64(v)
			req.MaxSlippageTicks = &n
		}
		if v, ok := execution["maxSlippageBps"]; ok {
			n := int32(vectorInt64(v))
			req.MaxSlippageBps = &n
		}
	}
	return req, nil
}

var vectorStrategies = map[string]string{
	"stopLoss":     "stop_loss",
	"takeProfit":   "take_profit",
	"trailingStop": "trailing_stop",
	"twap":         "twap",
	"pov":          "pov",
}

// vectorTrigger encodes a TriggerIntent through CreateTriggerToProto.
func vectorTrigger(intent map[string]any) error {
	if err := vectorUnknown(intent, "symbolId", "qtyScaled", "clientTriggerId", "feeAsset", "selfTradePreventionMode",
		"stopLoss", "takeProfit", "trailingStop", "twap", "pov"); err != nil {
		return err
	}
	var name string
	for wire := range vectorStrategies {
		if _, ok := intent[wire]; ok {
			if name != "" {
				return fmt.Errorf("%w: two strategies", errNotExpressible)
			}
			name = wire
		}
	}
	if name == "" {
		return fmt.Errorf("%w: no strategy", errNotExpressible)
	}
	strategy := vectorMap(intent[name])
	var opts CreateTriggerOptions
	if v, ok := intent["feeAsset"]; ok {
		label := vectorLabel(v)
		opts.FeeAsset = &label
	}
	if v, ok := intent["selfTradePreventionMode"]; ok {
		label := vectorLabel(v)
		opts.SelfTradePreventionMode = &label
	}
	var side, orderType, source string
	var triggerPrice, limitPrice *models.PriceInput
	if v, ok := strategy["side"]; ok {
		side = vectorLabel(v)
	}
	if v, ok := strategy["triggerPriceTicks"]; ok {
		triggerPrice = vectorPrice(v)
	}
	if v, ok := strategy["limitPriceTicks"]; ok {
		limitPrice = vectorPrice(v)
	}
	if v, ok := strategy["activationPriceTicks"]; ok {
		opts.ActivationPrice = vectorPrice(v)
	}
	if v, ok := strategy["triggerPriceSource"]; ok {
		source = vectorLabel(v)
	}
	if v, ok := strategy["trailingDistanceTicks"]; ok {
		n := vectorInt64(v)
		opts.TrailingDistanceTicks = &n
	}
	if v, ok := strategy["trailingDistanceBps"]; ok {
		n := int32(vectorInt64(v))
		opts.TrailingDistanceBps = &n
	}
	slippage := func(fields map[string]any) {
		if v, ok := fields["maxSlippageTicks"]; ok {
			n := vectorInt64(v)
			opts.MaxSlippageTicks = &n
		}
		if v, ok := fields["maxSlippageBps"]; ok {
			n := int32(vectorInt64(v))
			opts.MaxSlippageBps = &n
		}
	}
	slippage(strategy)
	if v, ok := strategy["durationMs"]; ok {
		n := vectorInt64(v)
		if name == "twap" {
			opts.TwapDurationMs = &n
		} else {
			opts.PovDurationMs = &n
		}
	}
	if v, ok := strategy["sliceIntervalMs"]; ok {
		n := vectorInt64(v)
		opts.TwapSliceIntervalMs = &n
	}
	if v, ok := strategy["participationRateBps"]; ok {
		n := int32(vectorInt64(v))
		opts.PovParticipationRateBps = &n
	}
	// A stop-loss's or take-profit's child, or a TWAP's slices.
	child := strategy
	if c, ok := strategy["child"].(map[string]any); ok {
		child = c
	}
	if market, ok := child["marketIoc"].(map[string]any); ok {
		orderType = "market"
		slippage(market)
	} else if limit, ok := child["limitGtc"].(map[string]any); ok {
		orderType = "limit"
		limitPrice = vectorPrice(limit["priceTicks"])
	}
	clientID := fmt.Sprint(intent["clientTriggerId"])
	_, err := CreateTriggerToProto(uint32(vectorInt64(intent["symbolId"])), vectorPair, vectorStrategies[name], triggerPrice, side,
		models.QtyFromDecimal(vectorDecimal(intent["qtyScaled"], vectorBaseScale)), orderType, limitPrice, source, "",
		nil, &clientID, false, vectorBaseScale, opts)
	return err
}

// vectorBuild encodes v's request as the SDK does and returns its refusal.
func vectorBuild(v orderCheckVector) error {
	method := v.Method[strings.LastIndex(v.Method, "/")+1:]
	switch method {
	case "CreateOrder", "PreviewOrder":
		req, err := vectorOrder(vectorMap(v.Request["order"]))
		if err != nil {
			return err
		}
		if method == "CreateOrder" {
			_, err = CreateOrderToProto(req, vectorBaseScale, vectorQuoteScale)
		} else {
			_, err = PreviewOrderToProto(req, vectorBaseScale, vectorQuoteScale)
		}
		return err
	case "BatchCreateOrders":
		var items []models.CreateOrderRequest
		for _, raw := range v.Request["items"].([]any) {
			item, err := vectorOrder(vectorMap(raw))
			if err != nil {
				return err
			}
			items = append(items, item)
		}
		// A request ID left out is empty on the wire; the SDK generates one
		// only when given none.
		requestID := ""
		if id, ok := v.Request["requestId"]; ok {
			requestID = fmt.Sprint(id)
		}
		built, err := BatchCreateOrdersToProto(items, nil, &requestID, vectorBaseScale, vectorQuoteScale)
		if err == nil && requestID == "" && built.GetRequestId() != "" {
			return fmt.Errorf("%w: the SDK generates a request ID for an empty one", errNotExpressible)
		}
		return err
	case "CreateTrigger":
		return vectorTrigger(vectorMap(v.Request["trigger"]))
	case "CreateOco":
		oco := vectorMap(v.Request["oco"])
		if err := vectorUnknown(oco, "symbolId", "qtyScaled", "clientListId", "side", "takeProfit", "stopLoss", "selfTradePreventionMode"); err != nil {
			return err
		}
		takeProfit, err := vectorLeg(vectorMap(oco["takeProfit"]))
		if err != nil {
			return err
		}
		stopLoss, err := vectorLeg(vectorMap(oco["stopLoss"]))
		if err != nil {
			return err
		}
		in := models.CreateOcoInput{
			Symbol: vectorPair, Side: vectorLabel(oco["side"]),
			Qty:        models.QtyFromDecimal(vectorDecimal(oco["qtyScaled"], vectorBaseScale)),
			TakeProfit: takeProfit, StopLoss: stopLoss,
		}
		if id, ok := oco["clientListId"]; ok {
			listID := fmt.Sprint(id)
			in.ClientListID = &listID
		}
		_, err = CreateOcoToProto(uint32(vectorInt64(oco["symbolId"])), in, nil, vectorBaseScale)
		return err
	}
	return fmt.Errorf("%w: no SDK call for %s", errNotExpressible, method)
}

// vectorOutcome is v's outcome and what the SDK did.
func vectorOutcome(v orderCheckVector) (string, string) {
	err := vectorBuild(v)
	switch {
	case err == nil:
		return "sent", "encoded"
	case stderrors.Is(err, errNotExpressible):
		return "not expressible", err.Error()
	}
	var validation *sdkerrors.ValidationError
	if !stderrors.As(err, &validation) {
		return "mismatch", fmt.Sprintf("SDK answers %T: %v", err, err)
	}
	code := strings.TrimPrefix(validation.Code, "ERROR_CODE_")
	path, rule := "", ""
	if len(validation.Violations) > 0 {
		path, rule = validation.Violations[0].FieldPath, validation.Violations[0].RuleID
	}
	if code == v.Code && path == v.FieldPath && rule == v.RuleID {
		return "match", ""
	}
	switch {
	case code == "":
		return "mismatch", "SDK refuses it with no code"
	case path == "" && rule == "":
		return "mismatch", "SDK answers " + code + ", no violation"
	}
	return "mismatch", fmt.Sprintf("SDK answers %s %s / %s", code, path, rule)
}

var vectorLists = map[string]map[string]string{
	"sent":            vectorSent,
	"not expressible": vectorNotExpressible,
	"mismatch":        vectorMismatch,
}

func TestOrderCheckVectorTriageNamesEveryVectorOnce(t *testing.T) {
	vectors := loadOrderCheckVectors(t)
	names := map[string]bool{}
	for _, v := range vectors {
		key := vectorKey(v)
		if names[key] {
			t.Errorf("%s: two vectors share a method and name", key)
		}
		names[key] = true
	}
	listed := map[string]string{}
	for kind, entries := range vectorLists {
		for key, reason := range entries {
			if !names[key] {
				t.Errorf("%s (%s): names no vector", key, kind)
			}
			if other, ok := listed[key]; ok {
				t.Errorf("%s: listed as %s and %s", key, other, kind)
			}
			if strings.TrimSpace(reason) == "" {
				t.Errorf("%s: no reason", key)
			}
			listed[key] = kind
		}
	}
}

func TestOrderCheckVectorsAnswerAsTheirTriageSays(t *testing.T) {
	for _, v := range loadOrderCheckVectors(t) {
		key := vectorKey(v)
		t.Run(key, func(t *testing.T) {
			got, detail := vectorOutcome(v)
			listed := "match"
			for kind, entries := range vectorLists {
				if _, ok := entries[key]; ok {
					listed = kind
				}
			}
			if got != listed {
				t.Errorf("%s: %s (%s), triaged as %s", key, got, detail, listed)
			}
		})
	}
}
