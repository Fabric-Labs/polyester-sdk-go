package services

import (
	"context"
	"slices"
	"strings"

	"github.com/Fabric-Labs/polyester-sdk-go/catalogs"
	"github.com/Fabric-Labs/polyester-sdk-go/codecs"
	"github.com/Fabric-Labs/polyester-sdk-go/codecs/decode"
	"github.com/Fabric-Labs/polyester-sdk-go/errors"
	marketoverviewv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/marketoverview/v1"
	"github.com/Fabric-Labs/polyester-sdk-go/gen/marketoverview/v1/marketoverviewv1connect"
	mosub "github.com/Fabric-Labs/polyester-sdk-go/marketoverview"
	"github.com/Fabric-Labs/polyester-sdk-go/models"
	"github.com/Fabric-Labs/polyester-sdk-go/realtime"
	"github.com/Fabric-Labs/polyester-sdk-go/transport"
	"google.golang.org/protobuf/proto"
)

type MarketOverviewService struct {
	transport *transport.Factory
	catalogs  *catalogs.Manager
	realtime  RealtimeClient
}

func NewMarketOverviewService(factory *transport.Factory, cats *catalogs.Manager, realtime RealtimeClient) *MarketOverviewService {
	if cats == nil {
		cats = catalogs.NewManager()
	}
	return &MarketOverviewService{transport: factory, catalogs: cats, realtime: realtime}
}

func (s *MarketOverviewService) client() marketoverviewv1connect.MarketOverviewServiceClient {
	return marketoverviewv1connect.NewMarketOverviewServiceClient(s.transport.HTTP, s.transport.Config.APIURL, s.transport.ConnectOptions(false)...)
}

// ListMarketOverviewParams selects a market overview page for ListWith.
type ListMarketOverviewParams struct {
	// Symbols lists only these markets; nil or empty lists every market.
	Symbols []string
	// Limit is the page size; 0 asks for the server's default (50).
	Limit int
	// PageToken continues from an earlier page's NextPageToken. A token is
	// bound to the symbols, OrderBy and Sort it was returned for: send it with
	// the same ones, or the server refuses it. "" reads the first page.
	PageToken string
	// IncludeSparklines asks for each row's sparklines.
	IncludeSparklines bool
	// OrderBy is the sort key: "change_24h_bps" (the absolute 24h change),
	// "volume_24h_usd" (markets without a USD volume sort last either way),
	// "last_price" or "date_added" (listing time). "" sends none: the server
	// sorts by descending 24h USD volume.
	OrderBy string
	// Sort is "asc" or "desc"; "" sends none, for the server's default.
	Sort string
	// SparklineIntervals picks the sparklines IncludeSparklines returns:
	// SPARKLINE_1H, SPARKLINE_24H, SPARKLINE_1W or SPARKLINE_1M, as
	// models.MarketOverviewSparkline.Interval reads them. Empty asks for the
	// server's default, the 24h one.
	SparklineIntervals []string
	// LastPrice, Change24h and Volume24h filter by the last price in ticks,
	// the signed 24h change in basis points and the 24h USD volume (scaled
	// 1e6). Each bound is inclusive and an unset one leaves that side open; a
	// market is listed only when it matches every filter given, and filters
	// apply before sorting and paging, so a PageToken is bound to them too.
	// With a bound set, a market with no trade yet, an unknown 24h open or no
	// USD volume never matches its filter. Nil sends none.
	LastPrice *marketoverviewv1.PriceTicksRange
	Change24h *marketoverviewv1.BpsRange
	Volume24h *marketoverviewv1.UsdVolumeRange
}

// List reads one overview page. The legacy string argument before
// includeSparklines is ignored; pass the returned NextPageToken as the optional
// final argument to continue with the same filters. With includeSparklines,
// each row's Sparklines holds the sparklines the server sent. Use ListWith to
// choose the sort or the sparkline intervals.
func (s *MarketOverviewService) List(ctx context.Context, symbols []string, limit int, _ string, includeSparklines bool, pageToken ...string) (models.MarketOverviewList, error) {
	// The limit is checked before the page token count, as List always has.
	if _, err := PaginationLimit(limit, "limit"); err != nil {
		return models.MarketOverviewList{}, err
	}
	if len(pageToken) > 1 {
		return models.MarketOverviewList{}, &errors.ValidationError{Msg: "at most one page token is allowed"}
	}
	params := ListMarketOverviewParams{Symbols: symbols, Limit: limit, IncludeSparklines: includeSparklines}
	if len(pageToken) == 1 {
		params.PageToken = pageToken[0]
	}
	return s.ListWith(ctx, params)
}

