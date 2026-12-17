package models

import "time"

// Profit and loss figures are in USD. Every amount is an exact base-10
// decimal string, signed where its field says so: parse it with a decimal
// type, never a float. An optional figure (a *string) is nil when a price it
// needs is not available, which is distinct from "0"; Notices then says what
// the figures leave out.
//
// Notices hold the contract's ProfitAndLossNotice values without their
// prefix: "price_unavailable", "mark_unavailable", "unclassified_transfer",
// "quantity_shortfall", "equity_unavailable", "flow_unvalued",
// "sharpe_insufficient_days" (fewer than 14 usable daily returns),
// "sharpe_zero_variance" (a complete sample whose daily returns are all
// equal: show the Sharpe ratio as undefined),
// "closed_trade_coverage_unavailable" (order history does not cover the
// period, so the closed-sell figures are omitted) and
// "closed_trades_pending_publication" (the closed-sell figures await their
// first publication); a value newer than this SDK reads "unknown(N)".
// Products read "spot".
//
// Closed-sell figures count completed sells: a sell order closes when it
// fills, or on the day a partly filled one finishes or is canceled. Each
// count and the win rate is nil when the figures are not available, which is
// distinct from 0 (no qualifying sells); ClosedTradesAsOf is set exactly
// when they are.
//
// A dust conversion counts as a sale of the converted balances, in the
// period and on the day it completed: its proceeds, the asset received plus
// the conversion's fee valued at the received asset's USD price then, are
// shared among the converted balances in proportion to their quoted values.
// RealizedPnLUSD includes each balance's share less its average cost, less
// the fee; FeesUSD includes the fee; the asset received adds to its
// holding's cost-known quantity and CostUSD at that value. NetFlowUSD does
// not change, Markets never include a conversion, and GetTradingStatistics
// counts it only without a market filter. A converted balance of unknown
// cost leaves UntrackedQuantity and realizes nothing, but its fee counts in
// full.

// ProfitAndLoss is the account's profit and loss over a window, by product
// and market, with the assets it holds now.
type ProfitAndLoss struct {
	// WindowStart is the start of the window (UTC), inclusive.
	WindowStart *time.Time `json:"window_start,omitempty"`
	// AsOf is when the figures were last published. Trades and transfers
	// settled shortly before may not be included yet.
	AsOf *time.Time `json:"as_of,omitempty"`
	// MarkTime is the time of the prices that value holdings now.
	MarkTime *time.Time `json:"mark_time,omitempty"`
	// PnLUSD is RealizedPnLUSD plus the change in unrealized PnL over the
	// window, with deposits, withdrawals and transfers neutral.
	PnLUSD *string `json:"pnl_usd,omitempty"`
	// RealizedPnLUSD is the realized PnL of the window's trades and dust
	// conversions, after fees.
	RealizedPnLUSD string `json:"realized_pnl_usd"`
	// UnrealizedPnLChangeUSD is the change in unrealized PnL from the
	// window's start to now, net of transfers.
	UnrealizedPnLChangeUSD *string `json:"unrealized_pnl_change_usd,omitempty"`
	// UnrealizedPnLUSD is the unrealized PnL of the holdings now.
	UnrealizedPnLUSD *string `json:"unrealized_pnl_usd,omitempty"`
	// FeesUSD is the fees paid net of rebates; negative when rebates exceed
	// fees.
	FeesUSD string `json:"fees_usd"`
	// VolumeUSD is the traded volume, non-negative.
	VolumeUSD string                 `json:"volume_usd"`
	Products  []ProductProfitAndLoss `json:"products"`
	// Markets is the realized side per market, ordered by symbol ID; a dust
	// conversion is in no market.
	Markets []MarketProfitAndLoss `json:"markets"`
	// Holdings are the assets held now, ordered by asset ID.
	Holdings []HoldingProfitAndLoss `json:"holdings"`
	Notices  []string               `json:"notices,omitempty"`
}

// ProductProfitAndLoss is the PnL of one product over the window.
type ProductProfitAndLoss struct {
	Product        string `json:"product"`
	RealizedPnLUSD string `json:"realized_pnl_usd"`
	FeesUSD        string `json:"fees_usd"`
	VolumeUSD      string `json:"volume_usd"`
}

// MarketProfitAndLoss is the realized side of one market over the window.
type MarketProfitAndLoss struct {
	SymbolID       uint32 `json:"symbol_id"`
	Product        string `json:"product"`
	RealizedPnLUSD string `json:"realized_pnl_usd"`
	FeesUSD        string `json:"fees_usd"`
	VolumeUSD      string `json:"volume_usd"`
	// TradeCount counts the account's fills in the market.
	TradeCount uint64 `json:"trade_count"`
}

