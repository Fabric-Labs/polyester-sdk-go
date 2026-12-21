package services

import (
	"context"
	"strings"
	"testing"

	"github.com/Fabric-Labs/polyester-sdk-go/codecs"
	orderv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/orders/v1"
	"github.com/Fabric-Labs/polyester-sdk-go/models"
	"github.com/Fabric-Labs/polyester-sdk-go/publicid"
)

// triggerCreate is a sell stop-loss of 0.001 BTC-USDT at 60000 with a market
// child, changed by edit.
type triggerCreate struct {
	symbol, triggerType, side, orderType, source, tif string
	triggerPrice, limitPrice                          *models.PriceInput
	qty                                               models.QtyInput
	sub, clientTriggerID                              *string
	opts                                              codecs.CreateTriggerOptions
}

func newTriggerCreate(edit func(*triggerCreate)) triggerCreate {
	price := models.PriceFromDecimal("60000")
	c := triggerCreate{
		symbol: "BTC-USDT", triggerType: "stop_loss", side: "sell", orderType: "market",
		triggerPrice: &price, qty: models.QtyFromDecimal("0.001"),
	}
	edit(&c)
	return c
}

func (c triggerCreate) send(ctx context.Context, triggers *TriggersService) error {
	_, err := triggers.Create(ctx, nil, c.symbol, c.triggerType, c.triggerPrice, c.side, c.qty, c.orderType, c.limitPrice, c.source, c.tif, c.sub, c.clientTriggerID, false, c.opts)
	return err
}