// ListWith reads one overview page selected by params. Params are checked in
// this order, and the first refusal is returned as an *errors.ValidationError
// before anything is sent: Limit, OrderBy, Sort, each sparkline interval, then
// the symbols. Each page is cut from current values, so a market whose
// sort value changes between pages can appear twice or not at all; for a
// consistent list, read one page with the largest Limit.
func (s *MarketOverviewService) ListWith(ctx context.Context, params ListMarketOverviewParams) (models.MarketOverviewList, error) {
	parsedLimit, err := PaginationLimit(params.Limit, "limit")
	if err != nil {
		return models.MarketOverviewList{}, err
	}
	req := &marketoverviewv1.ListMarketOverviewRequest{Limit: parsedLimit, IncludeSparklines: params.IncludeSparklines, PageToken: params.PageToken}
	// Copies: the caller keeps its ranges, and the request is not changed under it.
	if params.LastPrice != nil {
		req.LastPrice = proto.Clone(params.LastPrice).(*marketoverviewv1.PriceTicksRange)
	}
	if params.Change24h != nil {
		req.Change_24H = proto.Clone(params.Change24h).(*marketoverviewv1.BpsRange)
	}
	if params.Volume24h != nil {
		req.Volume_24H = proto.Clone(params.Volume24h).(*marketoverviewv1.UsdVolumeRange)
	}
	if err := codecs.CheckPageLimit(req); err != nil {
		return models.MarketOverviewList{}, err
	}
	if req.OrderBy, err = marketOverviewOrderBy(params.OrderBy); err != nil {
		return models.MarketOverviewList{}, err
	}
	if req.Sort, err = marketOverviewSort(params.Sort); err != nil {
		return models.MarketOverviewList{}, err
	}
	for _, label := range params.SparklineIntervals {
		interval, err := marketOverviewSparklineInterval(label)
		if err != nil {
			return models.MarketOverviewList{}, err
		}
		req.SparklineIntervals = append(req.SparklineIntervals, interval)
	}
	symbols := params.Symbols
	// Rows are labelled and scaled from the catalogs; only a symbol filter needs them.
	if err := awaitCatalogs(ctx, s.catalogs, namesSymbol(nil, symbols...)); err != nil {
		return models.MarketOverviewList{}, err
	}
	for _, symbol := range symbols {
		trimmed := strings.TrimSpace(symbol)
		if trimmed == "" {
			continue
		}
		id, err := ResolveSymbolID(s.catalogs, &trimmed, nil, "market_overview.list")
		if err != nil {
			return models.MarketOverviewList{}, err
		}
		req.SymbolId = append(req.SymbolId, id)
	}
	return UnaryPublicDecoded(ctx, s.transport, s.client().ListMarketOverview, req, func(msg *marketoverviewv1.ListMarketOverviewResponse) (models.MarketOverviewList, error) {
		return decode.MarketOverviewListFromProto(msg, s.catalogs)
	})
}

func marketOverviewOrderBy(label string) (marketoverviewv1.MarketOrderBy, error) {
	switch strings.ToLower(strings.TrimSpace(label)) {
	case "":
		return marketoverviewv1.MarketOrderBy_MARKET_ORDER_BY_UNSPECIFIED, nil
	case "change_24h_bps":
		return marketoverviewv1.MarketOrderBy_ORDER_BY_CHANGE_24H_BPS, nil
	case "volume_24h_usd":
		return marketoverviewv1.MarketOrderBy_ORDER_BY_VOLUME_24H_USD, nil
	case "last_price":
		return marketoverviewv1.MarketOrderBy_ORDER_BY_LAST_PRICE, nil
	case "date_added":
		return marketoverviewv1.MarketOrderBy_ORDER_BY_DATE_ADDED, nil
	default:
		return 0, &errors.ValidationError{Msg: "market_overview.list order_by must be change_24h_bps, volume_24h_usd, last_price or date_added, or empty for the server's default, not " + label}
	}
}

func marketOverviewSort(label string) (marketoverviewv1.SortDirection, error) {
	switch strings.ToLower(strings.TrimSpace(label)) {
	case "":
		return marketoverviewv1.SortDirection_SORT_DIRECTION_UNSPECIFIED, nil
	case "asc":
		return marketoverviewv1.SortDirection_SORT_ASC, nil
	case "desc":
		return marketoverviewv1.SortDirection_SORT_DESC, nil
	default:
		return 0, &errors.ValidationError{Msg: "market_overview.list sort must be asc or desc, or empty for the server's default, not " + label}
	}
}