// HoldingProfitAndLoss is one asset the account holds now. Quantities are in
// whole units of the asset.
type HoldingProfitAndLoss struct {
	AssetID uint32 `json:"asset_id"`
	// PositionQuantity is the quantity held: the quantity with a known cost
	// plus UntrackedQuantity.
	PositionQuantity string `json:"position_quantity"`
	// UntrackedQuantity has no known cost, such as deposited coins, and
	// never counts toward PnL.
	UntrackedQuantity string `json:"untracked_quantity"`
	// CostUSD is the cost of the quantity with a known cost.
	CostUSD string `json:"cost_usd"`
	// EntryPriceUSD is the average entry price per unit; nil when no
	// quantity has a known cost.
	EntryPriceUSD *string `json:"entry_price_usd,omitempty"`
	// MarkPriceUSD is the current price per unit; nil when not available.
	// It is set whenever a mark is available, also when no quantity has a
	// known cost: the holding is worth PositionQuantity times MarkPriceUSD
	// (decimal arithmetic). Summed over the holdings with a mark, that is a
	// subtotal when some have none.
	MarkPriceUSD *string `json:"mark_price_usd,omitempty"`
	// UnrealizedPnLUSD covers only the quantity with a known cost. It is nil
	// when MarkPriceUSD is or when no quantity has a known cost (show a
	// dash), and "0" is a calculated zero.
	UnrealizedPnLUSD *string `json:"unrealized_pnl_usd,omitempty"`
}

// DailyProfitAndLoss is one UTC day of an account. A day's return is
// (end - start - flow) / (start + flow / 2) of its StartEquityUSD,
// EndEquityUSD and NetFlowUSD. A day that starts with no equity starts at its
// first deposit, with return (end - flow) / flow.
type DailyProfitAndLoss struct {
	// Day is the day at 00:00 UTC.
	Day *time.Time `json:"day,omitempty"`
	// PnLUSD is RealizedPnLUSD plus the change in unrealized PnL from the
	// previous day's close, with transfers neutral.
	PnLUSD         *string `json:"pnl_usd,omitempty"`
	RealizedPnLUSD string  `json:"realized_pnl_usd"`
	// UnrealizedPnLAtCloseUSD is nil when a price it needs is not available,
	// as for today before it closes.
	UnrealizedPnLAtCloseUSD *string  `json:"unrealized_pnl_at_close_usd,omitempty"`
	FeesUSD                 string   `json:"fees_usd"`
	VolumeUSD               string   `json:"volume_usd"`
	TradeCount              uint64   `json:"trade_count"`
	Notices                 []string `json:"notices,omitempty"`
	// StartEquityUSD is the account's equity at the 00:00 UTC that starts
	// the day: everything it owns, reserved funds included. It equals the
	// previous day's EndEquityUSD.
	StartEquityUSD *string `json:"start_equity_usd,omitempty"`
	// EndEquityUSD is the equity at the 00:00 UTC that ends the day; nil for
	// today until the day closes.
	EndEquityUSD *string `json:"end_equity_usd,omitempty"`
	// NetFlowUSD is deposits and transfers in minus withdrawals and
	// transfers out, each valued when it settled. A dust conversion is not a
	// flow.
	NetFlowUSD *string `json:"net_flow_usd,omitempty"`
	// ClosedTradeCount counts the day's closed sells with a known cost and a
	// USD value, break-even sells included.
	ClosedTradeCount *uint64 `json:"closed_trade_count,omitempty"`
	// WinningTradeCount counts those with a strictly positive profit after
	// their share of fees.
	WinningTradeCount *uint64 `json:"winning_trade_count,omitempty"`
	// UntrackedClosedTradeCount counts completed sells of which every unit
	// had an unknown cost.
	UntrackedClosedTradeCount *uint64 `json:"untracked_closed_trade_count,omitempty"`
	// PreCoverageClosedTradeCount counts completed sells whose earlier orders
	// precede the available order history.
	PreCoverageClosedTradeCount *uint64 `json:"pre_coverage_closed_trade_count,omitempty"`
	// UnvaluedClosedTradeCount counts completed known-cost sells without a
	// USD price.
	UnvaluedClosedTradeCount *uint64 `json:"unvalued_closed_trade_count,omitempty"`
	// WinRatePct is WinningTradeCount as a percentage of ClosedTradeCount
	// ("75" is 75%); nil when that count is 0 or not available.
	WinRatePct *string `json:"win_rate_pct,omitempty"`
	// MaxDrawdownPct is the largest fall in percent of the flow-adjusted
	// return since the list's first day, through this day's close. Every page
	// of a list measures from that same first day. Nil before a final close,
	// before funding, or when equity or net flow is not available.
	MaxDrawdownPct *string `json:"max_drawdown_pct,omitempty"`
	// Sharpe is the annualized Sharpe ratio at this day's final close, over
	// the trailing 30 UTC days from the list's first day on, as for
	// TradingStatistics.Sharpe.
	Sharpe *string `json:"sharpe,omitempty"`
	// SharpeDays counts the usable daily returns of Sharpe's sample, 0 to 30.
	SharpeDays uint32 `json:"sharpe_days"`
}

