package decode

import (
	"fmt"

	"github.com/Fabric-Labs/polyester-sdk-go/codecs"
	sdkerrors "github.com/Fabric-Labs/polyester-sdk-go/errors"
	ledgerrdv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/ledger/read/v1"
	typev1 "github.com/Fabric-Labs/polyester-sdk-go/gen/polyester/type/v1"
	"github.com/Fabric-Labs/polyester-sdk-go/models"
)

var balanceRangeLabels = map[ledgerrdv1.BalanceRange]string{
	ledgerrdv1.BalanceRange_DAY_1: "1d", ledgerrdv1.BalanceRange_DAY_7: "7d",
	ledgerrdv1.BalanceRange_DAY_30: "30d", ledgerrdv1.BalanceRange_DAY_90: "90d",
	ledgerrdv1.BalanceRange_DAY_180: "180d", ledgerrdv1.BalanceRange_DAY_365: "365d",
}

func u128(msg *typev1.U128) string {
	if msg == nil {
		return "0"
	}
	return codecs.U128ToStr(msg.GetHi(), msg.GetLo())
}

func AssetBalanceFromProto(msg *ledgerrdv1.AssetBalance) models.AssetBalance {
	return models.AssetBalance{
		AssetID:         msg.GetAssetId(),
		Trading:         u128(msg.GetTrading()),
		Funding:         u128(msg.GetFunding()),
		Reserved:        u128(msg.GetReserved()),
		Available:       u128(msg.GetAvailable()),
		FundingRevision: msg.GetFundingRevision(),
	}
}

// BalancesListFromProto decodes a GetBalances reply. A balance without its
// asset_id returns a *errors.ResponseContractError.
func BalancesListFromProto(msg *ledgerrdv1.GetBalancesResponse) (models.BalancesList, error) {
	return balancesList("GetBalances", msg)
}

func balancesList(operation string, msg *ledgerrdv1.GetBalancesResponse) (models.BalancesList, error) {
	out := make([]models.AssetBalance, 0, len(msg.GetBalances()))
	for _, b := range msg.GetBalances() {
		if err := requireID(operation, "asset_id", uint64(b.GetAssetId())); err != nil {
			return models.BalancesList{}, err
		}
		out = append(out, AssetBalanceFromProto(b))
	}
	return models.BalancesList{
		Balances:                  out,
		TradingEpoch:              msg.GetTradingEpoch(),
		TradingSequence:           msg.GetTradingSequence(),
		TradingAppliedThroughTsNs: msg.GetTradingAppliedThroughTsNs(),
	}, nil
}

// BalanceHistoryFromProto decodes balance chart series. Each point is the
// exact balance at the 18-decimal ledger scale, decoded from its U128 without
// rounding. A series without its asset_id, or whose number of balances
// differs from the response's points, returns a *errors.ResponseContractError:
// a server on the previous contract sends no balances.
func BalanceHistoryFromProto(msg *ledgerrdv1.GetBalanceHistoryResponse) (models.BalanceHistory, error) {
	if err := historyWindow("GetBalanceHistory", msg.GetStartTsSec(), msg.GetEndTsSec()); err != nil {
		return models.BalanceHistory{}, err
	}
	series := make([]models.BalanceHistorySeries, 0, len(msg.GetSeries()))
	points := int(msg.GetPoints())
	for _, s := range msg.GetSeries() {
		if err := requireID("GetBalanceHistory", "asset_id", uint64(s.GetAssetId())); err != nil {
			return models.BalanceHistory{}, err
		}
		raw := s.GetBalance()
		if len(raw) != points {
			return models.BalanceHistory{}, &sdkerrors.ResponseContractError{
				Operation: "GetBalanceHistory",
				Msg:       fmt.Sprintf("series for asset %d has %d balances, expected %d points", s.GetAssetId(), len(raw), points),
			}
		}
		assetID := s.GetAssetId()
		balances := make([]models.AssetAmountScaled, len(raw))
		for i, v := range raw {
			balances[i] = codecs.DecodeAssetAmountBig(codecs.U128ToBig(v.GetHi(), v.GetLo()), codecs.LedgerScale, models.QuantityDomainLedgerE18, &assetID)
		}
		series = append(series, models.BalanceHistorySeries{AssetID: assetID, AccountCode: int32(s.GetAccountCode()), Balance: balances})
	}
	return models.BalanceHistory{Range: balanceRangeLabels[msg.GetRange()], Bucket: msg.GetBucket(), StartTsSec: int64(msg.GetStartTsSec()), EndTsSec: int64(msg.GetEndTsSec()), Points: points, Series: series}, nil
}