func marketOverviewSparklineInterval(label string) (marketoverviewv1.SparklineInterval, error) {
	switch strings.TrimSpace(label) {
	case "SPARKLINE_1H":
		return marketoverviewv1.SparklineInterval_SPARKLINE_1H, nil
	case "SPARKLINE_24H":
		return marketoverviewv1.SparklineInterval_SPARKLINE_24H, nil
	case "SPARKLINE_1W":
		return marketoverviewv1.SparklineInterval_SPARKLINE_1W, nil
	case "SPARKLINE_1M":
		return marketoverviewv1.SparklineInterval_SPARKLINE_1M, nil
	default:
		return 0, &errors.ValidationError{Msg: "market_overview.list sparkline interval must be SPARKLINE_1H, SPARKLINE_24H, SPARKLINE_1W or SPARKLINE_1M, not " + label}
	}
}

const maxSpotVolumeHistorySymbolIDs = 2000

// GetSpotVolumeHistory returns trailing 24-hour USD volume samples.
// Omit both filters to select every configured pair. At most 2,000 distinct
// positive pair IDs are accepted. Do not sum the overlapping samples.
func (s *MarketOverviewService) GetSpotVolumeHistory(ctx context.Context, symbols []string, symbolIDs []uint32) (models.SpotVolumeHistory, error) {
	if len(symbols) > 0 && len(symbolIDs) > 0 {
		return models.SpotVolumeHistory{}, &errors.ValidationError{
			Msg: "market_overview.get_spot_volume_history accepts only one of symbols or symbol_ids",
		}
	}
	// Pairs are labelled from the catalogs; only a symbol filter needs them.
	if err := awaitCatalogs(ctx, s.catalogs, namesSymbol(nil, symbols...)); err != nil {
		return models.SpotVolumeHistory{}, err
	}
	resolved := make([]uint32, 0, len(symbolIDs)+len(symbols))
	seen := make(map[uint32]struct{}, len(symbolIDs)+len(symbols))
	if len(symbolIDs) > 0 {
		for _, id := range symbolIDs {
			if id == 0 {
				return models.SpotVolumeHistory{}, &errors.ValidationError{
					Msg: "market_overview.get_spot_volume_history symbol_ids must be positive",
				}
			}
			if _, ok := seen[id]; ok {
				continue
			}
			seen[id] = struct{}{}
			resolved = append(resolved, id)
		}
	} else {
		for _, symbol := range symbols {
			trimmed := strings.TrimSpace(symbol)
			if trimmed == "" {
				continue
			}
			id, err := ResolveSymbolID(s.catalogs, &trimmed, nil, "market_overview.get_spot_volume_history symbols")
			if err != nil {
				return models.SpotVolumeHistory{}, err
			}
			if _, ok := seen[id]; ok {
				continue
			}
			seen[id] = struct{}{}
			resolved = append(resolved, id)
		}
	}
	if len(resolved) > maxSpotVolumeHistorySymbolIDs {
		return models.SpotVolumeHistory{}, &errors.ValidationError{
			Msg: "market_overview.get_spot_volume_history accepts at most 2000 symbol_ids",
		}
	}
	req := &marketoverviewv1.GetSpotVolumeHistoryRequest{SymbolId: resolved}
	return UnaryPublic(ctx, s.transport, s.client().GetSpotVolumeHistory, req, func(msg *marketoverviewv1.GetSpotVolumeHistoryResponse) models.SpotVolumeHistory {
		return decode.SpotVolumeHistoryFromProto(msg, s.catalogs)
	})
}

// GetCurrencyConversionConfig returns supported fiat and stablecoin display metadata.
// Entries are ordered by code. Names, symbols, and fraction digits are
// presentation defaults; fraction digits do not specify rate precision.
// Configuration remains available before rates are observed.
func (s *MarketOverviewService) GetCurrencyConversionConfig(ctx context.Context) (models.CurrencyConversionConfig, error) {
	return UnaryPublic(ctx, s.transport, s.client().GetCurrencyConversionConfig, &marketoverviewv1.GetCurrencyConversionConfigRequest{}, decode.CurrencyConversionConfigFromProto)
}

