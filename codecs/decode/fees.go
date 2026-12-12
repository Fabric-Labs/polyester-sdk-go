package decode

import (
	"fmt"

	"github.com/Fabric-Labs/polyester-sdk-go/catalogs"
	sdkerrors "github.com/Fabric-Labs/polyester-sdk-go/errors"
	feesv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/fees/v1"
	"github.com/Fabric-Labs/polyester-sdk-go/models"
)

// SpotFeeRateFromProto decodes one effective spot fee row. A row without its
// maker, taker, reserve or post-only reserve rate, each required by the
// contract, returns a *errors.ResponseContractError.
func SpotFeeRateFromProto(msg *feesv1.SpotFeeRate, cats *catalogs.Manager) (models.SpotFeeRate, error) {
	if msg == nil {
		return models.SpotFeeRate{}, nil
	}
	for _, rate := range []struct{ field, value string }{
		{"maker_fee_rate_percent", msg.GetMakerFeeRatePercent()},
		{"taker_fee_rate_percent", msg.GetTakerFeeRatePercent()},
		{"reserve_fee_rate_percent", msg.GetReserveFeeRatePercent()},
		{"post_only_reserve_fee_rate_percent", msg.GetPostOnlyReserveFeeRatePercent()},
	} {
		if rate.value == "" {
			return models.SpotFeeRate{}, &sdkerrors.ResponseContractError{
				Operation: "GetSpotFeeRates",
				Msg:       fmt.Sprintf("fee rate of market %d has no %s", msg.GetSymbolId(), rate.field),
			}
		}
	}
	return models.SpotFeeRate{
		SymbolID:                      msg.GetSymbolId(),
		Symbol:                        catalogSymbol(cats, msg.GetSymbolId()),
		MakerFeeRatePercent:           msg.GetMakerFeeRatePercent(),
		TakerFeeRatePercent:           msg.GetTakerFeeRatePercent(),
		VIPTier:                       msg.GetVipTier(),
		ReserveFeeRatePercent:         msg.GetReserveFeeRatePercent(),
		PostOnlyReserveFeeRatePercent: msg.GetPostOnlyReserveFeeRatePercent(),
		NextChangeAt:                  timestampTime(msg.GetNextChangeAt()),
		Breakdown:                     spotFeeBreakdown(msg.GetBreakdown()),
	}, nil
}

// SpotFeeRatesListFromProto decodes GetSpotFeeRatesResponse.
func SpotFeeRatesListFromProto(msg *feesv1.GetSpotFeeRatesResponse, cats *catalogs.Manager) (models.SpotFeeRatesList, error) {
	rows := msg.GetFeeRates()
	out := make([]models.SpotFeeRate, 0, len(rows))
	for _, item := range rows {
		if item == nil {
			continue
		}
		row, err := SpotFeeRateFromProto(item, cats)
		if err != nil {
			return models.SpotFeeRatesList{}, err
		}
		out = append(out, row)
	}
	return models.SpotFeeRatesList{FeeRates: out}, nil
}

func spotFeeBreakdown(msg *feesv1.SpotFeeRateBreakdown) *models.SpotFeeRateBreakdown {
	if msg == nil {
		return nil
	}
	discounts := make([]models.SpotFeeDiscount, 0, len(msg.GetAccountDiscounts()))
	for _, item := range msg.GetAccountDiscounts() {
		if item != nil {
			discounts = append(discounts, *spotFeeDiscount(item))
		}
	}
	return &models.SpotFeeRateBreakdown{
		TierMakerFeeRatePercent: msg.GetTierMakerFeeRatePercent(),
		TierTakerFeeRatePercent: msg.GetTierTakerFeeRatePercent(),
		MarketMultiplier:        spotFeeMultiplier(msg.GetMarketMultiplier()),
		AccountDiscounts:        discounts,
		ReferralDiscount:        spotFeeDiscount(msg.GetReferralDiscount()),
	}
}
func spotFeeMultiplier(msg *feesv1.SpotFeeMultiplier) *models.SpotFeeMultiplier {
	if msg == nil {
		return nil
	}
	return &models.SpotFeeMultiplier{
		MakerMultiplierPercent: msg.GetMakerMultiplierPercent(),
		TakerMultiplierPercent: msg.GetTakerMultiplierPercent(),
		EffectiveFrom:          timestampTime(msg.GetEffectiveFrom()),
		EffectiveTo:            timestampTime(msg.GetEffectiveTo()),
	}
}
func spotFeeDiscount(msg *feesv1.SpotFeeDiscount) *models.SpotFeeDiscount {
	if msg == nil {
		return nil
	}
	return &models.SpotFeeDiscount{
		MakerDiscountPercent: msg.GetMakerDiscountPercent(),
		TakerDiscountPercent: msg.GetTakerDiscountPercent(),
		AllMarkets:           msg.GetAllMarkets(),
		EffectiveFrom:        timestampTime(msg.GetEffectiveFrom()),
		EffectiveTo:          timestampTime(msg.GetEffectiveTo()),
	}
}