// historyWindow refuses a history whose first point comes after its last.
func historyWindow(operation string, start, end uint32) error {
	if start > end {
		return &sdkerrors.ResponseContractError{
			Operation: operation,
			Msg:       fmt.Sprintf("start_ts_sec %d is after end_ts_sec %d", start, end),
		}
	}
	return nil
}

// EquityHistoryFromProto decodes equity chart series. An equity series or
// BTC price series without one value per point, or a window that ends
// before it starts, returns a *errors.ResponseContractError, as a balance
// history's misaligned series does.
func EquityHistoryFromProto(msg *ledgerrdv1.GetEquityHistorySeriesResponse) (models.EquityHistory, error) {
	if err := historyWindow("GetEquityHistorySeries", msg.GetStartTsSec(), msg.GetEndTsSec()); err != nil {
		return models.EquityHistory{}, err
	}
	points := int(msg.GetPoints())
	series := make([]models.EquityHistorySeries, 0, len(msg.GetSeries()))
	for i, s := range msg.GetSeries() {
		if len(s.GetEquityQ()) != points {
			return models.EquityHistory{}, &sdkerrors.ResponseContractError{
				Operation: "GetEquityHistorySeries",
				Msg:       fmt.Sprintf("series %d has %d values, expected %d points", i, len(s.GetEquityQ()), points),
			}
		}
		series = append(series, equityHistorySeriesFromProto(s))
	}
	if len(msg.GetBtcPricesQ()) != points {
		return models.EquityHistory{}, &sdkerrors.ResponseContractError{
			Operation: "GetEquityHistorySeries",
			Msg:       fmt.Sprintf("btc_prices_q has %d values, expected %d points", len(msg.GetBtcPricesQ()), points),
		}
	}
	return models.EquityHistory{Range: balanceRangeLabels[msg.GetRange()], Bucket: msg.GetBucket(), StartTsSec: int64(msg.GetStartTsSec()), EndTsSec: int64(msg.GetEndTsSec()), QuoteAsset: msg.GetQuoteAsset(), Points: int(msg.GetPoints()), Series: series, BTCPricesQ: append([]int64{}, msg.GetBtcPricesQ()...)}, nil
}

func equityHistorySeriesFromProto(s *ledgerrdv1.EquitySeries) models.EquityHistorySeries {
	row := models.EquityHistorySeries{EquityQ: append([]int64(nil), s.GetEquityQ()...)}
	switch grouping := s.GetGrouping().(type) {
	case *ledgerrdv1.EquitySeries_Account:
		if a := grouping.Account; a != nil {
			row.AccountCode = uint32(a.GetAccountCode())
			row.AccountName = a.GetName()
		}
	case *ledgerrdv1.EquitySeries_Asset:
		if a := grouping.Asset; a != nil {
			row.AssetID = a.GetId()
			row.AssetSymbol = a.GetSymbol()
		}
	case *ledgerrdv1.EquitySeries_PortfolioAccount:
		if a := grouping.PortfolioAccount; a != nil {
			if a.AccountId != nil {
				row.PortfolioAccountID = codecs.FormatUint64ID(*a.AccountId)
			}
			row.PortfolioRemaining = a.GetRemaining()
		}
	}
	return row
}
