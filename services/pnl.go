package services

import (
	"context"
	"fmt"
	"iter"
	"time"

	"github.com/Fabric-Labs/polyester-sdk-go/catalogs"
	"github.com/Fabric-Labs/polyester-sdk-go/codecs"
	"github.com/Fabric-Labs/polyester-sdk-go/codecs/decode"
	"github.com/Fabric-Labs/polyester-sdk-go/errors"
	pnlv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/pnl/v1"
	"github.com/Fabric-Labs/polyester-sdk-go/gen/pnl/v1/pnlv1connect"
	"github.com/Fabric-Labs/polyester-sdk-go/models"
	"github.com/Fabric-Labs/polyester-sdk-go/transport"
	"google.golang.org/protobuf/types/known/timestamppb"
)

// ProfitAndLossService reads the profit and loss of the main account or one
// sub-account, in USD (pnl.v1.ProfitAndLossService). Spot PnL uses the
// weighted average cost of each asset; every trade is valued at its execution
// time and every fee is a realized expense; deposits, withdrawals and
// transfers are never PnL. A dust conversion counts as a sale of the
// balances it converts (see models.ProfitAndLoss). Every read needs READ_PNL
// in the API key's policy.
//
// Without a sub-account, a main-account key reads the main account together
// with every sub-account it owns, and a sub-account key its own sub-account.
type ProfitAndLossService struct {
	transport *transport.Factory
	catalogs  *catalogs.Manager
	scoped    ScopedSubAccount
}

func NewProfitAndLossService(factory *transport.Factory, cats *catalogs.Manager, defaultSubAccountID *string) *ProfitAndLossService {
	if cats == nil {
		cats = catalogs.NewManager()
	}
	return &ProfitAndLossService{transport: factory, catalogs: cats, scoped: ScopedSubAccount{DefaultSubAccountID: defaultSubAccountID}}
}

func (s *ProfitAndLossService) client() pnlv1connect.ProfitAndLossServiceClient {
	return pnlv1connect.NewProfitAndLossServiceClient(s.transport.HTTP, s.transport.Config.APIURL, s.transport.ConnectOptions(true)...)
}

// ProfitAndLossParams selects the account, period and filters of a profit
// and loss or trading statistics read.
type ProfitAndLossParams struct {
	// Account and SubAccountID select the account, as for Balances.List.
	Account      AccountScope
	SubAccountID *string
	// Window is "today", "days_7", "days_30" or "lifetime". Every window ends
	// now and starts at 00:00 UTC of a day; lifetime starts on the day of the
	// account's first trade or transfer. Get requires it; GetTradingStatistics
	// requires it or Range, never both.
	Window string
	// Range selects explicit UTC days instead of Window, for
	// GetTradingStatistics only: for example to isolate one bot run on a
	// reused sub-account. Get refuses it before sending.
	Range *TradingStatisticsRange
	// Product filters by product: "" for every product, or "spot".
	Product string
	// Symbol or SymbolID filters by market (given both, they must name the
	// same market, which needs the loaded catalogs to check); neither reads
	// every market. Get filters only its Markets by it, not its totals or
	// holdings.
	Symbol   *string
	SymbolID *uint32
}

// TradingStatisticsRange is an explicit interval of UTC days for
// GetTradingStatistics. It covers both the trading activity and the daily
// returns: the return, drawdown and Sharpe figures leave out every day before
// StartTime.
type TradingStatisticsRange struct {
	// StartTime is the first day, inclusive, at 00:00 UTC (required). The
	// server refuses a day after today.
	StartTime time.Time
	// EndTime is the first day left out, at 00:00 UTC and after StartTime;
	// nil includes the latest published day, and the server caps a later
	// end there.
	EndTime *time.Time
}

