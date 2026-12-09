package codecs

import (
	"errors"
	"testing"

	"google.golang.org/protobuf/proto"

	sdkerrors "github.com/Fabric-Labs/polyester-sdk-go/errors"
	orderv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/orders/v1"
	triggersv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/triggers/v1"
	"github.com/Fabric-Labs/polyester-sdk-go/models"
)

// povCase is a valid POV create, changed by edit: buy 1 BTC at most 65000,
// 10% of the eligible volume, for one hour.
func povCase(edit func(*triggerCase)) triggerCase {
	c := triggerCase{
		kind: "pov", side: "buy", limitPrice: refPrice("65000"), qty: models.QtyFromDecimal("1"),
		opts: CreateTriggerOptions{PovParticipationRateBps: refI32(1000), PovDurationMs: refI64(3_600_000)},
	}
	if edit != nil {
		edit(&c)
	}
	return c
}

func createPov(c triggerCase, tif string) (*triggersv1.CreateTriggerRequest, error) {
	return CreateTriggerToProto(1, "BTC-USDT", c.kind, c.triggerPrice, c.side, c.qty, c.orderType, c.limitPrice, "", tif, nil, refStr("pov-1"), false, 8, c.opts)
}

// A POV is sent as TriggerIntent.pov: its side, limit price, participation
// rate and duration, with the total quantity on the intent. Its slices are
// always IOC limit orders at the limit price, so an empty or "limit" order
// type and an empty or "ioc" time in force all send the same request.
func TestPovCreateSendsThePovStrategy(t *testing.T) {
	want := &triggersv1.CreateTriggerRequest{Trigger: &triggersv1.TriggerIntent{
		SymbolId: 1, QtyScaled: 100_000_000, ClientTriggerId: "pov-1",
		Strategy: &triggersv1.TriggerIntent_Pov{Pov: &triggersv1.PovTrigger{
			Side: orderv1.Side_BUY, LimitPriceTicks: 65_000_000_000_000, ParticipationRateBps: 1000, DurationMs: 3_600_000,
		}},
	}}
	for _, tc := range []struct{ kind, orderType, tif string }{
		{"pov", "", ""},
		{"POV", "limit", ""},
		{"pov", "", "ioc"},
		{"pov", "LIMIT", "IOC"},
	} {
		got, err := createPov(povCase(func(c *triggerCase) { c.kind, c.orderType = tc.kind, tc.orderType }), tc.tif)
		if err != nil {
			t.Fatalf("%+v: %v", tc, err)
		}
		if !proto.Equal(got, want) {
			t.Fatalf("%+v: request = %v, want %v", tc, got, want)
		}
	}
	sell, err := createPov(povCase(func(c *triggerCase) { c.side = "sell" }), "")
	if err != nil || sell.GetTrigger().GetPov().GetSide() != orderv1.Side_SELL {
		t.Fatalf("sell = %v, %v", sell, err)
	}
	if value, err := TriggerTypeFromLabel("pov"); err != nil || value != triggersv1.TriggerType_POV {
		t.Fatalf("TriggerTypeFromLabel(pov) = %v, %v", value, err)
	}
	cancelAll, err := CancelAllTriggersToProto(nil, nil, nil, []string{"pov", "twap"}, true, refStr("cancel-povs"))
	if err != nil || len(cancelAll.GetTriggerTypes()) != 2 || cancelAll.GetTriggerTypes()[0] != triggersv1.TriggerType_POV {
		t.Fatalf("cancel-all trigger types = %v, %v", cancelAll.GetTriggerTypes(), err)
	}
}

