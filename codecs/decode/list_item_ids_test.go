package decode_test

import (
	"errors"
	"testing"

	"github.com/Fabric-Labs/polyester-sdk-go/codecs/decode"
	sdkerrors "github.com/Fabric-Labs/polyester-sdk-go/errors"
	authv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/auth/v1"
	ledgerrdv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/ledger/read/v1"
	marketoverviewv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/marketoverview/v1"
	orderv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/orders/v1"
	transferv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/transfer/v1"
)

// A list item without its identifying ID is refused as an order, trigger or
// transfer without its ID already is: a trade (of a trades page or of an
// order) without its match_id, order_id or symbol_id, a balance, balance
// history series or dust balance (listed or quoted) without its asset_id, and
// a market without its symbol_id. None of these IDs is ever 0: match IDs start
// above 0, and asset 0 and symbol 0 are "all" in requests.
func TestListItemWithoutItsIDIsRefused(t *testing.T) {
	cases := []struct {
		name, operation, field string
		decode                 func() error
	}{
		{"user trades", "GetUserTrades", "match_id", func() error {
			return ignoreResult(decode.UserTradesListFromProto(&orderv1.GetUserTradesResponse{Trades: []*orderv1.UserTrade{{}}}))
		}},
		{"user trade without order_id", "GetUserTrades", "order_id", func() error {
			return ignoreResult(decode.UserTradesListFromProto(&orderv1.GetUserTradesResponse{Trades: []*orderv1.UserTrade{{MatchId: 9, SymbolId: 1}}}))
		}},
		{"user trade without symbol_id", "GetUserTrades", "symbol_id", func() error {
			return ignoreResult(decode.UserTradesListFromProto(&orderv1.GetUserTradesResponse{Trades: []*orderv1.UserTrade{{MatchId: 9, OrderId: 7}}}))
		}},
		{"order trades", "GetOrder", "match_id", func() error {
			return ignoreResult(decode.GetOrderFromProto(&orderv1.GetOrderResponse{Order: &orderv1.Order{OrderId: 7}, Trades: []*orderv1.UserTrade{{}}}))
		}},
		{"balances", "GetBalances", "asset_id", func() error {
			return ignoreResult(decode.BalancesListFromProto(&ledgerrdv1.GetBalancesResponse{Balances: []*ledgerrdv1.AssetBalance{{}}}))
		}},
		{"sub-account balances", "GetSubaccount", "asset_id", func() error {
			return ignoreResult(decode.GetSubaccountFromProto(&authv1.GetSubaccountResponse{
				Subaccount: &authv1.Subaccount{Id: 4},
				Balances:   &ledgerrdv1.GetBalancesResponse{Balances: []*ledgerrdv1.AssetBalance{{}}},
			}))
		}},
		{"balance history", "GetBalanceHistory", "asset_id", func() error {
			return ignoreResult(decode.BalanceHistoryFromProto(&ledgerrdv1.GetBalanceHistoryResponse{Series: []*ledgerrdv1.BalanceSeries{{}}}))
		}},
		{"dust balances", "ListDustBalances", "asset_id", func() error {
			return ignoreResult(decode.DustBalancesFromProto(&transferv1.ListDustBalancesResponse{Balances: []*transferv1.DustBalance{{}}}))
		}},
		{"dust quote", "QuoteDustConversion", "asset_id", func() error {
			return ignoreResult(decode.DustQuoteFromProto(&transferv1.QuoteDustConversionResponse{Balances: []*transferv1.DustBalance{{}}}))
		}},
		{"market overview", "ListMarketOverview", "symbol_id", func() error {
			return ignoreResult(decode.MarketOverviewListFromProto(&marketoverviewv1.ListMarketOverviewResponse{Markets: []*marketoverviewv1.MarketOverview{{}}}, nil))
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := tc.decode()
			var contract *sdkerrors.ResponseContractError
			if !errors.As(err, &contract) || contract.Operation != tc.operation || contract.Msg != "missing "+tc.field {
				t.Fatalf("got %v, want %s refused for missing %s", err, tc.operation, tc.field)
			}
		})
	}
}