// setTradingStatisticsPeriod sets the period oneof of a GetTradingStatistics
// request: exactly one of a window and a range.
func setTradingStatisticsPeriod(req *pnlv1.GetTradingStatisticsRequest, window string, rng *TradingStatisticsRange) error {
	const label = "pnl.get_trading_statistics"
	if rng == nil {
		value, err := codecs.ResolveProfitAndLossWindow(window)
		if err != nil {
			return err
		}
		req.Period = &pnlv1.GetTradingStatisticsRequest_Window{Window: value}
		return nil
	}
	if window != "" {
		return &errors.ValidationError{Msg: label + " takes a window or a range, not both"}
	}
	if err := checkUTCDay(label, "range.start_time", rng.StartTime); err != nil {
		return err
	}
	out := &pnlv1.TradingStatisticsRange{StartTime: timestamppb.New(rng.StartTime)}
	if rng.EndTime != nil {
		if err := checkUTCDay(label, "range.end_time", *rng.EndTime); err != nil {
			return err
		}
		if !rng.EndTime.After(rng.StartTime) {
			return &errors.ValidationError{Msg: label + " range.end_time must be after range.start_time"}
		}
		out.EndTime = timestamppb.New(*rng.EndTime)
	}
	req.Period = &pnlv1.GetTradingStatisticsRequest_Range{Range: out}
	return nil
}

func (s *ProfitAndLossService) params(ctx context.Context, params ProfitAndLossParams, label string) (subaccountID *uint64, product pnlv1.ProfitAndLossProduct, symbolID uint32, err error) {
	if product, err = codecs.ResolveProfitAndLossProduct(params.Product); err != nil {
		return
	}
	if err = s.scoped.ApplyOptionalSubaccountIDPtr(&subaccountID, params.Account, params.SubAccountID); err != nil {
		return
	}
	if namesSymbol(params.Symbol) {
		if err = awaitCatalogs(ctx, s.catalogs, true); err != nil {
			return
		}
	}
	symbolID, err = ResolveOptionalSymbolID(s.catalogs, params.Symbol, params.SymbolID, label)
	return
}

// Get reads the account's PnL over a window (GetProfitAndLoss): realized PnL
// after fees, the change in unrealized PnL, fees and volume, by product and by
// market, and every asset held now with its cost, entry price, mark and
// unrealized PnL. A figure that needs an unavailable price is nil, never
// "0", and Notices says why.
func (s *ProfitAndLossService) Get(ctx context.Context, params ProfitAndLossParams) (models.ProfitAndLoss, error) {
	if params.Range != nil {
		return models.ProfitAndLoss{}, &errors.ValidationError{Msg: "pnl.get takes a window, not a range"}
	}
	window, err := codecs.ResolveProfitAndLossWindow(params.Window)
	if err != nil {
		return models.ProfitAndLoss{}, err
	}
	sub, product, symbolID, err := s.params(ctx, params, "pnl.get")
	if err != nil {
		return models.ProfitAndLoss{}, err
	}
	req := &pnlv1.GetProfitAndLossRequest{SubaccountId: sub, Window: window, Product: product, SymbolId: symbolID}
	return UnaryAuth(ctx, s.transport, s.client().GetProfitAndLoss, req, decode.ProfitAndLossFromProto)
}

// GetTradingStatistics reads the account's trade count, volume, fees and
// realized PnL over a window or an explicit range of UTC days, with its
// completed sells and their win rate, and the time-weighted return, maximum
// drawdown and Sharpe ratio of its closed UTC days (GetTradingStatistics).
// Exactly one of params.Window and params.Range is required.
func (s *ProfitAndLossService) GetTradingStatistics(ctx context.Context, params ProfitAndLossParams) (models.TradingStatistics, error) {
	req := &pnlv1.GetTradingStatisticsRequest{}
	if err := setTradingStatisticsPeriod(req, params.Window, params.Range); err != nil {
		return models.TradingStatistics{}, err
	}
	sub, product, symbolID, err := s.params(ctx, params, "pnl.get_trading_statistics")
	if err != nil {
		return models.TradingStatistics{}, err
	}
	req.SubaccountId, req.Product, req.SymbolId = sub, product, symbolID
	return UnaryAuth(ctx, s.transport, s.client().GetTradingStatistics, req, decode.TradingStatisticsFromProto)
}

// ListDailyProfitAndLossParams selects a range of UTC days.
type ListDailyProfitAndLossParams struct {
	// Account and SubAccountID select the account, as for Balances.List.
	Account      AccountScope
	SubAccountID *string
	// StartTime (inclusive) and EndTime (exclusive) are required, each at
	// 00:00 UTC of a day, with EndTime after StartTime and at most
	// MaxDailyProfitAndLossDays days after it. Any other range is refused
	// with *errors.ValidationError before sending.
	StartTime time.Time
	EndTime   time.Time
	// Limit is the page size in days; 0 uses the server's default of 31.
	// At most 366.
	Limit int
	// PageToken continues from an earlier page's NextPageToken, with the
	// same account and days.
	PageToken string
}