// The contract's bounds are taken whole: 100 and 5000 bps, one minute and 24
// hours are sent.
func TestPovCreateTakesTheContractsBounds(t *testing.T) {
	if PovParticipationRateBpsMin != 100 || PovParticipationRateBpsMax != 5000 {
		t.Fatalf("participation rate = %d..%d; want the contract's 100..5000", PovParticipationRateBpsMin, PovParticipationRateBpsMax)
	}
	if PovDurationMsMin != 60_000 || PovDurationMsMax != 86_400_000 {
		t.Fatalf("duration = %d..%d; want the contract's 60000..86400000", PovDurationMsMin, PovDurationMsMax)
	}
	for _, edit := range []func(*triggerCase){
		func(c *triggerCase) { c.opts.PovParticipationRateBps = refI32(100) },
		func(c *triggerCase) { c.opts.PovParticipationRateBps = refI32(5000) },
		func(c *triggerCase) { c.opts.PovDurationMs = refI64(60_000) },
		func(c *triggerCase) { c.opts.PovDurationMs = refI64(86_400_000) },
	} {
		if _, err := createPov(povCase(edit), ""); err != nil {
			t.Fatalf("a bound is refused: %v", err)
		}
	}
}

// A POV the SDK refuses carries the code the API answers for the same field.
func TestPovRefusalsCarryTheAPIsFieldCodes(t *testing.T) {
	for _, tc := range []struct {
		name string
		edit func(*triggerCase)
		want orderv1.ErrorCode
	}{
		{"limit price missing", func(c *triggerCase) { c.limitPrice = nil }, orderv1.ErrorCode_ERROR_CODE_POV_LIMIT_PRICE_REQUIRED},
		{"limit price empty", func(c *triggerCase) { c.limitPrice = &models.PriceInput{} }, orderv1.ErrorCode_ERROR_CODE_POV_LIMIT_PRICE_REQUIRED},
		{"limit price zero", func(c *triggerCase) { c.limitPrice = refPrice("0") }, orderv1.ErrorCode_ERROR_CODE_POV_LIMIT_PRICE_REQUIRED},
		{"limit price negative", func(c *triggerCase) { c.limitPrice = refPrice("-1") }, orderv1.ErrorCode_ERROR_CODE_POV_LIMIT_PRICE_REQUIRED},
		{"limit price negative with decimals", func(c *triggerCase) { c.limitPrice = refPrice(" -65000.5 ") }, orderv1.ErrorCode_ERROR_CODE_POV_LIMIT_PRICE_REQUIRED},
		{"limit price negative malformed", func(c *triggerCase) { c.limitPrice = refPrice("--1") }, orderv1.ErrorCode_ERROR_CODE_BAD_PRICE},
		{"limit price minus then space", func(c *triggerCase) { c.limitPrice = refPrice("- 1") }, orderv1.ErrorCode_ERROR_CODE_BAD_PRICE},
		{"limit price minus then tab", func(c *triggerCase) { c.limitPrice = refPrice("-\t1") }, orderv1.ErrorCode_ERROR_CODE_BAD_PRICE},
		{"limit price minus alone", func(c *triggerCase) { c.limitPrice = refPrice("-") }, orderv1.ErrorCode_ERROR_CODE_BAD_PRICE},
		{"limit price negative too precise", func(c *triggerCase) { c.limitPrice = refPrice("-1.0000000001") }, orderv1.ErrorCode_ERROR_CODE_PRICE_TICK_SIZE},
		{"limit price malformed", func(c *triggerCase) { c.limitPrice = refPrice("abc") }, orderv1.ErrorCode_ERROR_CODE_BAD_PRICE},
		{"limit price too precise", func(c *triggerCase) { c.limitPrice = refPrice("1.0000000001") }, orderv1.ErrorCode_ERROR_CODE_PRICE_TICK_SIZE},
		{"rate missing", func(c *triggerCase) { c.opts.PovParticipationRateBps = nil }, orderv1.ErrorCode_ERROR_CODE_POV_RATE_INVALID},
		{"rate 99", func(c *triggerCase) { c.opts.PovParticipationRateBps = refI32(99) }, orderv1.ErrorCode_ERROR_CODE_POV_RATE_INVALID},
		{"rate 5001", func(c *triggerCase) { c.opts.PovParticipationRateBps = refI32(5001) }, orderv1.ErrorCode_ERROR_CODE_POV_RATE_INVALID},
		{"duration missing", func(c *triggerCase) { c.opts.PovDurationMs = nil }, orderv1.ErrorCode_ERROR_CODE_POV_DURATION_INVALID},
		{"duration 59999", func(c *triggerCase) { c.opts.PovDurationMs = refI64(59_999) }, orderv1.ErrorCode_ERROR_CODE_POV_DURATION_INVALID},
		{"duration 86400001", func(c *triggerCase) { c.opts.PovDurationMs = refI64(86_400_001) }, orderv1.ErrorCode_ERROR_CODE_POV_DURATION_INVALID},
		{"qty zero", func(c *triggerCase) { c.qty = models.QtyFromScaledInt(0) }, orderv1.ErrorCode_ERROR_CODE_TRIGGER_QTY_INVALID},
		{"fee in base on a sell", func(c *triggerCase) { c.side, c.opts.FeeAsset = "sell", refStr("base") }, orderv1.ErrorCode_ERROR_CODE_FEE_ASSET_NOT_ALLOWED},
	} {
		_, err := createPov(povCase(tc.edit), "")
		requireCode(t, tc.name, err, tc.want)
	}
	if _, err := createPov(povCase(func(c *triggerCase) { c.side = "hold" }), ""); err == nil {
		t.Fatal("side hold was sent")
	}
}