// An empty list stays an empty list.
func TestEmptyListsStayEmpty(t *testing.T) {
	trades, err := decode.UserTradesListFromProto(&orderv1.GetUserTradesResponse{})
	if err != nil || len(trades.Trades) != 0 {
		t.Fatalf("trades=%+v err=%v", trades, err)
	}
	balances, err := decode.BalancesListFromProto(&ledgerrdv1.GetBalancesResponse{})
	if err != nil || len(balances.Balances) != 0 {
		t.Fatalf("balances=%+v err=%v", balances, err)
	}
	history, err := decode.BalanceHistoryFromProto(&ledgerrdv1.GetBalanceHistoryResponse{})
	if err != nil || len(history.Series) != 0 {
		t.Fatalf("history=%+v err=%v", history, err)
	}
	dust, err := decode.DustBalancesFromProto(&transferv1.ListDustBalancesResponse{})
	if err != nil || len(dust.Balances) != 0 {
		t.Fatalf("dust=%+v err=%v", dust, err)
	}
	markets, err := decode.MarketOverviewListFromProto(&marketoverviewv1.ListMarketOverviewResponse{}, nil)
	if err != nil || len(markets.Markets) != 0 {
		t.Fatalf("markets=%+v err=%v", markets, err)
	}
}

// A real item with zero amounts and quantities decodes, and so does a series
// with zero points of a real asset.
func TestRealListItemsWithZeroAmountsDecode(t *testing.T) {
	trades, err := decode.UserTradesListFromProto(&orderv1.GetUserTradesResponse{Trades: []*orderv1.UserTrade{{MatchId: 9, OrderId: 7, SymbolId: 1}}})
	if err != nil || len(trades.Trades) != 1 || trades.Trades[0].MatchID != "9" || trades.Trades[0].SymbolID != 1 || trades.Trades[0].Qty.Scaled() != 0 {
		t.Fatalf("trades=%+v err=%v", trades, err)
	}
	balances, err := decode.BalancesListFromProto(&ledgerrdv1.GetBalancesResponse{Balances: []*ledgerrdv1.AssetBalance{{AssetId: 3}}})
	if err != nil || len(balances.Balances) != 1 || balances.Balances[0].AssetID != 3 || balances.Balances[0].Trading != "0" || balances.Balances[0].Available != "0" {
		t.Fatalf("balances=%+v err=%v", balances, err)
	}
	history, err := decode.BalanceHistoryFromProto(&ledgerrdv1.GetBalanceHistoryResponse{Series: []*ledgerrdv1.BalanceSeries{{AssetId: 3}}})
	if err != nil || len(history.Series) != 1 || history.Series[0].AssetID != 3 || len(history.Series[0].Balance) != 0 {
		t.Fatalf("history=%+v err=%v", history, err)
	}
	dust, err := decode.DustBalancesFromProto(&transferv1.ListDustBalancesResponse{Balances: []*transferv1.DustBalance{{AssetId: 3}}})
	if err != nil || len(dust.Balances) != 1 || dust.Balances[0].AssetID != 3 || dust.Balances[0].Amount.Scaled().Sign() != 0 {
		t.Fatalf("dust=%+v err=%v", dust, err)
	}
	markets, err := decode.MarketOverviewListFromProto(&marketoverviewv1.ListMarketOverviewResponse{Markets: []*marketoverviewv1.MarketOverview{{SymbolId: 1}}}, nil)
	if err != nil || len(markets.Markets) != 1 || markets.Markets[0].SymbolID != 1 {
		t.Fatalf("markets=%+v err=%v", markets, err)
	}
	sub, err := decode.GetSubaccountFromProto(&authv1.GetSubaccountResponse{
		Subaccount: &authv1.Subaccount{Id: 4},
		Balances:   &ledgerrdv1.GetBalancesResponse{Balances: []*ledgerrdv1.AssetBalance{{AssetId: 3}}},
	})
	if err != nil || sub.Balances == nil || len(sub.Balances.Balances) != 1 || sub.Balances.Balances[0].Trading != "0" {
		t.Fatalf("sub-account=%+v err=%v", sub, err)
	}
}
