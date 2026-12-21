package codecs

import (
	stderrors "errors"
	"testing"

	sdkerrors "github.com/Fabric-Labs/polyester-sdk-go/errors"
	orderv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/orders/v1"
	"github.com/Fabric-Labs/polyester-sdk-go/models"
	"github.com/Fabric-Labs/polyester-sdk-go/publicid"
)

// The API's request validation lists every field a modify breaks and answers
// the first precise code among them, so a trigger ID of 0, whose rule answers
// ERROR_CODE_VALIDATION_ERROR, never hides a field with a code of its own.
// The ID's own refusal still answers when nothing else is refused, and before
// the handler's empty-patch check.
func TestModifyTriggerAZeroIDNeverHidesAPreciseCode(t *testing.T) {
	zero := publicid.Format(publicid.Trigger, 0)
	for _, tc := range []struct {
		name string
		opts ModifyTriggerOptions
		want orderv1.ErrorCode
	}{
		{"trigger price zero", ModifyTriggerOptions{TriggerPrice: refPrice("0")}, orderv1.ErrorCode_ERROR_CODE_TRIGGER_PRICE_INVALID},
		{"trailing distance ticks zero", ModifyTriggerOptions{TrailingDistanceTicks: refI64(0)}, orderv1.ErrorCode_ERROR_CODE_TRAILING_DISTANCE_INVALID},
		{"trailing distance bps zero", ModifyTriggerOptions{TrailingDistanceBps: refI32(0)}, orderv1.ErrorCode_ERROR_CODE_TRAILING_DISTANCE_INVALID},
		{"slippage ticks negative", ModifyTriggerOptions{MaxSlippageTicks: refI64(-1)}, orderv1.ErrorCode_ERROR_CODE_SLIPPAGE_TICKS_INVALID},
		{"slippage bps negative", ModifyTriggerOptions{MaxSlippageBps: refI32(-1)}, orderv1.ErrorCode_ERROR_CODE_SLIPPAGE_BPS_INVALID},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := ModifyTriggerToProto(zero, 1, "BTC-USDT", nil, tc.opts)
			requireCode(t, tc.name, err, tc.want)
			// It carries its own field's violation, as the API lists it.
			var validation *sdkerrors.ValidationError
			if !stderrors.As(err, &validation) || len(validation.Violations) == 0 || validation.Violations[0].FieldPath == "trigger_id" {
				t.Fatalf("violations %+v, want the refused field's", validation)
			}
		})
	}
	for name, opts := range map[string]ModifyTriggerOptions{
		"valid patch": {TriggerPrice: refPrice("100")},
		"empty patch": {},
	} {
		t.Run("zero id/"+name, func(t *testing.T) {
			_, err := ModifyTriggerToProto(zero, 1, "BTC-USDT", nil, opts)
			var validation *sdkerrors.ValidationError
			if !stderrors.As(err, &validation) || validation.Code != orderv1.ErrorCode_ERROR_CODE_VALIDATION_ERROR.String() {
				t.Fatalf("got %v, want the trigger ID's ERROR_CODE_VALIDATION_ERROR", err)
			}
			if len(validation.Violations) == 0 || validation.Violations[0].FieldPath != "trigger_id" || validation.Violations[0].RuleID != "fixed64.gt" {
				t.Fatalf("violations %+v, want trigger_id fixed64.gt", validation.Violations)
			}
		})
	}
}

// A CreateOco with symbol_id 0 breaks oco.symbol_id's uint32.gt, which
// answers ERROR_CODE_VALIDATION_ERROR: a later field with a code of its own
// answers instead, as the API answers the first precise code it validates.
func TestCreateOcoAZeroSymbolIDNeverHidesAPreciseCode(t *testing.T) {
	valid := func() models.CreateOcoInput {
		limit := models.PriceFromDecimal("71000")
		return models.CreateOcoInput{
			Symbol: "BTC-USDT", Side: "sell", Qty: models.QtyFromDecimal("0.001"),
			TakeProfit: models.RiskLegInput{TriggerPrice: models.PriceFromDecimal("70000"), LimitPrice: &limit},
			StopLoss:   models.RiskLegInput{TriggerPrice: models.PriceFromDecimal("60000")},
		}
	}
	zeroLimit := models.PriceFromDecimal("0")
	for _, tc := range []struct {
		name string
		edit func(*models.CreateOcoInput)
		want orderv1.ErrorCode
	}{
		{"qty zero", func(in *models.CreateOcoInput) { in.Qty = models.QtyFromScaledInt(0) }, orderv1.ErrorCode_ERROR_CODE_TRIGGER_QTY_INVALID},
		{"client list ID empty", func(in *models.CreateOcoInput) { empty := ""; in.ClientListID = &empty }, orderv1.ErrorCode_ERROR_CODE_CLIENT_LIST_ID_INVALID},
		{"stop-loss trigger price zero", func(in *models.CreateOcoInput) { in.StopLoss.TriggerPrice = models.PriceFromDecimal("0") }, orderv1.ErrorCode_ERROR_CODE_TRIGGER_PRICE_INVALID},
		{"take-profit limit price zero", func(in *models.CreateOcoInput) { in.TakeProfit.LimitPrice = &zeroLimit }, orderv1.ErrorCode_ERROR_CODE_BAD_PRICE},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in := valid()
			tc.edit(&in)
			_, err := CreateOcoToProto(0, in, nil, 8)
			requireCode(t, tc.name, err, tc.want)
			// It carries its own field's violation, as the API lists it.
			var validation *sdkerrors.ValidationError
			if !stderrors.As(err, &validation) || len(validation.Violations) == 0 || validation.Violations[0].FieldPath == "oco.symbol_id" {
				t.Fatalf("violations %+v, want the refused field's", validation)
			}
		})
	}
	t.Run("zero symbol id alone", func(t *testing.T) {
		_, err := CreateOcoToProto(0, valid(), nil, 8)
		var validation *sdkerrors.ValidationError
		if !stderrors.As(err, &validation) || validation.Code != orderv1.ErrorCode_ERROR_CODE_VALIDATION_ERROR.String() ||
			len(validation.Violations) == 0 || validation.Violations[0].FieldPath != "oco.symbol_id" {
			t.Fatalf("got %v, want oco.symbol_id's ERROR_CODE_VALIDATION_ERROR", err)
		}
	})
}