// GetCurrencyConversionRates returns fiat units per USD and USD per stablecoin unit.
// Fiat UnitsPerUsdE8 is currency units per 1 USD at 1e8 scale (USD identity is
// 100_000_000). Stablecoin UsdPerUnitE8 is observed USD per unit at the same
// scale. A missing fiat snapshot or omitted stablecoin is unobserved, not zero.
// The request fails with unavailable (HTTP 503) before any observation exists.
func (s *MarketOverviewService) GetCurrencyConversionRates(ctx context.Context) (models.CurrencyConversionRates, error) {
	return UnaryPublic(ctx, s.transport, s.client().GetCurrencyConversionRates, &marketoverviewv1.GetCurrencyConversionRatesRequest{}, decode.CurrencyConversionRatesFromProto)
}

// CreateSubscriptionOptions configures a managed market overview subscription.
type MarketOverviewCreateSubscriptionOptions struct {
	// Symbols is copied when the subscription is created: changing the
	// slice afterwards changes neither its filter nor a snapshot refresh.
	Symbols           []string
	Limit             int
	IncludeSparklines bool
	// OnEvent receives every view. While it is set and Updates() has not been
	// called, the Updates() queue keeps the newest views, dropping the oldest
	// when full, so a subscription read through OnEvent alone runs on; once
	// Updates() is called, a full queue fails the subscription with a
	// QueueOverflowError, as without OnEvent.
	OnEvent func([]models.MarketOverviewEntry)
	OnError func(error)
}

// CreateSubscription starts snapshot-then-stream market overview merging.
// With Symbols set, only those markets are emitted, from the snapshot and from
// live and buffered publications alike.
func (s *MarketOverviewService) CreateSubscription(ctx context.Context, opts MarketOverviewCreateSubscriptionOptions) (*mosub.Subscription, error) {
	if err := requireRealtime(s.realtime); err != nil {
		return nil, err
	}
	// The subscription's own copy: a refresh resends the request it was created with.
	symbols := slices.Clone(opts.Symbols)
	// Rows are labelled and scaled from the catalogs; only a symbol filter needs them.
	if err := awaitCatalogs(ctx, s.catalogs, namesSymbol(nil, symbols...)); err != nil {
		return nil, err
	}
	selected := map[uint32]struct{}{}
	for _, symbol := range symbols {
		trimmed := strings.TrimSpace(symbol)
		if trimmed == "" {
			continue
		}
		id, err := ResolveSymbolID(s.catalogs, &trimmed, nil, "market_overview.create_subscription")
		if err != nil {
			return nil, err
		}
		selected[id] = struct{}{}
	}
	matches := func(row models.MarketOverviewEntry) bool {
		if len(selected) == 0 {
			return true
		}
		_, ok := selected[row.SymbolID]
		return ok
	}
	limit := opts.Limit
	if limit == 0 {
		limit = 50
	}
	channel := "public:spot:market_overview:updates:proto"
	merged := newOverviewMerge(matches)
	decodeBatch := decode.MarketOverviewBatchDecoder(s.catalogs)

	emit := func(sub *mosub.Subscription) {
		rows := merged.rows()
		if opts.OnEvent != nil {
			opts.OnEvent(rows)
		}
		if sub != nil {
			sub.Enqueue(rows)
		}
	}

	var subscription *mosub.Subscription
	callbacks := overviewStreamCallbacks(merged, func() { emit(subscription) })
	stream := realtime.NewSnapshotThenStream(realtime.SnapshotThenStreamConfig[models.MarketOverviewList, models.MarketOverviewList]{
		Client:  s.realtime,
		Channel: channel,
		Decode:  decodeBatch,
		FetchSnapshot: func(fetchCtx context.Context) (models.MarketOverviewList, error) {
			return s.List(fetchCtx, symbols, limit, "", opts.IncludeSparklines)
		},
		ReadPublication: func(batch models.MarketOverviewList) []models.MarketOverviewList {
			markets := make([]models.MarketOverviewEntry, 0, len(batch.Markets))
			for _, row := range batch.Markets {
				if matches(row) {
					markets = append(markets, row)
				}
			}
			if len(markets) == 0 {
				return nil
			}
			return []models.MarketOverviewList{{Markets: markets}}
		},
		ApplySnapshot:            callbacks.applySnapshot,
		ApplyDrainedPublications: callbacks.applyDrained,
		ApplyLivePublications:    callbacks.applyLive,
		OnError:                  opts.OnError,
		MaxBuffered:              2000,
	})

	subscription = mosub.NewSubscription(stream)
	subscription.SetOnEventSet(opts.OnEvent != nil)
	subscription.SetOnError(opts.OnError)
	if err := stream.Start(ctx); err != nil {
		subscription.Close()
		return nil, err
	}
	return subscription, nil
}