// DailyProfitAndLossList is one page of days, oldest first. Every day of the
// range through the current UTC day is listed, days without activity
// included; days after it are not, so a range that starts after today has
// no days and no NextPageToken. Read each row's Day rather than counting
// rows.
type DailyProfitAndLossList struct {
	Days []DailyProfitAndLoss `json:"days"`
	// NextPageToken continues the list; empty on the last page.
	NextPageToken string `json:"next_page_token"`
	// AsOf is the time through which the inputs of the latest publication
	// were observed. A sell closing can advance it even when the amounts stay
	// the same.
	AsOf *time.Time `json:"as_of,omitempty"`
	// ClosedTradesAsOf is the time through which the inputs of the closed-sell
	// figures were observed, at or before AsOf; nil exactly when those figures
	// are not available. Sells closed between the two can affect realized PnL
	// and the win rate differently: show it alongside the win rate.
	ClosedTradesAsOf *time.Time `json:"closed_trades_as_of,omitempty"`
}

// TradingStatistics summarizes the account's trading over a window or an
// explicit range of UTC days. The trade count, volume, fees, realized PnL and
// closed-sell figures cover the period, today included; the return figures
// cover closed UTC days only, for the whole account whatever symbol and
// product select.
type TradingStatistics struct {
	WindowStart *time.Time `json:"window_start,omitempty"`
	// AsOf is the time through which the inputs of the latest publication
	// were observed. A sell closing can advance it even when the amounts stay
	// the same.
	AsOf           *time.Time `json:"as_of,omitempty"`
	TradeCount     uint64     `json:"trade_count"`
	VolumeUSD      string     `json:"volume_usd"`
	FeesUSD        string     `json:"fees_usd"`
	RealizedPnLUSD string     `json:"realized_pnl_usd"`
	Notices        []string   `json:"notices,omitempty"`
	// ReturnPct is the time-weighted return in percent ("1.25" is 1.25%),
	// deposits and withdrawals excluded; nil when a day's equity or net flow
	// is not available, or the window has no closed day (TODAY).
	ReturnPct *string `json:"return_pct,omitempty"`
	// MaxDrawdownPct is the largest fall in percent of the compounded return
	// from a previous peak, at day closes.
	MaxDrawdownPct *string `json:"max_drawdown_pct,omitempty"`
	// Sharpe is the annualized Sharpe ratio of the trailing 30 UTC days ending
	// at the last final close (a range leaves out the days before its start):
	// the mean daily return over its sample standard deviation, times the
	// square root of 365, a plain ratio. Nil below 14 usable daily returns
	// (notice "sharpe_insufficient_days"), when a complete sample's returns do
	// not vary (notice "sharpe_zero_variance": the ratio is undefined), when
	// equity or flow is not available, and for "today". A fixed 7-day window
	// can therefore use up to 30 returns.
	Sharpe *string `json:"sharpe,omitempty"`
	// SharpeDays counts the usable daily returns of Sharpe's sample, 0 to 30:
	// a funded day with a zero return counts, days before the first funding
	// do not.
	SharpeDays uint32 `json:"sharpe_days"`
	// ReturnDays counts the daily returns ReturnPct and MaxDrawdownPct are
	// based on.
	ReturnDays uint32 `json:"return_days"`
	// ClosedTradeCount counts the period's closed sells with a known cost and
	// a USD value, break-even sells included.
	ClosedTradeCount *uint64 `json:"closed_trade_count,omitempty"`
	// WinningTradeCount counts those with a strictly positive profit after
	// their share of fees.
	WinningTradeCount *uint64 `json:"winning_trade_count,omitempty"`
	// UntrackedClosedTradeCount counts completed sells of which every unit
	// had an unknown cost.
	UntrackedClosedTradeCount *uint64 `json:"untracked_closed_trade_count,omitempty"`
	// PreCoverageClosedTradeCount counts completed sells whose earlier orders
	// precede the available order history.
	PreCoverageClosedTradeCount *uint64 `json:"pre_coverage_closed_trade_count,omitempty"`
	// UnvaluedClosedTradeCount counts completed known-cost sells without a
	// USD price.
	UnvaluedClosedTradeCount *uint64 `json:"unvalued_closed_trade_count,omitempty"`
	// WinRatePct is WinningTradeCount as a percentage of ClosedTradeCount
	// ("75" is 75%); nil when that count is 0 or not available.
	WinRatePct *string `json:"win_rate_pct,omitempty"`
	// BestClosedTradePnLUSD and WorstClosedTradePnLUSD are the highest and
	// lowest realized profit after fees of one qualifying sell, signed; nil
	// when there was none.
	BestClosedTradePnLUSD  *string `json:"best_closed_trade_pnl_usd,omitempty"`
	WorstClosedTradePnLUSD *string `json:"worst_closed_trade_pnl_usd,omitempty"`
	// ClosedTradesAsOf is the time through which the inputs of the closed-sell
	// figures were observed, at or before AsOf; nil exactly when those figures
	// are not available. Sells closed between the two can affect realized PnL
	// and the win rate differently: show it alongside the win rate.
	ClosedTradesAsOf *time.Time `json:"closed_trades_as_of,omitempty"`
	// CoverageStartTime is the earliest time order history covers for the
	// selected market when the period starts before it; nil for a read of
	// every market or when the start is not known.
	CoverageStartTime *time.Time `json:"coverage_start_time,omitempty"`
}