// MaxDailyProfitAndLossDays is the most days one ListDaily range may span.
const MaxDailyProfitAndLossDays = 366

// checkDailyProfitAndLossRange refuses a range the contract refuses: both
// ends at 00:00 UTC of a day, within the protobuf timestamp range, the end
// after the start and at most MaxDailyProfitAndLossDays days after it.
func checkDailyProfitAndLossRange(start, end time.Time) error {
	if err := checkUTCDay("pnl.list_daily", "start_time", start); err != nil {
		return err
	}
	if err := checkUTCDay("pnl.list_daily", "end_time", end); err != nil {
		return err
	}
	if !end.After(start) {
		return &errors.ValidationError{Msg: "pnl.list_daily end_time must be after start_time"}
	}
	if end.After(start.UTC().AddDate(0, 0, MaxDailyProfitAndLossDays)) {
		return &errors.ValidationError{Msg: fmt.Sprintf("pnl.list_daily covers at most %d days", MaxDailyProfitAndLossDays)}
	}
	return nil
}

// checkUTCDay refuses a day bound the contract refuses: unset, outside the
// protobuf timestamp range, or not 00:00 UTC.
func checkUTCDay(label, name string, value time.Time) error {
	if value.IsZero() {
		return &errors.ValidationError{Msg: label + " requires " + name}
	}
	if err := timestamppb.New(value).CheckValid(); err != nil {
		return &errors.ValidationError{Msg: label + " " + name + " is outside the timestamp range"}
	}
	utc := value.UTC()
	if utc.Hour() != 0 || utc.Minute() != 0 || utc.Second() != 0 || utc.Nanosecond() != 0 {
		return &errors.ValidationError{Msg: label + " " + name + " must be 00:00 UTC of a day"}
	}
	return nil
}

// ListDaily reads one page of the account's PnL per UTC day, oldest first
// (ListDailyProfitAndLoss). Every day of the range through the current UTC
// day is listed, days without activity included; days after it are not, and
// a range that starts after today returns no days, no NextPageToken and its
// AsOf, without an error. The range is checked as sent, so a request is
// valid or not whatever day it is sent. A page token stays valid across a
// change of UTC day, and the list then runs through the new current day.
func (s *ProfitAndLossService) ListDaily(ctx context.Context, params ListDailyProfitAndLossParams) (models.DailyProfitAndLossList, error) {
	if err := checkDailyProfitAndLossRange(params.StartTime, params.EndTime); err != nil {
		return models.DailyProfitAndLossList{}, err
	}
	limit, err := PaginationLimit(params.Limit, "limit")
	if err != nil {
		return models.DailyProfitAndLossList{}, err
	}
	req := &pnlv1.ListDailyProfitAndLossRequest{
		StartTime: timestamppb.New(params.StartTime),
		EndTime:   timestamppb.New(params.EndTime),
		Limit:     limit,
		PageToken: params.PageToken,
	}
	if err := codecs.CheckPageLimit(req); err != nil {
		return models.DailyProfitAndLossList{}, err
	}
	if err := codecs.CheckContractString(req, "page_token", params.PageToken, "page_token"); err != nil {
		return models.DailyProfitAndLossList{}, err
	}
	if err := s.scoped.ApplyOptionalSubaccountIDPtr(&req.SubaccountId, params.Account, params.SubAccountID); err != nil {
		return models.DailyProfitAndLossList{}, err
	}
	return UnaryAuth(ctx, s.transport, s.client().ListDailyProfitAndLoss, req, decode.DailyProfitAndLossListFromProto)
}

// AllDaily iterates the days of params from params.PageToken (or the first
// day), following each page's NextPageToken. It stops at the first error.
// It yields the days only: a page's AsOf and ClosedTradesAsOf, which can
// change between pages, are not passed on. To show them, for example beside
// a day's WinRatePct, page with ListDaily and read each page's timestamps.
func (s *ProfitAndLossService) AllDaily(ctx context.Context, params ListDailyProfitAndLossParams) iter.Seq2[models.DailyProfitAndLoss, error] {
	return paginate(params.PageToken, func(token string) ([]models.DailyProfitAndLoss, string, error) {
		page := params
		page.PageToken = token
		list, err := s.ListDaily(ctx, page)
		return list.Days, list.NextPageToken, err
	})
}