// overviewMerge is the market set a managed market overview subscription
// emits: a snapshot, then the publications buffered while it loaded or
// arriving while it is applied, then live updates.
type overviewMerge struct {
	matches    func(models.MarketOverviewEntry) bool
	bySymbolID map[uint32]models.MarketOverviewEntry
}

func newOverviewMerge(matches func(models.MarketOverviewEntry) bool) *overviewMerge {
	return &overviewMerge{matches: matches, bySymbolID: map[uint32]models.MarketOverviewEntry{}}
}

// applySnapshot replaces the set with snapshot and merges the publications
// buffered while it loaded.
func (m *overviewMerge) applySnapshot(snapshot models.MarketOverviewList, buffered []models.MarketOverviewList) {
	clear(m.bySymbolID)
	m.apply(snapshot.Markets)
	for _, batch := range buffered {
		m.apply(batch.Markets)
	}
}

// applyDrained merges the publications that arrived while the snapshot was
// being applied, drained before the stream is ready: they may predate the
// snapshot, as buffered ones may.
func (m *overviewMerge) applyDrained(batches []models.MarketOverviewList) {
	for _, batch := range batches {
		m.apply(batch.Markets)
	}
}

// applyLive merges live publications as they come.
func (m *overviewMerge) applyLive(batches []models.MarketOverviewList) {
	for _, batch := range batches {
		m.apply(batch.Markets)
	}
}

// overviewCallbacks are the snapshot-then-stream callbacks of a managed
// market overview subscription.
type overviewCallbacks struct {
	applySnapshot func(models.MarketOverviewList, []models.MarketOverviewList)
	applyDrained  func([]models.MarketOverviewList)
	applyLive     func([]models.MarketOverviewList)
}

// overviewStreamCallbacks merges into merged and emits the set after each
// change. The coordinator picks the callback under its lock. Buffered,
// drained and live publications are all merged by version (see
// overviewRowIsStale).
func overviewStreamCallbacks(merged *overviewMerge, emit func()) overviewCallbacks {
	return overviewCallbacks{
		applySnapshot: func(snapshot models.MarketOverviewList, buffered []models.MarketOverviewList) {
			merged.applySnapshot(snapshot, buffered)
			emit()
		},
		applyDrained: func(batches []models.MarketOverviewList) {
			merged.applyDrained(batches)
			emit()
		},
		applyLive: func(batches []models.MarketOverviewList) {
			merged.applyLive(batches)
			emit()
		},
	}
}

// apply merges rows. A row that predates the row it would replace does not
// replace it (see overviewRowIsStale).
func (m *overviewMerge) apply(rows []models.MarketOverviewEntry) {
	for _, row := range rows {
		if !m.matches(row) {
			continue
		}
		previous, ok := m.bySymbolID[row.SymbolID]
		if ok && overviewRowIsStale(row, previous) {
			continue
		}
		// Live publications carry no sparklines: keep the snapshot's.
		if ok && len(row.Sparklines) == 0 {
			row.Sparklines = previous.Sparklines
		}
		m.bySymbolID[row.SymbolID] = row
	}
}

func (m *overviewMerge) rows() []models.MarketOverviewEntry {
	rows := make([]models.MarketOverviewEntry, 0, len(m.bySymbolID))
	for _, row := range m.bySymbolID {
		rows = append(rows, row)
	}
	return rows
}

// overviewRowIsStale reports whether a buffered, drained or live row predates
// the held row it would replace. Every change to a row gives it a strictly
// greater version, so it replaces the held row only with a greater version:
// an equal one is the same row sent again, an older one arrived out of order.
// A held row without a version (0) takes the incoming row.
func overviewRowIsStale(row, held models.MarketOverviewEntry) bool {
	return held.Version != 0 && row.Version <= held.Version
}

func (s *MarketOverviewService) Subscribe(ctx context.Context) (*realtime.Subscription[realtime.Event[models.MarketOverviewList]], error) {
	// Rows are labelled and scaled from the catalogs.
	if err := awaitCatalogs(ctx, s.catalogs, false); err != nil {
		return nil, err
	}
	return SubscribePublicProto(ctx, s.realtime, "public:spot:market_overview:updates:proto", decode.MarketOverviewBatchDecoder(s.catalogs))
}