// A trigger's label the API's schema checks (its type, fee asset, STP mode,
// side, order type, time in force and trigger price source) is refused at its
// field's place in the API's order: after an earlier field's mistake and
// before a later field's, and before the sub-account and the pair lookup,
// which come after the schema. A TWAP's or POV's shape, which the API checks
// before its schema, comes first. Nothing is sent.
func TestTriggerLabelsAreRefusedAtTheirFieldBeforeTheSubAccountAndTheMarket(t *testing.T) {
	_, triggers, sent := newUnreachableServices(t)
	// A loaded catalog, as a client that hydrates has: a market it does not
	// list is unknown.
	triggers.catalogs.BeginHydration()(nil)
	ctx := context.Background()
	zeroSub := publicid.Format(publicid.Account, 0)
	str := func(v string) *string { return &v }
	price := func(v string) *models.PriceInput {
		p := models.PriceFromDecimal(v)
		return &p
	}
	const (
		unknownMsg  = "Unknown symbol 'DOGE-USDT'; leave Config.SkipCatalogHydration unset and call Client.WaitForCatalogs(ctx), or pass a symbol_id where the call takes one"
		zeroSubMsg  = "sub_account_id must be a non-zero \"acc_\" public ID"
		typeMsg     = "trigger_type must be stop_loss, take_profit, trailing_stop, twap, ladder, or pov"
		feeMsg      = "fee_asset must be quote or base"
		stpMsg      = "self_trade_prevention_mode must be expire_taker, expire_maker, expire_both, or decrement"
		sideMsg     = "side must be buy or sell"
		orderMsg    = "order_type must be limit or market"
		tifMsg      = "tif must be gtc, ioc or fok"
		sourceMsg   = "trigger_price_source must be last, index, or mark"
		qtyMsg      = "qty must be positive"
		clientIDMsg = "client_trigger_id must be 1 to 36 bytes of UTF-8"
		ocoStpMsg   = "self_trade_prevention_mode of an OCO must be expire_taker, expire_maker, or expire_both; decrement is not supported on an OCO"
		tpSourceMsg = "take_profit.trigger_price_source must be last, index, or mark"
	)
	var (
		typeCode    = orderv1.ErrorCode_ERROR_CODE_INVALID_TRIGGER_TYPE
		feeCode     = orderv1.ErrorCode_ERROR_CODE_FEE_ASSET_INVALID
		stpCode     = orderv1.ErrorCode_ERROR_CODE_INVALID_STP_MODE
		sideCode    = orderv1.ErrorCode_ERROR_CODE_INVALID_SIDE
		orderCode   = orderv1.ErrorCode_ERROR_CODE_INVALID_ORDER_TYPE
		tifCode     = orderv1.ErrorCode_ERROR_CODE_INVALID_TIME_IN_FORCE
		sourceCode  = orderv1.ErrorCode_ERROR_CODE_TRIGGER_PRICE_SOURCE_UNSUPPORTED
		qtyCode     = orderv1.ErrorCode_ERROR_CODE_TRIGGER_QTY_INVALID
		priceCode   = orderv1.ErrorCode_ERROR_CODE_TRIGGER_PRICE_INVALID
		clientCode  = orderv1.ErrorCode_ERROR_CODE_CLIENT_TRIGGER_ID_INVALID
		unknownCode = orderv1.ErrorCode_ERROR_CODE_UNKNOWN_SYMBOL
	)
	unknown := func(c *triggerCreate) { c.symbol = "DOGE-USDT" }
	sub0 := func(c *triggerCreate) { c.sub = &zeroSub }
	zeroQty := func(c *triggerCreate) { c.qty = models.QtyFromDecimal("0") }
	badType := func(c *triggerCreate) { c.triggerType = "iceberg" }
	badFee := func(c *triggerCreate) { c.opts.FeeAsset = str("card") }
	badSTP := func(c *triggerCreate) { c.opts.SelfTradePreventionMode = str("none") }
	badSide := func(c *triggerCreate) { c.side = "hold" }
	badOrderType := func(c *triggerCreate) { c.orderType = "stop" }
	badTIF := func(c *triggerCreate) { c.orderType, c.limitPrice, c.tif = "limit", price("59000"), "day" }
	badSource := func(c *triggerCreate) { c.source = "book" }
	zeroTriggerPrice := func(c *triggerCreate) { c.triggerPrice = price("0") }
	emptyClientID := func(c *triggerCreate) { c.clientTriggerID = str("") }
	both := func(edits ...func(*triggerCreate)) func(*triggerCreate) {
		return func(c *triggerCreate) {
			for _, edit := range edits {
				edit(c)
			}
		}
	}
	create := func(name string, edit func(*triggerCreate), code orderv1.ErrorCode, msg string) serviceRefusal {
		return serviceRefusal{name: "triggers.create " + name, call: func() error {
			return newTriggerCreate(edit).send(ctx, triggers)
		}, code: code, msg: msg}
	}
	cases := []serviceRefusal{
		// The trigger type picks the strategy, the intent's oneof, which
		// the API checks before the intent's fields.
		create("type label on an unknown market", both(badType, unknown), typeCode, typeMsg),
		create("type label with sub-account 0", both(badType, sub0), typeCode, typeMsg),
		create("type label and a later zero qty", both(badType, zeroQty), typeCode, typeMsg),
		// fee_asset is field 3 of the intent and self_trade_prevention_mode
		// field 4, after qty_scaled (2) and before client_trigger_id (5).
		create("fee label on an unknown market", both(badFee, unknown), feeCode, feeMsg),
		create("fee label with sub-account 0", both(badFee, sub0), feeCode, feeMsg),
		create("fee label and an earlier zero qty", both(badFee, zeroQty), qtyCode, qtyMsg),
		create("fee label and a later STP label", both(badFee, badSTP), feeCode, feeMsg),
		create("STP label on an unknown market", both(badSTP, unknown), stpCode, stpMsg),
		create("STP label with sub-account 0", both(badSTP, sub0), stpCode, stpMsg),
		create("STP label and an earlier zero qty", both(badSTP, zeroQty), qtyCode, qtyMsg),
		create("STP label and a later empty client_trigger_id", both(badSTP, emptyClientID), stpCode, stpMsg),
		create("STP label and a later side label", both(badSTP, badSide, unknown), stpCode, stpMsg),
		// A stop's strategy: trigger_price_ticks (1), side (2), the child
		// (3: its order type and time in force), trigger_price_source (4).
		create("side label on an unknown market", both(badSide, unknown), sideCode, sideMsg),
		create("side label with sub-account 0", both(badSide, sub0), sideCode, sideMsg),
		create("side label and an earlier zero trigger price", both(badSide, zeroTriggerPrice), priceCode, "trigger_price must be positive"),
		create("side label and an earlier empty client_trigger_id", both(badSide, emptyClientID), clientCode, clientIDMsg),
		create("side label and a later order type label", both(badSide, badOrderType), sideCode, sideMsg),
		create("order type label on an unknown market", both(badOrderType, unknown), orderCode, orderMsg),
		create("order type label with sub-account 0", both(badOrderType, sub0), orderCode, orderMsg),
		create("order type label and an earlier zero trigger price", both(badOrderType, zeroTriggerPrice), priceCode, "trigger_price must be positive"),
		create("order type label and an earlier zero qty", both(badOrderType, zeroQty), qtyCode, qtyMsg),
		create("order type label and a later source label", both(badOrderType, badSource), orderCode, orderMsg),
		create("time in force label on an unknown market", both(badTIF, unknown), tifCode, tifMsg),
		create("time in force label with sub-account 0", both(badTIF, sub0), tifCode, tifMsg),
		create("time in force label and an earlier zero trigger price", both(badTIF, zeroTriggerPrice), priceCode, "trigger_price must be positive"),
		create("time in force label and a later source label", both(badTIF, badSource), tifCode, tifMsg),
		create("source label on an unknown market", both(badSource, unknown), sourceCode, sourceMsg),
		create("source label with sub-account 0", both(badSource, sub0), sourceCode, sourceMsg),
		create("source label and an earlier zero trigger price", both(badSource, zeroTriggerPrice), priceCode, "trigger_price must be positive"),
		create("source label and an earlier empty client_trigger_id", both(badSource, emptyClientID), clientCode, clientIDMsg),
		// A trailing stop's: its distance (1, 2), activation price (3), cap
		// (4, 5), side (6), maximum price (7), trigger_price_source (8).
		create("trailing side label and an earlier zero distance", func(c *triggerCreate) {
			c.triggerType, c.triggerPrice, c.side = "trailing_stop", nil, "hold"
			c.opts.TrailingDistanceTicks = new(int64)
		}, orderv1.ErrorCode_ERROR_CODE_TRAILING_DISTANCE_INVALID, "trailing_distance_ticks 0 must be at least 1"),
		create("trailing side label and a later source label", func(c *triggerCreate) {
			c.triggerType, c.triggerPrice, c.side, c.source = "trailing_stop", nil, "hold", "book"
			c.opts.TrailingDistanceBps = new(int32(100))
		}, sideCode, sideMsg),
		create("trailing source label on an unknown market", func(c *triggerCreate) {
			c.triggerType, c.triggerPrice, c.source, c.symbol = "trailing_stop", nil, "book", "DOGE-USDT"
			c.opts.TrailingDistanceBps = new(int32(100))
		}, sourceCode, sourceMsg),
		// A buy trailing stop without its maximum price is the handler's
		// mistake: the schema's later source label answers first.
		create("buy trailing without a maximum and a later source label", func(c *triggerCreate) {
			c.triggerType, c.triggerPrice, c.side, c.source = "trailing_stop", nil, "buy", "book"
			c.opts.TrailingDistanceBps = new(int32(100))
		}, sourceCode, sourceMsg),
		create("sell base fee and a later STP label", func(c *triggerCreate) {
			c.opts.FeeAsset, c.opts.SelfTradePreventionMode = str("base"), str("none")
		}, stpCode, stpMsg),
		// A TWAP's execution is its oneof, which the API checks before its
		// side (1); its window is its shape, checked before everything.
		create("twap order type label and a later side label", func(c *triggerCreate) {
			c.triggerType, c.triggerPrice, c.side, c.orderType = "twap", nil, "hold", "stop"
			c.opts.TwapDurationMs, c.opts.TwapSliceIntervalMs = new(int64(60_000)), new(int64(1_000))
		}, orderCode, orderMsg),
		create("twap side label on an unknown market", func(c *triggerCreate) {
			c.triggerType, c.triggerPrice, c.side, c.symbol = "twap", nil, "hold", "DOGE-USDT"
			c.opts.TwapDurationMs, c.opts.TwapSliceIntervalMs = new(int64(60_000)), new(int64(1_000))
		}, sideCode, sideMsg),
		create("twap duration of 999 ms on an unknown market", func(c *triggerCreate) {
			c.triggerType, c.triggerPrice, c.symbol = "twap", nil, "DOGE-USDT"
			c.opts.TwapDurationMs, c.opts.TwapSliceIntervalMs = new(int64(999)), new(int64(100))
		}, orderv1.ErrorCode_ERROR_CODE_TWAP_DURATION_INVALID, "twap_duration_ms 999 is outside 1000..9223372036854775807"),
		create("twap duration of 999 ms and an earlier zero qty", func(c *triggerCreate) {
			c.triggerType, c.triggerPrice, c.qty = "twap", nil, models.QtyFromDecimal("0")
			c.opts.TwapDurationMs, c.opts.TwapSliceIntervalMs = new(int64(999)), new(int64(100))
		}, orderv1.ErrorCode_ERROR_CODE_TWAP_DURATION_INVALID, "twap_duration_ms 999 is outside 1000..9223372036854775807"),
		create("ladder side label on an unknown market", func(c *triggerCreate) {
			c.triggerType, c.triggerPrice, c.side, c.orderType, c.symbol = "ladder", nil, "hold", "", "DOGE-USDT"
			c.opts.LadderPriceMin, c.opts.LadderPriceMax, c.opts.LadderLevels, c.opts.LadderDistribution = price("50000"), price("60000"), new(int32(5)), new("even")
		}, sideCode, sideMsg),
	}

	// An OCO: side (2), qty_scaled (3), self_trade_prevention_mode (4),
	// client_list_id (5), the take-profit (6) and the stop-loss (7); a
	// leg's trigger price (1), child (2) and trigger_price_source (3).
	oco := func(name string, edit func(*models.CreateOcoInput, **string), code orderv1.ErrorCode, msg string) serviceRefusal {
		return serviceRefusal{name: "triggers.create_oco " + name, call: func() error {
			in := models.CreateOcoInput{
				Symbol: "BTC-USDT", Side: "sell", Qty: models.QtyFromDecimal("0.001"),
				TakeProfit: models.RiskLegInput{TriggerPrice: models.PriceFromDecimal("70000")},
				StopLoss:   models.RiskLegInput{TriggerPrice: models.PriceFromDecimal("50000")},
			}
			var sub *string
			edit(&in, &sub)
			_, err := triggers.CreateOco(ctx, nil, in, sub)
			return err
		}, code: code, msg: msg}
	}
	cases = append(cases,
		oco("side label on an unknown market", func(in *models.CreateOcoInput, _ **string) { in.Side, in.Symbol = "hold", "DOGE-USDT" }, sideCode, sideMsg),
		oco("side label with sub-account 0", func(in *models.CreateOcoInput, sub **string) { in.Side, *sub = "hold", &zeroSub }, sideCode, sideMsg),
		oco("side label and a later zero qty", func(in *models.CreateOcoInput, _ **string) { in.Side, in.Qty = "hold", models.QtyFromDecimal("0") }, sideCode, sideMsg),
		oco("STP label on an unknown market", func(in *models.CreateOcoInput, _ **string) {
			in.SelfTradePreventionMode, in.Symbol = str("none"), "DOGE-USDT"
		}, stpCode, ocoStpMsg),
		oco("STP label with sub-account 0", func(in *models.CreateOcoInput, sub **string) {
			in.SelfTradePreventionMode, *sub = str("none"), &zeroSub
		}, stpCode, ocoStpMsg),
		oco("STP label and an earlier zero qty", func(in *models.CreateOcoInput, _ **string) {
			in.SelfTradePreventionMode, in.Qty = str("none"), models.QtyFromDecimal("0")
		}, qtyCode, qtyMsg),
		oco("STP label and a later bad client_list_id", func(in *models.CreateOcoInput, _ **string) {
			in.SelfTradePreventionMode, in.ClientListID = str("none"), str("bad id")
		}, stpCode, ocoStpMsg),
		oco("STP label and a later zero take-profit trigger price", func(in *models.CreateOcoInput, _ **string) {
			in.SelfTradePreventionMode, in.TakeProfit.TriggerPrice = str("none"), models.PriceFromDecimal("0")
		}, stpCode, ocoStpMsg),
		oco("decrement and a later bad client_list_id", func(in *models.CreateOcoInput, _ **string) {
			in.SelfTradePreventionMode, in.ClientListID = str("decrement"), str("bad id")
		}, orderv1.ErrorCode_ERROR_CODE_CLIENT_LIST_ID_INVALID, "client_list_id contains invalid characters; allowed: A-Z a-z 0-9 . _ : / -"),
		oco("take-profit source label on an unknown market", func(in *models.CreateOcoInput, _ **string) {
			in.TakeProfit.TriggerPriceSource, in.Symbol = "book", "DOGE-USDT"
		}, sourceCode, tpSourceMsg),
		oco("take-profit source label with sub-account 0", func(in *models.CreateOcoInput, sub **string) {
			in.TakeProfit.TriggerPriceSource, *sub = "book", &zeroSub
		}, sourceCode, tpSourceMsg),
		oco("take-profit source label and an earlier zero take-profit trigger price", func(in *models.CreateOcoInput, _ **string) {
			in.TakeProfit.TriggerPriceSource, in.TakeProfit.TriggerPrice = "book", models.PriceFromDecimal("0")
		}, priceCode, "take_profit.trigger_price must be positive"),
		oco("take-profit source label and an earlier bad client_list_id", func(in *models.CreateOcoInput, _ **string) {
			in.TakeProfit.TriggerPriceSource, in.ClientListID = "book", str("bad id")
		}, orderv1.ErrorCode_ERROR_CODE_CLIENT_LIST_ID_INVALID, "client_list_id contains invalid characters; allowed: A-Z a-z 0-9 . _ : / -"),
		oco("take-profit source label and a later zero stop-loss trigger price", func(in *models.CreateOcoInput, _ **string) {
			in.TakeProfit.TriggerPriceSource, in.StopLoss.TriggerPrice = "book", models.PriceFromDecimal("0")
		}, sourceCode, tpSourceMsg),
		oco("a mark leg and a later zero stop-loss trigger price", func(in *models.CreateOcoInput, _ **string) {
			in.TakeProfit.TriggerPriceSource, in.StopLoss.TriggerPrice = "mark", models.PriceFromDecimal("0")
		}, priceCode, "stop_loss.trigger_price must be positive"),
	)
	// On a market the catalog does not list, every mistake that needs no
	// pair answers as it does on a listed one: the schema's fields that
	// need no scale rank with the labels, before the pair lookup. A
	// mistake only the handler refuses, and a quantity's scale, wait for
	// the pair.
	cases = append(cases,
		create("empty client_trigger_id and a later side label on an unknown market", both(emptyClientID, badSide, unknown), clientCode, clientIDMsg),
		create("zero qty and a later fee label on an unknown market", both(zeroQty, badFee, unknown), qtyCode, qtyMsg),
		create("zero qty and a later STP label on an unknown market", both(zeroQty, badSTP, unknown), qtyCode, qtyMsg),
		create("zero qty with sub-account 0 on an unknown market", both(zeroQty, sub0, unknown), qtyCode, qtyMsg),
		create("zero trigger price and a later side label on an unknown market", both(zeroTriggerPrice, badSide, unknown), priceCode, "trigger_price must be positive"),
		create("empty client_trigger_id and a later source label on an unknown market", both(emptyClientID, badSource, unknown), clientCode, clientIDMsg),
		create("trailing zero distance and a later side label on an unknown market", func(c *triggerCreate) {
			c.triggerType, c.triggerPrice, c.side, c.symbol = "trailing_stop", nil, "hold", "DOGE-USDT"
			c.opts.TrailingDistanceTicks = new(int64)
		}, orderv1.ErrorCode_ERROR_CODE_TRAILING_DISTANCE_INVALID, "trailing_distance_ticks 0 must be at least 1"),
		create("trailing without a distance and a later side label on an unknown market", func(c *triggerCreate) {
			c.triggerType, c.triggerPrice, c.side, c.symbol = "trailing_stop", nil, "hold", "DOGE-USDT"
		}, orderv1.ErrorCode_ERROR_CODE_TRAILING_DISTANCE_INVALID, "trailing_stop requires trailing_distance_ticks or trailing_distance_bps"),
		create("trailing cap above 10000 and a later side label on an unknown market", func(c *triggerCreate) {
			c.triggerType, c.triggerPrice, c.side, c.symbol = "trailing_stop", nil, "hold", "DOGE-USDT"
			c.opts.TrailingDistanceBps, c.opts.MaxSlippageBps = new(int32(100)), new(int32(10_001))
		}, orderv1.ErrorCode_ERROR_CODE_MAX_SLIPPAGE_INVALID, "max_slippage_bps must be between 1 and 9999"),
		create("sell base fee on an unknown market", func(c *triggerCreate) {
			c.opts.FeeAsset, c.symbol = str("base"), "DOGE-USDT"
		}, unknownCode, unknownMsg),
		// A quantity the strict decimal parse refuses needs no pair, nor does
		// one finer than the finest quantity scale, 18 places.
		create("malformed qty and a later fee label on an unknown market", func(c *triggerCreate) {
			c.qty, c.opts.FeeAsset, c.symbol = models.QtyFromDecimal("-1"), str("card"), "DOGE-USDT"
		}, qtyCode, "qty must be a valid decimal string"),
		// Named as a quantity off the grid is, at the trigger's qty_scaled.
		func() serviceRefusal {
			refusal := create("qty of 19 decimal places on an unknown market", func(c *triggerCreate) {
				c.qty, c.symbol = models.QtyFromDecimal("0.0000000000000000001"), "DOGE-USDT"
			}, orderv1.ErrorCode_ERROR_CODE_QTY_STEP_SIZE, "qty supports at most 18 decimal places: 0.0000000000000000001")
			refusal.path, refusal.rule = "trigger.qty_scaled", "step_size"
			return refusal
		}(),
		oco("malformed qty and a later STP label on an unknown market", func(in *models.CreateOcoInput, _ **string) {
			in.Qty, in.SelfTradePreventionMode, in.Symbol = models.QtyFromDecimal("abc"), str("none"), "DOGE-USDT"
		}, qtyCode, "qty must be a valid decimal string"),
		create("qty finer than a scale on an unknown market", func(c *triggerCreate) {
			c.qty, c.symbol = models.QtyFromDecimal("0.0000000001"), "DOGE-USDT"
		}, unknownCode, unknownMsg),
		oco("bad client_list_id and a later take-profit source label on an unknown market", func(in *models.CreateOcoInput, _ **string) {
			in.ClientListID, in.TakeProfit.TriggerPriceSource, in.Symbol = str("bad id"), "book", "DOGE-USDT"
		}, orderv1.ErrorCode_ERROR_CODE_CLIENT_LIST_ID_INVALID, "client_list_id contains invalid characters; allowed: A-Z a-z 0-9 . _ : / -"),
		oco("zero qty and a later STP label on an unknown market", func(in *models.CreateOcoInput, _ **string) {
			in.Qty, in.SelfTradePreventionMode, in.Symbol = models.QtyFromDecimal("0"), str("none"), "DOGE-USDT"
		}, qtyCode, qtyMsg),
		oco("zero take-profit trigger price and a later stop-loss source label on an unknown market", func(in *models.CreateOcoInput, _ **string) {
			in.TakeProfit.TriggerPrice, in.StopLoss.TriggerPriceSource, in.Symbol = models.PriceFromDecimal("0"), "book", "DOGE-USDT"
		}, priceCode, "take_profit.trigger_price must be positive"),
		oco("decrement on an unknown market", func(in *models.CreateOcoInput, _ **string) {
			in.SelfTradePreventionMode, in.Symbol = str("decrement"), "DOGE-USDT"
		}, unknownCode, unknownMsg),
	)
	// The pair lookup still answers when no label is wrong.
	cases = append(cases,
		create("on an unknown market", unknown, unknownCode, unknownMsg),
		serviceRefusal{name: "triggers.create sub-account 0 on an unknown market", call: func() error {
			return newTriggerCreate(both(sub0, unknown)).send(ctx, triggers)
		}, msg: zeroSubMsg},
	)
	// These OCO refusals carry their field's violation, as the API lists it.
	violations := map[string][2]string{
		"STP label and an earlier zero qty":                                                      {"oco.qty_scaled", "int64.gt"},
		"zero qty and a later STP label on an unknown market":                                    {"oco.qty_scaled", "int64.gt"},
		"a mark leg and a later zero stop-loss trigger price":                                    {"oco.stop_loss.trigger_price_ticks", "int64.gt"},
		"take-profit source label and an earlier zero take-profit trigger price":                 {"oco.take_profit.trigger_price_ticks", "int64.gt"},
		"zero take-profit trigger price and a later stop-loss source label on an unknown market": {"oco.take_profit.trigger_price_ticks", "int64.gt"},
		"bad client_list_id and a later take-profit source label on an unknown market":           {"oco.client_list_id", "string.pattern"},
		"decrement and a later bad client_list_id":                                               {"oco.client_list_id", "string.pattern"},
		"take-profit source label and an earlier bad client_list_id":                             {"oco.client_list_id", "string.pattern"},
	}
	// These trigger create refusals carry their field's violation, as the
	// API lists it.
	createViolations := map[string][2]string{
		"STP label and a later empty client_trigger_id":   {"trigger.self_trade_prevention_mode", "enum.defined_only"},
		"STP label and a later side label":                {"trigger.self_trade_prevention_mode", "enum.defined_only"},
		"STP label on an unknown market":                  {"trigger.self_trade_prevention_mode", "enum.defined_only"},
		"STP label with sub-account 0":                    {"trigger.self_trade_prevention_mode", "enum.defined_only"},
		"fee label and a later STP label":                 {"trigger.fee_asset", "enum.defined_only"},
		"fee label on an unknown market":                  {"trigger.fee_asset", "enum.defined_only"},
		"fee label with sub-account 0":                    {"trigger.fee_asset", "enum.defined_only"},
		"ladder side label on an unknown market":          {"trigger.ladder.side", "enum.defined_only"},
		"sell base fee and a later STP label":             {"trigger.self_trade_prevention_mode", "enum.defined_only"},
		"side label and a later order type label":         {"trigger.stop_loss.side", "enum.defined_only"},
		"side label on an unknown market":                 {"trigger.stop_loss.side", "enum.defined_only"},
		"side label with sub-account 0":                   {"trigger.stop_loss.side", "enum.defined_only"},
		"trailing side label and a later source label":    {"trigger.trailing_stop.side", "enum.defined_only"},
		"twap duration of 999 ms and an earlier zero qty": {"trigger.twap.duration_ms", "range"},
		"twap duration of 999 ms on an unknown market":    {"trigger.twap.duration_ms", "range"},
		"twap side label on an unknown market":            {"trigger.twap.side", "enum.defined_only"},
	}
	for i, c := range cases {
		if v, ok := violations[strings.TrimPrefix(c.name, "triggers.create_oco ")]; ok {
			cases[i].path, cases[i].rule = v[0], v[1]
		}
		if v, ok := createViolations[strings.TrimPrefix(c.name, "triggers.create ")]; ok && strings.HasPrefix(c.name, "triggers.create ") {
			cases[i].path, cases[i].rule = v[0], v[1]
		}
	}
	requireServiceRefusals(t, sent, cases)
}