// Options of another strategy, and executions a POV slice cannot have, are
// refused rather than dropped; the POV options apply to a POV only.
func TestPovOptionApplicability(t *testing.T) {
	refused := []struct {
		name string
		c    triggerCase
		tif  string
	}{
		{"market order type", povCase(func(c *triggerCase) { c.orderType = "market" }), ""},
		{"tif gtc", povCase(nil), "gtc"},
		{"tif fok", povCase(nil), "fok"},
		{"trigger price", povCase(func(c *triggerCase) { c.triggerPrice = refPrice("60000") }), ""},
		{"slippage ticks", povCase(func(c *triggerCase) { c.opts.MaxSlippageTicks = refI64(1) }), ""},
		{"slippage bps", povCase(func(c *triggerCase) { c.opts.MaxSlippageBps = refI32(10) }), ""},
		{"twap duration", povCase(func(c *triggerCase) { c.opts.TwapDurationMs = refI64(60_000) }), ""},
		{"ladder levels", povCase(func(c *triggerCase) { c.opts.LadderLevels = refI32(5) }), ""},
		{"trailing distance", povCase(func(c *triggerCase) { c.opts.TrailingDistanceBps = refI32(100) }), ""},
		{"rate on a twap", triggerCase{kind: "twap", side: "buy", orderType: "market", opts: CreateTriggerOptions{
			TwapDurationMs: refI64(60_000), TwapSliceIntervalMs: refI64(1_000), PovParticipationRateBps: refI32(1000),
		}}, ""},
		{"duration on a stop", triggerCase{kind: "stop_loss", side: "sell", orderType: "market", triggerPrice: refPrice("60000"), opts: CreateTriggerOptions{
			PovDurationMs: refI64(3_600_000),
		}}, ""},
	}
	for _, tc := range refused {
		c := tc.c
		if !c.qty.IsSet() {
			c.qty = models.QtyFromDecimal("0.001")
		}
		_, err := createPov(c, tc.tif)
		var validation *sdkerrors.ValidationError
		if !errors.As(err, &validation) {
			t.Fatalf("%s: err = %v, want a ValidationError", tc.name, err)
		}
	}
	_, err := CreateTriggerToProto(1, "BTC-USDT", "pov", nil, "buy", models.QtyFromDecimal("1"), "", refPrice("65000"), "last", "", nil, nil, false, 8,
		CreateTriggerOptions{PovParticipationRateBps: refI32(1000), PovDurationMs: refI64(3_600_000)})
	if err == nil {
		t.Fatal("trigger_price_source on a pov was sent")
	}
	_, err = CreateTriggerToProto(1, "BTC-USDT", "pov", nil, "buy", models.QtyFromDecimal("1"), "", refPrice("65000"), "", "", nil, nil, true, 8,
		CreateTriggerOptions{PovParticipationRateBps: refI32(1000), PovDurationMs: refI64(3_600_000)})
	if err == nil {
		t.Fatal("post_only on a pov was sent")
	}
}
