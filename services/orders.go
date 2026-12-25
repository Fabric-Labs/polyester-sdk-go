package services

import (
	"context"
	"errors"
	"fmt"
	"iter"
	"math"
	"strings"
	"time"

	"connectrpc.com/connect"
	"github.com/Fabric-Labs/polyester-sdk-go/catalogs"
	"github.com/Fabric-Labs/polyester-sdk-go/codecs"
	"github.com/Fabric-Labs/polyester-sdk-go/codecs/decode"
	sdkerrors "github.com/Fabric-Labs/polyester-sdk-go/errors"
	orderv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/orders/v1"
	"github.com/Fabric-Labs/polyester-sdk-go/gen/orders/v1/ordersv1connect"
	"github.com/Fabric-Labs/polyester-sdk-go/internal/localrefusal"
	"github.com/Fabric-Labs/polyester-sdk-go/internal/refusalfault"
	"github.com/Fabric-Labs/polyester-sdk-go/internal/retrywait"
	"github.com/Fabric-Labs/polyester-sdk-go/models"
	"github.com/Fabric-Labs/polyester-sdk-go/realtime"
	"github.com/Fabric-Labs/polyester-sdk-go/transport"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"
)

// OrdersService wraps order read/write RPCs.
type OrdersService struct {
	transport            *transport.Factory
	catalogs             *catalogs.Manager
	scoped               ScopedSubAccount
	defaultAccountID     *string
	realtime             RealtimeClient
	catalogHydrationDone <-chan struct{}
	catalogLastError     func() error
}

// NewOrdersService constructs OrdersService.
func NewOrdersService(
	factory *transport.Factory,
	cats *catalogs.Manager,
	defaultSubAccountID *string,
	realtime RealtimeClient,
	defaultAccountID *string,
	catalogHydrationDone <-chan struct{},
	catalogLastError func() error,
) *OrdersService {
	return &OrdersService{
		transport:            factory,
		catalogs:             cats,
		scoped:               ScopedSubAccount{DefaultSubAccountID: defaultSubAccountID},
		realtime:             realtime,
		defaultAccountID:     defaultAccountID,
		catalogHydrationDone: catalogHydrationDone,
		catalogLastError:     catalogLastError,
	}
}

func (s *OrdersService) ensureCatalogs(ctx context.Context) error {
	if s.catalogHydrationDone == nil {
		return awaitCatalogs(ctx, s.catalogs, true)
	}
	select {
	case <-s.catalogHydrationDone:
		if s.catalogLastError != nil {
			return hydrationFailure(s.catalogLastError())
		}
		return nil
	case <-ctx.Done():
		return contextEnded(ctx)
	}
}

// resolveSelectors resolves a market given by name, by symbol_id or by both
// through ResolveSymbolID, which refuses a name and an id of different
// markets. A name waits for the catalogs it is resolved or checked against.
func (s *OrdersService) resolveSelectors(ctx context.Context, symbol *string, symbolID *uint32, label string) (uint32, error) {
	if namesSymbol(symbol) {
		if err := s.ensureCatalogs(ctx); err != nil {
			return 0, err
		}
	}
	return resolveTradedSymbolID(s.catalogs, symbol, symbolID, label)
}

func (s *OrdersService) readClient() ordersv1connect.OrdersReadServiceClient {
	return ordersv1connect.NewOrdersReadServiceClient(s.transport.HTTP, s.transport.Config.APIURL, s.transport.ConnectOptions(true)...)
}

func (s *OrdersService) writeClient() ordersv1connect.OrdersServiceClient {
	return ordersv1connect.NewOrdersServiceClient(s.transport.HTTP, s.transport.Config.APIURL, s.transport.ConnectOptions(true)...)
}

func boolPtr(v bool) *bool { return &v }

func uint32Ptr(v uint32) *uint32 { return &v }

// ListOpen returns open orders.
// When triggerID is set, only child orders created by that trigger are returned.
// An optional ListOpenOrdersOptions lists one logical order's open generation.
func (s *OrdersService) ListOpen(ctx context.Context, account AccountScope, subAccountID *string, pageToken *string, limit *int, includeAttachedRisk, includeAttachedRiskState bool, triggerID *string, opts ...models.ListOpenOrdersOptions) (models.OrdersList, error) {
	if len(opts) > 1 {
		return models.OrdersList{}, &sdkerrors.ValidationError{Msg: "orders.ListOpen accepts at most one ListOpenOrdersOptions value"}
	}
	req := &orderv1.GetOpenOrdersRequest{
		IncludeAttachedRisk: boolPtr(includeAttachedRisk), IncludeAttachedRiskState: boolPtr(includeAttachedRiskState),
	}
	if len(opts) == 1 {
		lineage, err := lineageFilter(req, opts[0].LineageID)
		if err != nil {
			return models.OrdersList{}, err
		}
		req.LineageId = lineage
		if req.Side, err = codecs.OrderSideFilter(opts[0].Side); err != nil {
			return models.OrdersList{}, err
		}
		if req.SymbolId, err = s.readSymbolIDs(ctx, opts[0].Symbols, opts[0].SymbolIDs, "orders.ListOpen"); err != nil {
			return models.OrdersList{}, err
		}
	}
	if err := s.scoped.ApplyOptionalSubaccountIDPtr(&req.SubaccountId, account, subAccountID); err != nil {
		return models.OrdersList{}, err
	}
	if pageToken != nil {
		req.PageToken = *pageToken
	}
	parsedLimit, err := ExplicitPaginationLimit(limit, "limit")
	if err != nil {
		return models.OrdersList{}, err
	}
	if parsedLimit != nil {
		req.Limit = parsedLimit
	}
	if err := codecs.CheckPageLimit(req); err != nil {
		return models.OrdersList{}, err
	}
	if triggerID != nil {
		id, err := codecs.ParseFieldID(req, "trigger_id", *triggerID, "trigger_id")
		if err != nil {
			return models.OrdersList{}, err
		}
		req.TriggerId = &id
	}
	scales, err := readQuantityScales(ctx, s.catalogs)
	if err != nil {
		return models.OrdersList{}, err
	}
	return UnaryAuthDecoded(ctx, s.transport, s.readClient().GetOpenOrders, req, scaledRead(decode.OrdersListFromOpen, scaleOrdersList, scales))
}

// readSymbolIDs resolves an order read's markets, given by name or by ID
// (not both), dropping repeats: at most 100 positive IDs; none for all.
func (s *OrdersService) readSymbolIDs(ctx context.Context, symbols []string, symbolIDs []uint32, label string) ([]uint32, error) {
	if len(symbols) > 0 && len(symbolIDs) > 0 {
		return nil, &sdkerrors.ValidationError{Msg: label + " accepts Symbols or SymbolIDs, not both"}
	}
	markets := func(yield func(uint32, error) bool) {
		for _, id := range symbolIDs {
			if !yield(id, nil) {
				return
			}
		}
	}
	if len(symbols) > 0 {
		if err := s.ensureCatalogs(ctx); err != nil {
			return nil, err
		}
		markets = func(yield func(uint32, error) bool) {
			for _, name := range symbols {
				if !yield(resolveTradedSymbolID(s.catalogs, &name, nil, label+" symbols")) {
					return
				}
			}
		}
	}
	return distinctMarkets(markets, label)
}

// distinctMarkets reads markets once, dropping repeats, and stops at the
// first error, a market of 0, or the 101st distinct market.
func distinctMarkets(markets iter.Seq2[uint32, error], label string) ([]uint32, error) {
	var out []uint32
	seen := make(map[uint32]struct{})
	for id, err := range markets {
		if err != nil {
			return nil, err
		}
		if id == 0 {
			return nil, &sdkerrors.ValidationError{Msg: label + " symbol_ids must be positive"}
		}
		if _, repeat := seen[id]; repeat {
			continue
		}
		if len(out) == maxCancelAllSymbolIDs {
			return nil, &sdkerrors.ValidationError{Msg: label + " accepts at most 100 markets"}
		}
		seen[id] = struct{}{}
		out = append(out, id)
	}
	return out, nil
}

// lineageFilter is the lineage_id of an optional lineage filter: nil when
// absent; an ID that is not an order ID, or zero, is refused.
func lineageFilter(req proto.Message, lineageID *string) (*uint64, error) {
	if lineageID == nil {
		return nil, nil
	}
	id, err := codecs.ParseFieldID(req, "lineage_id", *lineageID, "lineage_id")
	if err != nil {
		return nil, err
	}
	if id == 0 {
		return nil, &sdkerrors.ValidationError{Msg: "lineage_id must be a non-zero order ID"}
	}
	return &id, nil
}

// validateTimeRange applies the contract's ordered time range
// (orders_history_bin.ordered_time_range, user_trades_bin.ordered_time_range):
// when both bounds are set, the start must not be after the end, except an
// explicit end of 0, which the server answers with an empty page.
func validateTimeRange(method string, startTsNs, endTsNs *uint64) error {
	if startTsNs != nil && endTsNs != nil && *endTsNs != 0 && *startTsNs > *endTsNs {
		return &sdkerrors.ValidationError{Msg: fmt.Sprintf("%s start_ts_ns (%d) must be <= end_ts_ns (%d) when both are set", method, *startTsNs, *endTsNs)}
	}
	// A set range spans at most 31 days. A start of 0 is omitted and an end of 0
	// is the empty page; the server resolves a range with one end against
	// its own clock, so only two set bounds are checked here. A bound past
	// MaxInt64 the server refuses first, with its own code.
	if startTsNs != nil && endTsNs != nil && *startTsNs != 0 && *endTsNs != 0 &&
		*startTsNs <= math.MaxInt64 && *endTsNs <= math.MaxInt64 &&
		*endTsNs-*startTsNs > uint64(codecs.HistoryListMaxRange.Nanoseconds()) {
		return localrefusal.Field(orderv1.ErrorCode_ERROR_CODE_TIME_RANGE_TOO_LONG,
			method+" start_ts_ns is more than 31 days before end_ts_ns; ask for at most 31 days per call",
			"start_ts_ns", "TIME_RANGE_TOO_LONG")
	}
	return nil
}

// ListHistory returns order history, the order that ended last first, however
// long it was open: by TerminalTsNs, the time StartTsNs and EndTsNs filter too,
// not by CreatedTsNs. To stop paging at a date, compare TerminalTsNs. A page can
// hold fewer orders than limit, or none, and not be the last: only an empty
// NextPageToken ends the list. An order that ends while you page is not on the
// later pages; read the first page again to see it. An order that ended without
// a fill is kept for at least 90 days after it ended, and may be gone after.
// When triggerID is set, only child orders created by that trigger are returned.
// An optional ListOrderHistoryOptions bounds the time range.
func (s *OrdersService) ListHistory(ctx context.Context, account AccountScope, subAccountID, symbol *string, symbolID *uint32, pageToken *string, limit int, includeAttachedRisk, includeAttachedRiskState bool, triggerID *string, opts ...models.ListOrderHistoryOptions) (models.OrdersList, error) {
	var options models.ListOrderHistoryOptions
	if len(opts) > 1 {
		return models.OrdersList{}, &sdkerrors.ValidationError{Msg: "orders.ListHistory accepts at most one ListOrderHistoryOptions value"}
	}
	if len(opts) == 1 {
		options = opts[0]
	}
	if err := validateTimeRange("orders.ListHistory", options.StartTsNs, options.EndTsNs); err != nil {
		return models.OrdersList{}, err
	}
	parsedLimit, err := PaginationLimit(limit, "limit")
	if err != nil {
		return models.OrdersList{}, err
	}
	req := &orderv1.GetOrderHistoryRequest{
		Limit: optionalPageLimit(parsedLimit), IncludeAttachedRisk: boolPtr(includeAttachedRisk),
		IncludeAttachedRiskState: boolPtr(includeAttachedRiskState),
		StartTsNs:                options.StartTsNs,
		EndTsNs:                  options.EndTsNs,
	}
	if err := codecs.CheckPageLimit(req); err != nil {
		return models.OrdersList{}, err
	}
	if req.LineageId, err = lineageFilter(req, options.LineageID); err != nil {
		return models.OrdersList{}, err
	}
	if req.Side, err = codecs.OrderSideFilter(options.Side); err != nil {
		return models.OrdersList{}, err
	}
	if req.Status, err = codecs.OrderHistoryStatusFilter(options.Status); err != nil {
		return models.OrdersList{}, err
	}
	if (symbol != nil || symbolID != nil) && (len(options.Symbols) > 0 || len(options.SymbolIDs) > 0) {
		return models.OrdersList{}, &sdkerrors.ValidationError{Msg: "orders.ListHistory accepts symbol or symbol_id, or Symbols or SymbolIDs, not both"}
	}
	if req.SymbolId, err = s.readSymbolIDs(ctx, options.Symbols, options.SymbolIDs, "orders.ListHistory"); err != nil {
		return models.OrdersList{}, err
	}
	if err := s.scoped.ApplyOptionalSubaccountIDPtr(&req.SubaccountId, account, subAccountID); err != nil {
		return models.OrdersList{}, err
	}
	if symbol != nil || symbolID != nil {
		resolved, err := s.resolveSelectors(ctx, symbol, symbolID, "list_history")
		if err != nil {
			return models.OrdersList{}, err
		}
		req.SymbolId = append(req.SymbolId, resolved)
	}
	if pageToken != nil {
		req.PageToken = *pageToken
	}
	if triggerID != nil {
		id, err := codecs.ParseFieldID(req, "trigger_id", *triggerID, "trigger_id")
		if err != nil {
			return models.OrdersList{}, err
		}
		req.TriggerId = &id
	}
	scales, err := readQuantityScales(ctx, s.catalogs)
	if err != nil {
		return models.OrdersList{}, err
	}
	return UnaryAuthDecoded(ctx, s.transport, s.readClient().GetOrderHistory, req, scaledRead(decode.OrdersListFromHistory, scaleOrdersList, scales))
}

// Get returns one order and an optional page of lineage execution history.
// Execution history defaults to enabled on the server. Pass
// IncludeExecutionHistory=false for state-only polling and omit Limit/PageToken.
// An order that ended without a fill is found for at least 90 days after it
// ended, and may be not found after.
func (s *OrdersService) Get(ctx context.Context, account AccountScope, key models.OrderKey, subAccountID *string, includeAttachedRisk, includeAttachedRiskState bool, opts ...models.GetOrderOptions) (models.GetOrderResult, error) {
	var options models.GetOrderOptions
	if len(opts) > 1 {
		return models.GetOrderResult{}, &sdkerrors.ValidationError{Msg: "orders.Get accepts at most one GetOrderOptions value"}
	}
	if len(opts) == 1 {
		options = opts[0]
	}
	if options.IncludeExecutionHistory != nil && !*options.IncludeExecutionHistory &&
		(options.Limit != nil || (options.PageToken != nil && *options.PageToken != "")) {
		return models.GetOrderResult{}, &sdkerrors.ValidationError{Msg: "orders.Get limit and page_token require include_execution_history"}
	}
	req := &orderv1.GetOrderRequest{
		IncludeAttachedRisk: boolPtr(includeAttachedRisk), IncludeAttachedRiskState: boolPtr(includeAttachedRiskState),
	}
	if options.IncludeExecutionHistory != nil {
		req.IncludeExecutionHistory = options.IncludeExecutionHistory
	}
	if options.Limit != nil {
		req.Limit = options.Limit
	}
	if err := codecs.CheckPageLimit(req); err != nil {
		return models.GetOrderResult{}, err
	}
	if options.PageToken != nil {
		req.PageToken = *options.PageToken
	}
	if err := s.scoped.ApplyOptionalSubaccountIDPtr(&req.SubaccountId, account, subAccountID); err != nil {
		return models.GetOrderResult{}, err
	}
	if err := codecs.ApplyOrderKeyToGet(req, key); err != nil {
		return models.GetOrderResult{}, err
	}
	scales, err := readQuantityScales(ctx, s.catalogs)
	if err != nil {
		return models.GetOrderResult{}, err
	}
	decodeFn := scaledRead(decode.GetOrderFromProto, decode.ScaleGetOrderResult, scales)
	if id, ok := req.Key.(*orderv1.GetOrderRequest_OrderId); ok {
		decodeFn = echoed("GetOrder", "order_id", codecs.FormatFieldID(req, "order_id", id.OrderId), func(msg *orderv1.GetOrderResponse) (string, bool) {
			return codecs.PublicID(msg.GetOrder(), "order_id"), msg.GetOrder() != nil
		}, decodeFn)
	} else {
		decodeFn = echoed("GetOrder", "client_order_id", req.GetClientOrderId(), func(msg *orderv1.GetOrderResponse) (string, bool) {
			return msg.GetOrder().GetClientOrderId(), msg.GetOrder() != nil
		}, decodeFn)
	}
	return UnaryAuthDecoded(ctx, s.transport, s.readClient().GetOrder, req, decodeFn)
}

// Create places a new order.
//
// A market order on a symbol the exchange does not list is refused with
// ERROR_CODE_UNKNOWN_SYMBOL before any quote code such as
// ERROR_CODE_MARKET_PRICE_UNAVAILABLE; a disabled or halted pair likewise
// answers ERROR_CODE_PAIR_DISABLED or ERROR_CODE_MARKET_HALTED first.
func (s *OrdersService) Create(ctx context.Context, req models.CreateOrderRequest, account AccountScope) (models.OrderMutationResult, error) {
	if err := s.ensureCatalogs(ctx); err != nil {
		return models.OrderMutationResult{}, err
	}
	sub, err := s.scoped.ResolveSubAccountID(req.SubAccountID, account)
	if err != nil {
		return models.OrderMutationResult{}, err
	}
	req.SubAccountID = sub
	if err := resolveOrderSymbolID(s.catalogs, &req, nil, "orders.create"); err != nil {
		return models.OrderMutationResult{}, err
	}
	scale, err := quantityScaleForOrderWrite(s.catalogs, req.Symbol, req.SymbolID)
	if err != nil {
		return models.OrderMutationResult{}, err
	}
	quoteScale, err := quoteQuantityScaleForOrderWrite(s.catalogs, req.Symbol, req.SymbolID, req.MaxQuoteDebitScaled.IsSet() || req.QuoteProceedsScaled.IsSet())
	if err != nil {
		return models.OrderMutationResult{}, err
	}
	protoReq, err := codecs.CreateOrderToProto(req, scale, quoteScale)
	if err != nil {
		return models.OrderMutationResult{}, err
	}
	return UnaryAuthDecoded(ctx, s.transport, s.writeClient().CreateOrder, protoReq, func(msg *orderv1.CreateOrderResponse) (models.OrderMutationResult, error) {
		result, err := decode.OrderMutationFromProto(msg)
		if err == nil && result.ResolvedBaseQty != nil {
			qty := result.ResolvedBaseQty.WithScale(scale).WithSymbolID(*req.SymbolID)
			result.ResolvedBaseQty = &qty
		}
		return result, err
	})
}

// Preview checks whether an order intent is currently admissible without
// creating it. The result may include resolved base quantity and a protected
// price bound when sizing/protection were evaluated. It is advisory: account,
// market, and policy inputs may change, and CreateOrder always re-evaluates.
// A post-only limit order is checked against a recent best opposite price, as
// create checks it: one that would cross previews not admissible with
// post_only_cross. A pegged order is checked at the price its peg sets, never
// at its cap; the check is skipped when no recent price is available or a
// pegged order's price cannot be set from it, and the book can move, so
// create may still refuse it with POST_ONLY_CROSS.
// Preview is not deployed on every API host; treat unimplemented/not-found as
// non-fatal and do not make Preview a prerequisite for order submission.
func (s *OrdersService) Preview(ctx context.Context, req models.CreateOrderRequest, account AccountScope) (models.PreviewOrderResult, error) {
	if err := s.ensureCatalogs(ctx); err != nil {
		return models.PreviewOrderResult{}, err
	}
	sub, err := s.scoped.resolveWriteSubAccountID(req.SubAccountID, account)
	if err != nil {
		return models.PreviewOrderResult{}, err
	}
	// The API authorizes the sub-account before it looks up the pair: a
	// sub-account of 0 is refused before a symbol or scale it can't resolve.
	req.SubAccountID = sub
	if err := resolveOrderSymbolID(s.catalogs, &req, nil, "orders.preview"); err != nil {
		return models.PreviewOrderResult{}, firstRefusal(zeroSubAccountRefusal(sub), err)
	}
	baseScale, err := quantityScaleForOrderWrite(s.catalogs, req.Symbol, req.SymbolID)
	if err != nil {
		return models.PreviewOrderResult{}, firstRefusal(zeroSubAccountRefusal(sub), err)
	}
	// Quote scale is still required to encode BUY max_quote_debit on the request.
	quoteScale, err := quoteQuantityScaleForOrderWrite(s.catalogs, req.Symbol, req.SymbolID, true)
	if err != nil {
		return models.PreviewOrderResult{}, firstRefusal(zeroSubAccountRefusal(sub), err)
	}
	protoReq, err := codecs.PreviewOrderToProto(req, baseScale, quoteScale)
	if err != nil {
		return models.PreviewOrderResult{}, err
	}
	symbol := ""
	if req.Symbol != nil {
		symbol = *req.Symbol
	}
	return UnaryAuthDecoded(ctx, s.transport, s.writeClient().PreviewOrder, protoReq, func(msg *orderv1.PreviewOrderResponse) (models.PreviewOrderResult, error) {
		return decode.PreviewOrderFromProto(msg, baseScale, symbol, req.SymbolID)
	})
}

// Cancel cancels an order. A cancel of an order that has already ended,
// including a repeat of the cancel that ended it, fails with
// ERROR_CODE_ORDER_ALREADY_TERMINAL (errors.IsOrderAlreadyTerminal): treat it
// as already done and read the order for how it ended. It can also fail with
// ERROR_CODE_ORDER_UNKNOWN (errors.IsOrderUnknown) for an order that has
// ended: by client order ID more than 90 seconds after it ended, and by order
// ID once the exchange can no longer confirm the order (after a market
// listing or a recovery, for example), as for an order ID never placed. So
// ERROR_CODE_ORDER_UNKNOWN does not prove the order never existed: for an
// order you placed and know has ended (you saw its final update, or this
// repeats a cancel that timed out), treat it as done; otherwise read the
// order with Orders.Get, which is definitive (an ended status means nothing
// is left to cancel), or retry by client order ID within its window. Never
// retry by order ID to tell the two apart. An open order is never reported
// unknown under its own order ID and market. Every cancel, a repeat
// included, counts against the cancel rate limit.
//
// With models.DryRunOptions{DryRun: true}, the cancel is checked, not made:
// the result's Status is "dry_run" and its DryRunResult says what the cancel
// would do now.
func (s *OrdersService) Cancel(ctx context.Context, account AccountScope, key models.OrderKey, symbol *string, symbolID *uint32, subAccountID *string, opts ...models.DryRunOptions) (models.OrderMutationResult, error) {
	dryRun, err := dryRunOption("orders.cancel", opts)
	if err != nil {
		return models.OrderMutationResult{}, err
	}
	if symbolID != nil && *symbolID == 0 {
		return models.OrderMutationResult{}, &sdkerrors.ValidationError{Msg: "symbol_id must be non-zero when explicitly supplied"}
	}
	req := &orderv1.CancelOrderRequest{}
	if err := codecs.ApplyOrderKeyToCancel(req, key); err != nil {
		return models.OrderMutationResult{}, err
	}
	if symbol != nil || symbolID != nil {
		id, err := s.resolveSelectors(ctx, symbol, symbolID, "cancel")
		if err != nil {
			return models.OrderMutationResult{}, err
		}
		req.SymbolId = id
	}
	if err := s.scoped.ApplyOptionalSubaccountIDPtr(&req.SubaccountId, account, subAccountID); err != nil {
		return models.OrderMutationResult{}, err
	}
	req.DryRun = dryRun
	result, err := UnaryAuthDecoded(ctx, s.transport, s.writeClient().CancelOrder, req, decode.OrderMutationFromCancel)
	if err == nil {
		err = dryRunAnswered("CancelOrder", dryRun, result.DryRunResult)
	}
	return result, err
}

// Modify modifies an open order's price and/or quantity. Use ModifyWith to
// also replace the order's attached risk. models.DryRunOptions{DryRun: true}
// checks the modification without making it, as ModifyParams.DryRun does.
func (s *OrdersService) Modify(ctx context.Context, account AccountScope, symbol string, key models.OrderKey, subAccountID, requestID *string, newPrice *models.PriceInput, newQty *models.QtyInput, behavior, newClientOrderID *string, opts ...models.DryRunOptions) (models.ModifyOrderResult, error) {
	dryRun, err := dryRunOption("orders.modify", opts)
	if err != nil {
		return models.ModifyOrderResult{}, err
	}
	return s.ModifyWith(ctx, account, ModifyParams{
		DryRun:           dryRun,
		Symbol:           symbol,
		Key:              key,
		SubAccountID:     subAccountID,
		RequestID:        requestID,
		NewPrice:         newPrice,
		NewQty:           newQty,
		Behavior:         behavior,
		NewClientOrderID: newClientOrderID,
	})
}

// ModifyParams is the expanded modify input. Set at least one of NewPrice,
// NewQty, NewAttachedRisk or ClearAttachedRisk. NewAttachedRisk replaces the
// order's attached take-profit, stop-loss, or trailing-stop policy; nil
// leaves it unchanged, and an empty one is refused. ClearAttachedRisk removes
// every attached leg, alone or with a price or quantity change; setting it
// with NewAttachedRisk is refused before sending. A trailing stop's positive
// LimitPrice is sent as given, since the modify does not name the order's
// side; a zero or negative one is refused before sending, as on
// models.TrailingStopInput.
type ModifyParams struct {
	Symbol            string
	Key               models.OrderKey
	SubAccountID      *string
	RequestID         *string
	NewPrice          *models.PriceInput
	NewQty            *models.QtyInput
	NewAttachedRisk   *models.AttachedRiskInput
	ClearAttachedRisk bool
	Behavior          *string
	NewClientOrderID  *string
	// DryRun checks the modification without making it: the result's
	// DryRunResult says what the same request would do now, and nothing is
	// changed, reserved or claimed, RequestID included. A refusal the
	// modification would get is reported in DryRunResult with the same code.
	// It is always sent as JSON, and a backend that does not know it refuses
	// it and applies nothing: see models.DryRunOptions.
	DryRun bool
}

// ModifyWith modifies an open order from the expanded parameter set.
//
// While a cancel of triggers (Triggers.CancelAll, or CancelAllWith with
// IncludeTriggers) is ending the order's attached legs, a modify that adds or
// changes an attached take-profit, stop-loss or trailing leg is refused with
// the retryable ORDER_MODIFY_IN_PROGRESS: retry it once the legs have ended.
func (s *OrdersService) ModifyWith(ctx context.Context, account AccountScope, params ModifyParams) (models.ModifyOrderResult, error) {
	if err := s.ensureCatalogs(ctx); err != nil {
		return models.ModifyOrderResult{}, err
	}
	sub, err := s.scoped.resolveWriteSubAccountID(params.SubAccountID, account)
	if err != nil {
		return models.ModifyOrderResult{}, err
	}
	// The API authorizes the sub-account before it looks up the pair: a
	// sub-account of 0 is refused before a symbol or scale it can't resolve.
	symbol := params.Symbol
	resolvedSymbolID, err := resolveTradedSymbolID(s.catalogs, &symbol, nil, "orders.modify")
	if err != nil {
		return models.ModifyOrderResult{}, firstRefusal(zeroSubAccountRefusal(sub), err)
	}
	scale, err := codecs.QuantityScaleForSymbol(s.catalogs, &symbol)
	if err != nil {
		return models.ModifyOrderResult{}, firstRefusal(zeroSubAccountRefusal(sub), err)
	}
	protoReq, err := codecs.ModifyOrderToProto(
		symbol, resolvedSymbolID, params.Key, sub, params.RequestID,
		params.NewPrice, params.NewQty, params.NewAttachedRisk, params.ClearAttachedRisk, params.Behavior, params.NewClientOrderID, scale,
	)
	if err != nil {
		return models.ModifyOrderResult{}, err
	}
	protoReq.DryRun = params.DryRun
	result, err := UnaryAuthDecoded(ctx, s.transport, s.writeClient().ModifyOrder, protoReq, decode.ModifyOrderFromProto)
	if err == nil {
		err = dryRunAnswered("ModifyOrder", params.DryRun, result.DryRunResult)
	}
	return result, err
}

// CancelAllParams is the expanded cancel-all filter set.
// Symbol, Symbols, and SymbolIDs are mutually exclusive once any selects a pair.
type CancelAllParams struct {
	SubAccountID *string
	// Symbol, Symbols or SymbolIDs (at most one of them) select the pairs;
	// none matches every pair. A supplied symbol must name a pair: a blank
	// Symbol, or a blank entry in Symbols, is refused rather than read as
	// every pair. Leave Symbol nil and Symbols empty to cancel on every pair.
	Symbol    *string
	Symbols   []string
	SymbolIDs []uint32
	Side      *string
	DryRun    bool
	// RequestID is the idempotency key, 1 to 64 characters of
	// [A-Za-z0-9._:/-], sent exactly as given: an empty, padded or otherwise
	// malformed one is refused, never trimmed or replaced. When nil a key is
	// generated, but it is not returned, so such a request cannot be retried
	// safely; supply your own whenever a retry may follow.
	RequestID *string
	// IncludeTriggers also stops the account's waiting triggers on the
	// matched symbols whose orders trade on Side: every stop-loss,
	// take-profit, trailing stop, TWAP, ladder and attached leg created
	// before the request was accepted ends canceled (cancel reason
	// "cancel_all") and releases its reserved funds, and none places an order
	// after the response. False leaves triggers as CancelAll describes. A
	// retry with the same RequestID must keep it unchanged: it is part of the
	// request's criteria.
	IncludeTriggers bool
}

// CancelAll cancels all matching orders. A nil symbol matches every pair; a
// blank one is refused, as for CancelAllWith.
// It cancels matching orders, those triggers placed included (a TWAP's working
// slice, a ladder's levels, a fired stop's order, a working OCO or attached
// exit), and canceling them can end their strategies. Matching order lists
// that have not placed their pending member end too. MatchedOrders counts
// orders. Without IncludeTriggers, an unfired stop-loss, take-profit or
// trailing stop stays armed, a running TWAP or POV can still place slices and
// a paused trigger stays paused. A ladder ends once none of its levels is
// open, and canceling a standalone OCO's working exit ends both legs. An
// attached leg whose working exit is canceled ends canceled, with the
// parent's other legs when OCO is set. Attached legs without a working exit
// keep protecting the filled position. To stop every matching trigger too, in
// the same request, use CancelAllWith with IncludeTriggers.
//
// What a cancel-all cancels is fixed when its request ID is first admitted:
// every matching order admitted before that, from any interface, and none
// admitted after it. An order whose create, modify or batch answer arrived
// before the cancel-all was sent is covered; one still in flight, or whose
// outcome is unknown, may be admitted after it and stay open. To stop
// trading, let the in-flight order calls answer first, or send a second
// cancel-all with a new request ID after the last of them has answered.
//
// Every request counts 10 units of the cancel rate limit, a dry run and a
// retry with the same request ID included; such a retry returns the original
// result. To cancel only triggers, use Triggers.CancelAll.
func (s *OrdersService) CancelAll(ctx context.Context, account AccountScope, subAccountID, symbol, side *string, dryRun bool, requestID *string) (models.CancelAllOrdersResult, error) {
	return s.CancelAllWith(ctx, account, CancelAllParams{
		SubAccountID: subAccountID,
		Symbol:       symbol,
		Side:         side,
		DryRun:       dryRun,
		RequestID:    requestID,
	})
}

// CancelAllWith cancels matching orders for one or more pairs.
//
// Refused before sending, and before waiting for the catalogs: a blank
// Symbol or Symbols entry (leave them unset to match every pair), more than
// one of Symbol, Symbols and SymbolIDs, a RequestID that is not 1 to 64
// characters of [A-Za-z0-9._:/-] exactly as given, a Side that is not buy or
// sell, and a SubAccountID that is no account ID. A RequestID refusal given
// with symbol names is returned once they are resolved, so that a symbol the
// catalogs don't list or more than 100 pairs is refused with its own code
// instead; it is returned at once if the catalogs fail to load.
func (s *OrdersService) CancelAllWith(ctx context.Context, account AccountScope, params CancelAllParams) (models.CancelAllOrdersResult, error) {
	if err := checkCancelAllOrders(params); err != nil {
		return models.CancelAllOrdersResult{}, err
	}
	// The API validates request_id (field 5) after symbol_ids and side
	// (fields 2 and 3): its refusal is found now, so that a failed or
	// pending catalog load never hides it, and returned after theirs.
	requestIDRefusal := exactRequestIDRefusal(params.RequestID)
	sub, err := s.scoped.resolveWriteSubAccountID(params.SubAccountID, account)
	if err != nil {
		return models.CancelAllOrdersResult{}, err
	}
	if namesSymbol(params.Symbol, params.Symbols...) {
		// The inputs that need no catalog are checked before the wait: a
		// failed or pending catalog load never hides their refusal. The
		// side is refused now; the request ID and a sub-account of 0, which
		// the API checks after the pairs, once they are resolved. The
		// request is encoded again then.
		if _, err := codecs.CancelAllOrdersToProto(nil, nil, params.Side, params.DryRun, nil); err != nil {
			return models.CancelAllOrdersResult{}, err
		}
		if err := s.ensureCatalogs(ctx); err != nil {
			return models.CancelAllOrdersResult{}, firstRefusal(requestIDRefusal, zeroSubAccountRefusal(sub), err)
		}
	}
	symbolIDs, err := ResolveCancelAllSymbolIDs(s.catalogs, params.Symbol, params.Symbols, params.SymbolIDs, "orders.cancel_all")
	if err != nil {
		return models.CancelAllOrdersResult{}, err
	}
	protoReq, err := codecs.CancelAllOrdersToProto(sub, symbolIDs, params.Side, params.DryRun, params.RequestID)
	// The codec reads the request ID trimmed: the exact one's refusal comes
	// after the pairs and the side, and before a sub-account of 0.
	if requestIDRefusal != nil && (err == nil || errors.Is(err, refusalfault.ErrZeroID)) {
		return models.CancelAllOrdersResult{}, requestIDRefusal
	}
	if err != nil {
		return models.CancelAllOrdersResult{}, err
	}
	protoReq.IncludeTriggers = params.IncludeTriggers
	return UnaryAuthDecoded(ctx, s.transport, s.writeClient().CancelAllOrders, protoReq, decode.CancelAllFromProto)
}

// checkCancelAllOrders refuses, before any catalog wait or request, a
// cancel-all whose pair selection would not be sent as given. A
// blank symbol would resolve to no pair and so match every pair, more than one
// selector is ambiguous.
func checkCancelAllOrders(params CancelAllParams) error {
	if params.Symbol != nil && strings.TrimSpace(*params.Symbol) == "" {
		return &sdkerrors.ValidationError{Msg: "orders.cancel_all symbol must not be blank; leave it nil to match every pair"}
	}
	for i, symbol := range params.Symbols {
		if strings.TrimSpace(symbol) == "" {
			return &sdkerrors.ValidationError{Msg: fmt.Sprintf("orders.cancel_all symbols[%d] must not be blank; leave symbols empty to match every pair", i)}
		}
	}
	selected := 0
	if params.Symbol != nil {
		selected++
	}
	if len(params.Symbols) > 0 {
		selected++
	}
	if len(params.SymbolIDs) > 0 {
		selected++
	}
	if selected > 1 {
		return &sdkerrors.ValidationError{Msg: "orders.cancel_all accepts only one of symbol, symbols, or symbol_ids"}
	}
	return nil
}

// firstRefusal is the first of refusals that is not nil.
func firstRefusal(refusals ...error) error {
	for _, err := range refusals {
		if err != nil {
			return err
		}
	}
	return nil
}

// exactRequestIDRefusal is the refusal of a cancel-all's supplied request
// ID, which is sent exactly as given (codecs.ExactRequestID), or nil.
func exactRequestIDRefusal(requestID *string) error {
	if requestID == nil {
		return nil
	}
	if _, err := codecs.ExactRequestID(*requestID); err != nil {
		return localrefusal.RequestID(err, *requestID)
	}
	return nil
}

// CancelAllAfter arms cancel-all-after (the dead-man switch). When it fires
// it cancels matching orders in scope as CancelAll does, those triggers placed
// included. Without IncludeTriggers, a client that stopped still has its
// unfired stops armed and its TWAPs and POVs running, and an attached leg
// whose working exit it cancels ends canceled (with its OCO siblings). To stop
// every matching trigger too, use CancelAllAfterWith with IncludeTriggers.
// timeoutSec is 10 to 120, or 0 to disarm the switch; any other value is a
// ValidationError before sending, and before any catalog wait, as is a side
// that is not buy or sell.
// A nil symbol arms the switch for every market; a blank one is a
// ValidationError before sending, never read as every market.
// Each API key has its own switch on an account: this call arms, refreshes or
// disarms the calling key's alone, and a switch another key armed can still
// fire. One that fires cancels the account's orders in its scope, whichever key
// placed them.
func (s *OrdersService) CancelAllAfter(ctx context.Context, account AccountScope, timeoutSec int, subAccountID, symbol, side, requestID *string) (models.CancelAllAfterResult, error) {
	return s.CancelAllAfterWith(ctx, account, CancelAllAfterParams{TimeoutSec: timeoutSec, SubAccountID: subAccountID, Symbol: symbol, Side: side, RequestID: requestID})
}

// CancelAllAfterParams arms or disarms the dead-man switch, as for
// CancelAllAfter.
type CancelAllAfterParams struct {
	TimeoutSec   int
	SubAccountID *string
	// Symbol limits the switch to one market; nil covers every market. A
	// blank Symbol is refused, never read as every market.
	Symbol    *string
	Side      *string
	RequestID *string
	// IncludeTriggers makes the switch also stop the account's waiting
	// triggers in scope when it fires, as CancelAllParams.IncludeTriggers
	// does: those created before its expiry time, even when the expiry is
	// processed later. Set it on every arm or refresh; a disarm ignores it.
	IncludeTriggers bool
}

// CancelAllAfterWith arms or disarms the dead-man switch with params; see
// CancelAllAfter.
func (s *OrdersService) CancelAllAfterWith(ctx context.Context, account AccountScope, params CancelAllAfterParams) (models.CancelAllAfterResult, error) {
	timeoutSec, subAccountID, symbol, side, requestID := params.TimeoutSec, params.SubAccountID, params.Symbol, params.Side, params.RequestID
	sub, err := s.scoped.resolveWriteSubAccountID(subAccountID, account)
	if err != nil {
		return models.CancelAllAfterResult{}, err
	}
	if namesSymbol(symbol) {
		// The inputs that need no catalog (timeout, side, sub-account,
		// request ID) are checked before the wait: a failed or pending
		// catalog load never hides their refusal. The request is encoded
		// again once the market is resolved.
		if _, err := codecs.CancelAllAfterToProto(nil, timeoutSec, nil, side, requestID); err != nil {
			return models.CancelAllAfterResult{}, err
		}
		// A sub-account of 0, which the API checks after the request's
		// schema, is refused once the market is resolved.
		if err := s.ensureCatalogs(ctx); err != nil {
			return models.CancelAllAfterResult{}, firstRefusal(zeroSubAccountRefusal(sub), err)
		}
	}
	resolvedSymbolID, err := ResolveOptionalSymbolID(s.catalogs, symbol, nil, "orders.cancel_all_after")
	if err != nil {
		return models.CancelAllAfterResult{}, err
	}
	var symbolID *uint32
	if resolvedSymbolID != 0 {
		symbolID = uint32Ptr(resolvedSymbolID)
	}
	protoReq, err := codecs.CancelAllAfterToProto(sub, timeoutSec, symbolID, side, requestID)
	if err != nil {
		return models.CancelAllAfterResult{}, err
	}
	protoReq.IncludeTriggers = params.IncludeTriggers
	return UnaryAuthDecoded(ctx, s.transport, s.writeClient().CancelAllAfter, protoReq, decode.CancelAllAfterFromProto)
}

// BatchCreate places up to codecs.MaxBatchCreateItems orders in one request,
// each admitted or rejected on its own.
//
// A batch is never all-or-nothing: an item the server rejects does not stop
// the others, so a batch with one bad item still places the valid ones as
// live orders, and the call returns no error for it. Read each item's outcome
// from Results, in the order of items: Status is "accepted" (with OrderID) or
// "rejected" (with Code and any Violations), and AcceptedCount and
// RejectedCount total them. There is no option to make a batch
// all-or-nothing.
//
// An item's own mistake that the API answers on the item, such as a missing
// side, a quantity of 0, a GTD expiry out of range, an attached risk or a
// client order ID the API refuses, or a client order ID an earlier item
// uses, is sent: Results carries the API's rejection of that item, with its
// Code and, when the API names a field, its violation at order.<field>; a
// refusal such as a duplicate client order ID names none, so check
// Violations is non-empty before reading it. Only what can't reach the API as
// an item (an item sub-account, an unknown label, two sizes, a malformed
// decimal or one finer than its scale, a field the item's execution has no
// slot for, an unknown symbol) refuses the whole batch before sending, with
// an error naming the item. See codecs.BatchCreateOrdersToProto.
//
// requestID is the batch's idempotency key; the SDK generates a
// batch-create-* one when it is nil.
//
// A reply without exactly one result per item is a
// *errors.ResponseContractError: orders may have been placed, so reconcile
// them rather than placing them again.
//
// A whole-request refusal with ERROR_CODE_PAIR_BACKLOGGED,
// ERROR_CODE_CELL_BACKLOGGED or ERROR_CODE_SHARD_BACKLOGGED is an unknown
// outcome (errors.MutationOutcomeUnknown), not a retryable refusal as on a
// single-order call. Other items may be in effect: resend the same request ID
// and items within 90 seconds of the first attempt, otherwise read the orders
// back. Pass your own requestID to be able to resend it.
func (s *OrdersService) BatchCreate(ctx context.Context, account AccountScope, items []models.CreateOrderRequest, subAccountID *string, symbol *string, requestID *string) (models.BatchCreateOrdersResult, error) {
	if err := s.ensureCatalogs(ctx); err != nil {
		return models.BatchCreateOrdersResult{}, err
	}
	sub, err := s.scoped.resolveWriteSubAccountID(subAccountID, account)
	if err != nil {
		return models.BatchCreateOrdersResult{}, err
	}
	// The API authorizes the sub-account before it looks up the pair: a
	// sub-account of 0 is refused before a symbol or scale it can't resolve.
	//
	// Resolve every scale from the ID that is actually sent for that item.
	resolvedItems := append([]models.CreateOrderRequest(nil), items...)
	itemScales := make([]codecs.OrderScales, len(items))
	for i := range resolvedItems {
		item := &resolvedItems[i]
		// An item's refusal names the item.
		at := fmt.Sprintf("items[%d]", i)
		if namesNoMarket(*item) {
			// symbol_id 0 is the API's to answer on the item. With no market
			// there is no scale: only a quantity given scaled can be sent.
			itemScales[i] = codecs.OrderScales{Base: -1, Quote: -1}
			continue
		}
		if err := resolveOrderSymbolID(s.catalogs, item, symbol, "orders.batch_create"); err != nil {
			return models.BatchCreateOrdersResult{}, firstRefusal(zeroSubAccountRefusal(sub), atItem(at, err))
		}
		base, err := quantityScaleForOrderWrite(s.catalogs, item.Symbol, item.SymbolID)
		if err != nil {
			return models.BatchCreateOrdersResult{}, firstRefusal(zeroSubAccountRefusal(sub), atItem(at, err))
		}
		quote, err := quoteQuantityScaleForOrderWrite(s.catalogs, item.Symbol, item.SymbolID, item.MaxQuoteDebitScaled.IsSet() || item.QuoteProceedsScaled.IsSet())
		if err != nil {
			return models.BatchCreateOrdersResult{}, firstRefusal(zeroSubAccountRefusal(sub), atItem(at, err))
		}
		itemScales[i] = codecs.OrderScales{Base: base, Quote: quote}
	}
	protoReq, err := codecs.BatchCreateOrdersToProto(resolvedItems, sub, requestID, 0, 0, itemScales...)
	if err != nil {
		return models.BatchCreateOrdersResult{}, err
	}
	result, err := UnaryAuthDecoded(ctx, s.transport, s.writeClient().BatchCreateOrders, protoReq, func(msg *orderv1.BatchCreateOrdersResponse) (models.BatchCreateOrdersResult, error) {
		if err := batchResultCount("BatchCreateOrders", len(resolvedItems), len(msg.GetResults())); err != nil {
			return models.BatchCreateOrdersResult{}, err
		}
		result, err := decode.BatchCreateFromProto(msg)
		if err != nil {
			return result, err
		}
		// Results come in request order: scale each resolved quantity as
		// Create does, with its own item's pair.
		for i := range result.Results {
			if qty := result.Results[i].ResolvedBaseQty; qty != nil && itemScales[i].Base >= 0 {
				scaled := qty.WithScale(itemScales[i].Base).WithSymbolID(*resolvedItems[i].SymbolID)
				result.Results[i].ResolvedBaseQty = &scaled
			}
		}
		return result, nil
	})
	return result, batchBacklogCertainty(err)
}

// batchResultCount refuses a batch reply that does not carry one result per
// item sent: results are matched to items by position, so with another count
// none can be read as an item's outcome.
func batchResultCount(operation string, sent, received int) error {
	if received == sent {
		return nil
	}
	return &sdkerrors.ResponseContractError{Operation: operation, Msg: fmt.Sprintf("expected %d results, one per item sent, received %d", sent, received)}
}

// batchBacklogCertainty reads a backlog refusal of a whole batch create or
// cancel as an unknown outcome: it does not prove that no item applied. Its
// status, Retry-After, code and message are kept as mapped, and any other
// error is left as it maps.
func batchBacklogCertainty(err error) error {
	code := answerCode(err)
	switch code {
	case orderv1.ErrorCode_ERROR_CODE_PAIR_BACKLOGGED.String(),
		orderv1.ErrorCode_ERROR_CODE_CELL_BACKLOGGED.String(),
		orderv1.ErrorCode_ERROR_CODE_SHARD_BACKLOGGED.String():
	default:
		return err
	}
	return &sdkerrors.ServerError{
		Msg: err.Error(), Code: code, Status: sdkerrors.AnswerStatus(err), RetryAfter: sdkerrors.RetryAfter(err), OutcomeUnknown: true,
	}
}

// BatchCancel cancels multiple orders in one request. Results holds each
// item's outcome, in the order of items.
//
// A reply without exactly one result per item is a
// *errors.ResponseContractError: orders may have been canceled, so read them
// back.
//
// A whole-request refusal with ERROR_CODE_PAIR_BACKLOGGED,
// ERROR_CODE_CELL_BACKLOGGED or ERROR_CODE_SHARD_BACKLOGGED is an unknown
// outcome (errors.MutationOutcomeUnknown), not a retryable refusal as on a
// single-order call. Other items may be in effect: resend the same request ID
// and items within 90 seconds of the first attempt, otherwise read the orders
// back. Pass your own requestID to be able to resend it.
func (s *OrdersService) BatchCancel(ctx context.Context, account AccountScope, items []models.BatchCancelItem, subAccountID *string, requestID *string) (models.BatchCancelOrdersResult, error) {
	sub, err := s.scoped.resolveWriteSubAccountID(subAccountID, account)
	if err != nil {
		return models.BatchCancelOrdersResult{}, err
	}
	protoReq, err := codecs.BatchCancelOrdersToProto(items, sub, requestID)
	if err != nil {
		return models.BatchCancelOrdersResult{}, err
	}
	result, err := UnaryAuthDecoded(ctx, s.transport, s.writeClient().BatchCancelOrders, protoReq, func(msg *orderv1.BatchCancelOrdersResponse) (models.BatchCancelOrdersResult, error) {
		if err := batchResultCount("BatchCancelOrders", len(items), len(msg.GetResults())); err != nil {
			return models.BatchCancelOrdersResult{}, err
		}
		return decode.BatchCancelFromProto(msg)
	})
	return result, batchBacklogCertainty(err)
}

// BatchReplace replaces multiple same-symbol orders and returns after admission.
//
// The response is an admission receipt. Old IDs are the stale predecessors;
// replacement IDs are successors. Poll GetBatchReplaceStatus to reconcile item
// phases and IDs, not to infer execution finality. Reuse the same requestID
// when retrying the same logical batch: an identical retry replays the
// admission for 90 seconds from acceptance, with the original AcceptedTsNs.
// Read the status within that window; after it, reconcile the individual
// orders and never send an accepted batch again. Only a batch that admitted
// at least one item keeps its result: one whose every item was rejected keeps
// none, so a repeat under its request ID is evaluated as a new request and
// GetBatchReplaceStatus answers not found for it.
//
// A reply without exactly one result per item is a
// *errors.ResponseContractError: orders may have been replaced, so read them
// back.
func (s *OrdersService) BatchReplace(ctx context.Context, account AccountScope, items []models.BatchReplaceItem, symbol string, subAccountID *string, requestID *string) (models.BatchReplaceOrdersResult, error) {
	if err := s.ensureCatalogs(ctx); err != nil {
		return models.BatchReplaceOrdersResult{}, err
	}
	sub, err := s.scoped.resolveWriteSubAccountID(subAccountID, account)
	if err != nil {
		return models.BatchReplaceOrdersResult{}, err
	}
	// The API authorizes the sub-account before it looks up the pair: a
	// sub-account of 0 is refused before a symbol or scale it can't resolve.
	symbolID, err := resolveTradedSymbolID(s.catalogs, &symbol, nil, "batch_replace")
	if err != nil {
		return models.BatchReplaceOrdersResult{}, firstRefusal(zeroSubAccountRefusal(sub), err)
	}
	scale, err := codecs.QuantityScaleForSymbol(s.catalogs, &symbol)
	if err != nil {
		return models.BatchReplaceOrdersResult{}, firstRefusal(zeroSubAccountRefusal(sub), err)
	}
	protoReq, err := codecs.BatchReplaceOrdersToProto(items, symbolID, sub, requestID, scale, symbol)
	if err != nil {
		return models.BatchReplaceOrdersResult{}, err
	}
	return UnaryAuthDecoded(ctx, s.transport, s.writeClient().BatchReplaceOrders, protoReq, func(msg *orderv1.BatchReplaceOrdersResponse) (models.BatchReplaceOrdersResult, error) {
		if err := batchResultCount("BatchReplaceOrders", len(items), len(msg.GetResults())); err != nil {
			return models.BatchReplaceOrdersResult{}, err
		}
		return decode.BatchReplaceFromProto(msg)
	})
}

// GetBatchReplaceStatus returns the execution status of one accepted batch
// replacement: its admission and each item's current phase. A working
// successor is live, but not necessarily execution-final.
//
// The status is retained for 90 seconds from the batch's acceptance and is
// readable as soon as BatchReplace returns; each item's phase then advances
// asynchronously. batchRequestID is the exact 64-bit BatchRequestID that
// BatchReplace returned.
//
//   - UNAVAILABLE (*errors.ServerError) means the status can't be
//     established yet: send the same request again within the window. A
//     read writes nothing, so reading again is safe, although
//     errors.MutationOutcomeUnknown reports the generic code and
//     errors.IsRetryable does not (see errors.MutationOutcomeUnknown).
//   - Not found (*errors.APIError with Code "not_found") means the account has
//     no retained batch with this ID: none was accepted for it, or the window
//     ended. It never proves that a replacement was rejected.
//
// After the window, reconcile the individual orders with Orders.Get, by each
// item's old and replacement order IDs, and never send an accepted batch again
// because its status is not found: a batch sent after the window is admitted
// as a new one.
//
// An item's UpdatedTsNs is an observation time: for an item refused after its
// admission it can be a later time at which the service recovered and
// observed the refusal, so two reads may differ for the same refusal. Don't
// use it to identify the refusal.
func (s *OrdersService) GetBatchReplaceStatus(ctx context.Context, account AccountScope, batchRequestID string, subAccountID *string) (models.BatchReplaceStatusResult, error) {
	req := &orderv1.GetBatchReplaceStatusRequest{}
	id, err := codecs.ParseFieldID(req, "batch_request_id", batchRequestID, "batch_request_id")
	if err != nil {
		return models.BatchReplaceStatusResult{}, err
	}
	req.BatchRequestId = id
	if err := s.scoped.ApplyOptionalSubaccountIDPtr(&req.SubaccountId, account, subAccountID); err != nil {
		return models.BatchReplaceStatusResult{}, err
	}
	return UnaryAuthDecoded(ctx, s.transport, s.readClient().GetBatchReplaceStatus, req, batchReplaceStatusOf(id))
}

// GetModifyResult reads the result of the modification sent with requestID
// (ModifyParams.RequestID), to resolve a ModifyWith whose outcome is unknown,
// such as one that timed out. requestID must be what the modification sent:
// 1 to 64 characters of [A-Za-z0-9._:/-], checked before sending.
//
// The result's Phase is "in_flight" while the modification was accepted and
// has no final answer: read again shortly. Once "answered", Result is the
// final answer, applied or rejected. A read answered UNAVAILABLE can be sent
// again: the result cannot be established yet, and a read writes nothing
// (errors.MutationOutcomeUnknown reports the generic code, and
// errors.IsRetryable does not). NOT_FOUND means no modification is in
// flight and none is kept under requestID: none was accepted with it,
// ModifyOrder itself returned the rejection, or the 5 minutes a result is kept
// ended. It never proves a rejection: reconcile the order itself, and never
// send the modification again because its result is not found.
//
// Use a fresh request ID for each distinct modification. One used again after
// its 90-second replay names the newest modification accepted under it; on
// reuse, compare the result's TsNs with when the modification was sent. The
// read is available as soon as ModifyWith returns and costs one unit of the
// account's trading read limit.
func (s *OrdersService) GetModifyResult(ctx context.Context, account AccountScope, requestID string, subAccountID *string) (models.ModifyOrderResultRead, error) {
	id, err := codecs.ExactRequestID(requestID)
	if err != nil {
		return models.ModifyOrderResultRead{}, err
	}
	req := &orderv1.GetModifyOrderResultRequest{RequestId: id}
	if err := s.scoped.ApplyOptionalSubaccountIDPtr(&req.SubaccountId, account, subAccountID); err != nil {
		return models.ModifyOrderResultRead{}, err
	}
	decodeFn := echoed("GetModifyOrderResult", "request_id", id, func(msg *orderv1.GetModifyOrderResultResponse) (string, bool) {
		return msg.GetRequestId(), true
	}, decode.ModifyOrderResultReadFromProto)
	return UnaryAuthDecoded(ctx, s.transport, s.readClient().GetModifyOrderResult, req, decodeFn)
}

// batchReplaceStatusOf decodes a GetBatchReplaceStatus reply for the batch
// with request ID id: a reply naming another batch is a
// *errors.ResponseContractError.
func batchReplaceStatusOf(id uint64) func(*orderv1.GetBatchReplaceStatusResponse) (models.BatchReplaceStatusResult, error) {
	return echoed("GetBatchReplaceStatus", "batch_request_id", codecs.FormatFieldID((*orderv1.GetBatchReplaceStatusRequest)(nil), "batch_request_id", id), func(msg *orderv1.GetBatchReplaceStatusResponse) (string, bool) {
		return codecs.PublicID(msg, "batch_request_id"), true
	}, decode.BatchReplaceStatusFromProto)
}

// batchReplaceStatusWindow is how long GetBatchReplaceStatus keeps a batch's
// status, from its acceptance.
var batchReplaceStatusWindow = 90 * time.Second

// batchReplacePoll is the wait between WaitBatchReplace status reads.
var batchReplacePoll = unavailableRetry{first: 50 * time.Millisecond, max: 500 * time.Millisecond}

// WaitBatchReplace polls GetBatchReplaceStatus until no item is still
// admitted, that is until each is working, rejected or terminal, and returns
// that status. Waits start at 50 ms and double up to 500 ms. A read answered
// UNAVAILABLE or another 5xx is polled again. A read answered not found is
// polled again too, because an older API could answer not
// found for a few seconds after admission; not found never means the batch
// was rejected.
//
// A rejected item changed nothing, including one admitted and then refused
// when applied: its order keeps OldOrderID, and Code and ErrorCode name the
// refusal. Only a status item's ReplacementOrderID, or an order read, proves
// a successor order; the planned ID in BatchReplace's admission answer does
// not.
//
// The status is kept for 90 s from the batch's acceptance. When that window
// ends with an item still admitted, WaitBatchReplace returns the last status
// with *errors.BatchReplaceWindowExpiredError: reconcile the orders with order
// reads. A read still in flight when the window ends is abandoned. Bound the
// wait further with ctx; its cancellation or deadline returns ctx.Err().
func (s *OrdersService) WaitBatchReplace(ctx context.Context, account AccountScope, batchRequestID string, subAccountID *string) (models.BatchReplaceStatusResult, error) {
	deadline := waitClock.Now().Add(batchReplaceStatusWindow)
	delay := batchReplacePoll.first
	var last models.BatchReplaceStatusResult
	for {
		// Bound the read itself by the window: a slow answer must not keep
		// the wait past it.
		readCtx, cancelRead := waitClock.WithDeadline(ctx, deadline)
		status, err := s.GetBatchReplaceStatus(readCtx, account, batchRequestID, subAccountID)
		readExpired := readCtx.Err() != nil
		cancelRead()
		switch {
		case ctx.Err() != nil:
			// The caller canceled the wait or its own deadline passed.
			return last, ctx.Err()
		case err != nil && readExpired:
			return last, &sdkerrors.BatchReplaceWindowExpiredError{BatchRequestID: batchRequestID}
		case err == nil:
			last = status
			if status.AcceptedTsNs != 0 {
				deadline = time.Unix(0, int64(status.AcceptedTsNs)).Add(batchReplaceStatusWindow)
			}
			if models.IsBatchReplaceSettled(status) {
				return status, nil
			}
		case readUnavailable(err) || batchStatusNotFound(err):
			// Not readable yet: a new batch's status can read not found
			// for a few seconds after admission. Read again within the
			// window.
		default:
			return last, err
		}
		// Never sooner than the Retry-After an unavailable answer asked for.
		wait := delay
		if err != nil {
			wait = retrywait.Delay(err, delay)
		}
		if waitClock.Now().Add(wait).After(deadline) {
			return last, &sdkerrors.BatchReplaceWindowExpiredError{BatchRequestID: batchRequestID}
		}
		if waitErr := waitClock.Wait(ctx, wait); waitErr != nil {
			return last, waitErr
		}
		delay = min(2*delay, batchReplacePoll.max)
	}
}

// batchStatusNotFound reports a status read answered not found.
func batchStatusNotFound(err error) bool {
	var apiErr *sdkerrors.APIError
	return errors.As(err, &apiErr) &&
		(apiErr.Code == connect.CodeNotFound.String() || apiErr.Code == orderv1.ErrorCode_ERROR_CODE_NOT_FOUND.String())
}

// readUnavailable reports a transient server or transport failure of a read.
// A failed catalog load is never transient: the client never loads its
// catalogs again, whatever the load failed with.
func readUnavailable(err error) bool {
	var hydrationErr *sdkerrors.CatalogHydrationError
	if errors.As(err, &hydrationErr) {
		return false
	}
	var serverErr *sdkerrors.ServerError
	var transportErr *sdkerrors.TransportError
	var apiErr *sdkerrors.APIError
	return errors.As(err, &serverErr) || errors.As(err, &transportErr) ||
		(errors.As(err, &apiErr) && apiErr.Code == orderv1.ErrorCode_ERROR_CODE_UNAVAILABLE.String())
}

// Subscribe streams an account's orders over the private WebSocket until the
// subscription is closed or ctx is canceled. accountID is a public ID string
// or a positive integer, which is encoded as its public ID (42 is "j"), and
// defaults to the client's account ID when nil or "".
//
// Events arrive on Messages(): OrderStreamConnected, then an OrderSnapshot of
// the live view, then OrderUnit changes, plus OrderStale, OrderStreamDisconnected
// and OrderStreamError. Orders decode to the same models.Order as the order
// reads; keep the copy with the higher Version. Gaps, expiring tokens and
// reconnects resume from the last applied position. Live events are shared by
// every subscription of the same account, nested values included: treat them
// as read-only, and copy every nested value you change, not only the slice
// (slices.Clone(e.Orders) is shallow; see realtime.OrderStreamEvent).
func (s *OrdersService) Subscribe(ctx context.Context, accountID any) (*realtime.Subscription[realtime.OrderStreamEvent], error) {
	if err := requireRealtime(s.realtime); err != nil {
		return nil, err
	}
	resolved, err := ResolveAccountID(accountID, s.defaultAccountID)
	if err != nil {
		return nil, err
	}
	return s.realtime.SubscribeOrders(ctx, resolved)
}

// WaitForOrderTradesComplete polls GetOrder until the order is terminal
// (Status "filled", "canceled" or "rejected") and the sum of returned trade
// quantities equals its cumulative filled quantity, or the timeout elapses. A
// timeout of zero or less waits 15 s.
//
// Trade projection can lag the order filled/cum qty fields; use this helper
// when an order's fills must be final and fully projected before continuing.
// ExecutionsComplete alone does not mean that: it is also true for a working
// order whose fills so far are all recorded, for example after a partial fill,
// so such an order keeps the wait polling until it ends or the timeout passes.
// To check the trades recorded so far on a working order, read it with Get
// and compare its trades to CumQty. Each poll reads every execution page, and
// the result carries the order, trades and transfers of the last poll with
// that read's ExecutionsComplete. A settlement leg listed on several pages,
// because its match's fills span them, is returned once, by its leg key
// (TxID, AccountCode, IsDebit): legs that share a TxID but differ in
// AccountCode or IsDebit are different legs and are all returned.
//
// The timeout bounds the whole wait, page reads included: a read still in
// flight when it passes is abandoned, a read that finishes after it is no
// success, and the wait returns the last poll's result with an error that
// wraps context.DeadlineExceeded. A
// next_page_token that repeats a page token of the same poll returns
// *errors.ResponseContractError. A ctx cancellation or deadline returns
// ctx.Err().
func (s *OrdersService) WaitForOrderTradesComplete(
	ctx context.Context,
	account AccountScope,
	key models.OrderKey,
	subAccountID *string,
	timeout time.Duration,
) (models.GetOrderResult, error) {
	if timeout <= 0 {
		timeout = 15 * time.Second
	}
	// The wait reads waitClock, the wall clock in production.
	deadline := waitClock.Now().Add(timeout)
	waitCtx, cancel := waitClock.WithDeadline(ctx, deadline)
	defer cancel()
	// expired reports the wait's own deadline as passed. A page read it cuts
	// short can fail before waitCtx says so: Connect sends the server the
	// remaining time in whole milliseconds, so the server's copy of the
	// deadline can pass up to 1 ms earlier.
	expired := func() bool {
		return waitCtx.Err() != nil || deadline.Sub(waitClock.Now()) < time.Millisecond
	}
	var last models.GetOrderResult
	timedOut := func() error {
		cum := int64(0)
		if last.Order != nil {
			cum = last.Order.CumQty.Scaled()
		}
		return fmt.Errorf(
			"order trades not complete within %s: cum_qty=%d trade_qty_sum=%d trades=%d: %w",
			timeout, cum, sumTradeQty(last.Trades), len(last.Trades), context.DeadlineExceeded,
		)
	}
	for {
		detail, err := s.getOrderExecutionPages(waitCtx, account, key, subAccountID)
		switch {
		case ctx.Err() != nil:
			return last, ctx.Err()
		case err != nil && expired():
			// The timeout cut a page read short.
			return last, timedOut()
		case err != nil:
			return last, err
		}
		last = detail
		// A read answered in time can still finish after the deadline: it
		// is then the last result of a wait that timed out, not a success.
		if !waitClock.Now().Before(deadline) {
			return last, timedOut()
		}
		if detail.Order != nil && orderTradesComplete(detail) {
			return detail, nil
		}
		if waitClock.Wait(waitCtx, 100*time.Millisecond) != nil {
			if ctx.Err() != nil {
				return last, ctx.Err()
			}
			return last, timedOut()
		}
	}
}

// orderLegKey identifies a settlement leg: (tx_id, account_code, is_debit).
type orderLegKey struct {
	txID        string
	accountCode int32
	isDebit     bool
}

func legKeyOf(leg models.OrderTransfer) orderLegKey {
	return orderLegKey{txID: leg.TxID, accountCode: leg.AccountCode, isDebit: leg.IsDebit}
}

// getOrderExecutionPages reads one order with every page of its execution
// history and returns the order, the trades and transfers of all pages, and
// the final page's ExecutionsComplete. A page lists the settlement legs of
// the matches on it, so a match whose fills span pages repeats its legs: a
// leg whose leg key (tx_id, account_code, is_debit) an earlier page listed is
// kept once, at its first position. Legs sharing a tx_id but differing in
// account_code or is_debit are different legs and are all kept. A leg without
// a tx_id is kept.
func (s *OrdersService) getOrderExecutionPages(
	ctx context.Context,
	account AccountScope,
	key models.OrderKey,
	subAccountID *string,
) (models.GetOrderResult, error) {
	includeHistory := true
	var pageToken *string
	var trades []models.UserTrade
	var transfers []models.OrderTransfer
	var order *models.Order
	requested := map[string]bool{}
	settled := map[orderLegKey]bool{}
	for {
		page, err := s.Get(ctx, account, key, subAccountID, false, false, models.GetOrderOptions{
			IncludeExecutionHistory: &includeHistory,
			PageToken:               pageToken,
		})
		if err != nil {
			return models.GetOrderResult{}, err
		}
		if page.Order != nil {
			if page.Order.OrderID != "" {
				key = models.OrderKeyByID(page.Order.OrderID)
			}
			order = page.Order
		}
		trades = append(trades, page.Trades...)
		for _, leg := range page.Transfers {
			if leg.TxID == "" || !settled[legKeyOf(leg)] {
				transfers = append(transfers, leg)
			}
		}
		for _, leg := range page.Transfers {
			if leg.TxID != "" {
				settled[legKeyOf(leg)] = true
			}
		}
		if page.NextPageToken == "" {
			return models.GetOrderResult{
				Order:              order,
				Trades:             trades,
				Transfers:          transfers,
				ExecutionsComplete: page.ExecutionsComplete,
			}, nil
		}
		if requested[page.NextPageToken] {
			return models.GetOrderResult{}, &sdkerrors.ResponseContractError{
				Operation: "GetOrder",
				Msg:       "next_page_token repeats an earlier page token",
			}
		}
		token := page.NextPageToken
		requested[token] = true
		pageToken = &token
	}
}

// orderTradesComplete reports an order that has ended and whose trades add up
// to its cumulative filled quantity: no further fill can follow.
func orderTradesComplete(detail models.GetOrderResult) bool {
	if detail.Order == nil {
		return false
	}
	switch detail.Order.Status {
	case "filled", "canceled", "rejected":
	default:
		return false
	}
	return sumTradeQty(detail.Trades) == detail.Order.CumQty.Scaled()
}

func sumTradeQty(trades []models.UserTrade) int64 {
	var sum int64
	for _, trade := range trades {
		sum += trade.Qty.Scaled()
	}
	return sum
}

// namesNoMarket reports whether a batch create item names symbol_id 0 and no
// symbol: an item the API rejects on its own.
func namesNoMarket(req models.CreateOrderRequest) bool {
	return req.SymbolID != nil && *req.SymbolID == 0 && (req.Symbol == nil || strings.TrimSpace(*req.Symbol) == "")
}

func resolveOrderSymbolID(c *catalogs.Manager, req *models.CreateOrderRequest, fallback *string, label string) error {
	symbol := req.Symbol
	if symbol == nil && req.SymbolID == nil {
		symbol = fallback
	}
	id, err := resolveTradedSymbolID(c, symbol, req.SymbolID, label)
	if err != nil {
		return err
	}
	if id == 0 {
		return &sdkerrors.ValidationError{Msg: label + " requires a resolved non-zero symbol_id"}
	}
	if c == nil {
		return &sdkerrors.ValidationError{Msg: label + " quantity scale is unavailable; hydrate catalogs"}
	}
	canonical := c.SymbolForSymbolID(id)
	if canonical == nil {
		return &sdkerrors.ValidationError{Msg: label + " quantity scale is unavailable for symbol_id; hydrate catalogs"}
	}
	if req.Symbol != nil && *req.Symbol != *canonical {
		return &sdkerrors.ValidationError{Msg: label + " symbol mismatch: supplied symbol does not match symbol_id"}
	}
	req.SymbolID = &id
	req.Symbol = canonical
	return nil
}

func quantityScaleForOrderWrite(c *catalogs.Manager, symbol *string, symbolID *uint32) (int, error) {
	if symbolID == nil {
		return codecs.QuantityScaleForSymbol(c, symbol)
	}
	if c != nil {
		scale, ok := c.BaseQuantityScaleForSymbolID(*symbolID)
		if !ok {
			return 0, &sdkerrors.ValidationError{
				Msg: "quantity scale for symbol_id is unavailable; call WaitForCatalogs before placing orders",
			}
		}
		return scale, nil
	}
	return 0, &sdkerrors.ValidationError{Msg: "quantity scale requires catalogs and symbol"}
}

func quoteQuantityScaleForOrderWrite(c *catalogs.Manager, symbol *string, symbolID *uint32, required bool) (int, error) {
	if !required {
		return 0, nil
	}
	if symbolID == nil {
		return codecs.QuoteQuantityScaleForSymbol(c, symbol)
	}
	if c != nil {
		scale, ok := c.QuoteQuantityScaleForSymbolID(*symbolID)
		if !ok {
			return 0, &sdkerrors.ValidationError{
				Msg: "quote quantity scale for symbol_id is unavailable; call WaitForCatalogs before placing quote-budget orders",
			}
		}
		return scale, nil
	}
	return 0, &sdkerrors.ValidationError{Msg: "quote quantity scale requires catalogs and symbol"}
}

// scaleOrdersList attaches the pair's base quantity scale to each listed order.
func scaleOrdersList(list models.OrdersList, scales decode.BaseQuantityScales) models.OrdersList {
	decode.ScaleOrders(list.Orders, scales)
	return list
}

// CreateOrderList places an order list on one pair: a good-till-canceled
// limit order, the working order, placed and funded now, and a pending
// member, a second good-till-canceled limit order (in.PendingOrder, OTO) or a
// take-profit and stop-loss OCO (in.PendingOco, OTOCO), subject to available
// funds and the trading rules in force. The pending member is submitted and
// funded only after the working order fully executes and settles: a partial
// fill alone never submits it. Members cannot be modified: cancel the list
// and create a new one. Read each member's fills with Get, and an OTOCO's
// legs with Triggers.Get by OrderList.TakeProfitTriggerID and
// StopLossTriggerID.
//
// in.ClientListID is the idempotency key: a create with the same key and
// identical terms returns the original receipt until 90 seconds after the
// list's obligations close, so send a create whose outcome is unknown again
// with the same key (see models.CreateOrderListInput).
//
// The account or sub-account is chosen as for Create. The market, given by
// in.Symbol and/or in.SymbolID, is resolved through the catalogs, whose pair
// scales the quantities. Neither or both of in.PendingOrder and
// in.PendingOco, the STP mode decrement, and the other mistakes
// codecs.CreateOrderListToProto lists are refused before sending with an
// *errors.ValidationError.
//
// Until the feature opens, the API answers ERROR_CODE_ORDER_LIST_NOT_SUPPORTED
// as an *errors.APIError carrying that code.
func (s *OrdersService) CreateOrderList(ctx context.Context, account AccountScope, in models.CreateOrderListInput, subAccountID *string) (models.CreateOrderListResult, error) {
	if err := s.ensureCatalogs(ctx); err != nil {
		return models.CreateOrderListResult{}, err
	}
	sub, err := s.scoped.resolveWriteSubAccountID(subAccountID, account)
	if err != nil {
		return models.CreateOrderListResult{}, err
	}
	const label = "orders.create_order_list"
	symbolID, err := resolveTradedSymbolID(s.catalogs, in.Symbol, in.SymbolID, label)
	if err != nil {
		return models.CreateOrderListResult{}, err
	}
	if symbolID == 0 {
		return models.CreateOrderListResult{}, localrefusal.Schema(&sdkerrors.ValidationError{Msg: label + " requires a resolved non-zero symbol_id"}, "symbol_id", "uint32.gt")
	}
	scale, err := quantityScaleForOrderWrite(s.catalogs, nil, &symbolID)
	if err != nil {
		return models.CreateOrderListResult{}, err
	}
	var symbol string
	if name := s.catalogs.SymbolForSymbolID(symbolID); name != nil {
		symbol = *name
	}
	req, err := codecs.CreateOrderListToProto(symbolID, symbol, in, sub, scale)
	if err != nil {
		return models.CreateOrderListResult{}, err
	}
	return UnaryAuthDecoded(ctx, s.transport, s.writeClient().CreateOrderList, req, decode.CreateOrderListFromProto)
}

// CancelOrderList cancels an order list by the OrderListID CreateOrderList
// returned: it stops a pending activation and requests the cancellation of
// the live member. Executions already committed can still settle. A repeat
// returns the list's current state. An ID that is not an order list public
// ID ("ol_..."), or names 0, is refused before sending with an
// *errors.ValidationError.
//
// Until the feature opens, the API answers ERROR_CODE_ORDER_LIST_NOT_SUPPORTED
// as an *errors.APIError carrying that code.
//
// With models.DryRunOptions{DryRun: true}, the cancel is checked, not made:
// the result's DryRunResult says what it would do now.
func (s *OrdersService) CancelOrderList(ctx context.Context, account AccountScope, orderListID string, subAccountID *string, opts ...models.DryRunOptions) (models.CancelOrderListResult, error) {
	dryRun, err := dryRunOption("orders.cancel_order_list", opts)
	if err != nil {
		return models.CancelOrderListResult{}, err
	}
	req := &orderv1.CancelOrderListRequest{DryRun: dryRun}
	id, err := codecs.ParseFieldID(req, "order_list_id", orderListID, "order_list_id")
	if err != nil {
		return models.CancelOrderListResult{}, localrefusal.ZeroID(err, "order_list_id", "fixed64.gt")
	}
	req.OrderListId = id
	sub, err := s.scoped.ResolveSubAccountID(subAccountID, account)
	if err != nil {
		return models.CancelOrderListResult{}, err
	}
	if req.SubaccountId, err = codecs.ParseOptionalSubaccountID(sub); err != nil {
		return models.CancelOrderListResult{}, err
	}
	result, err := UnaryAuthDecoded(ctx, s.transport, s.writeClient().CancelOrderList, req, decode.CancelOrderListFromProto)
	if err == nil {
		err = dryRunAnswered("CancelOrderList", dryRun, result.DryRunResult)
	}
	return result, err
}

// GetOrderList reads one order list by exactly one of orderListID, its
// permanent ID, readable after the list ends, or clientListID, which reads
// the latest list created under that key. Neither or both, an ID that is not
// an order list public ID, and a client list ID that breaks the contract's
// pattern are refused before sending with an *errors.ValidationError.
//
// As Get does for an order, a list the account does not have is the API's
// NOT_FOUND error, an *errors.APIError, never an empty result. Like
// Triggers.Get, it retries UNAVAILABLE with the same request for about 2 s
// while the list history catches up.
func (s *OrdersService) GetOrderList(ctx context.Context, account AccountScope, orderListID, clientListID *string, subAccountID *string) (models.OrderList, error) {
	req := &orderv1.GetOrderListRequest{}
	switch {
	case orderListID != nil && clientListID != nil:
		return models.OrderList{}, &sdkerrors.ValidationError{Msg: "orders.get_order_list takes exactly one of order_list_id or client_list_id, not both"}
	case orderListID != nil:
		id, err := codecs.ParseFieldID(req, "order_list_id", *orderListID, "order_list_id")
		if err != nil {
			return models.OrderList{}, localrefusal.ZeroID(err, "order_list_id", "fixed64.gt")
		}
		req.Selector = &orderv1.GetOrderListRequest_OrderListId{OrderListId: id}
	case clientListID != nil:
		key, err := codecs.ValidateClientListID(*clientListID)
		if err != nil {
			return models.OrderList{}, codecs.ClientListIDRefusal(err, req, "client_list_id", *clientListID)
		}
		req.Selector = &orderv1.GetOrderListRequest_ClientListId{ClientListId: key}
	default:
		return models.OrderList{}, localrefusal.Schema(&sdkerrors.ValidationError{Msg: "orders.get_order_list requires exactly one of order_list_id or client_list_id"}, "selector", "required")
	}
	if err := s.scoped.ApplyOptionalSubaccountIDPtr(&req.SubaccountId, account, subAccountID); err != nil {
		return models.OrderList{}, err
	}
	scales, err := readQuantityScales(ctx, s.catalogs)
	if err != nil {
		return models.OrderList{}, err
	}
	decodeFn := scaledRead(decode.GetOrderListFromProto, decode.ScaleOrderList, scales)
	if id, ok := req.Selector.(*orderv1.GetOrderListRequest_OrderListId); ok {
		decodeFn = echoed("GetOrderList", "order_list_id", codecs.FormatFieldID(req, "order_list_id", id.OrderListId), func(msg *orderv1.GetOrderListResponse) (string, bool) {
			return codecs.PublicID(msg.GetOrderList(), "order_list_id"), msg.GetOrderList() != nil
		}, decodeFn)
	} else {
		decodeFn = echoed("GetOrderList", "client_list_id", req.GetClientListId(), func(msg *orderv1.GetOrderListResponse) (string, bool) {
			return msg.GetOrderList().GetClientListId(), msg.GetOrderList() != nil
		}, decodeFn)
	}
	return UnaryAuthDecoded(ctx, s.transport, retryUnavailable(orderListReadRetry, s.readClient().GetOrderList), req, decodeFn)
}

// ListOrderListsParams selects the order lists ListOrderLists reads.
type ListOrderListsParams struct {
	// Account and SubAccountID select the account as for ListHistory.
	Account      AccountScope
	SubAccountID *string
	// Symbol or SymbolID keeps one pair's lists; neither, or a SymbolID of
	// 0, keeps every pair. A name is resolved through the catalogs.
	Symbol   *string
	SymbolID *uint32
	// Phase keeps the lists in one phase (an OrderList.Phase label); ""
	// keeps every phase. An unknown label is refused before sending.
	Phase string
	// OpenOnly keeps the lists whose obligations have not closed.
	OpenOnly bool
	// StartTime is the inclusive creation lower bound and EndTime the
	// exclusive upper bound; a zero time sends none. Without StartTime the
	// pages cover every list up to the end, newest first, and their tokens
	// lead through all of them. With it the range up to the end is at most 31
	// days, and a longer one fails with ERROR_CODE_TIME_RANGE_TOO_LONG.
	// Without EndTime the server's current time is the end, which the first
	// page fixes for its page tokens.
	StartTime time.Time
	EndTime   time.Time
	// Limit is the page size, 0 to 500; 0 uses the server's default of
	// 100, and a larger one is refused before sending.
	Limit int
	// PageToken continues from an earlier page's NextPageToken, sent with the
	// same account, filters and time bounds. A token that cannot continue the
	// request fails with ERROR_CODE_PAGE_TOKEN_INVALID.
	PageToken string
}

// ListOrderLists reads one page of the account's order lists, newest
// creation first. OrderLists iterates every page.
func (s *OrdersService) ListOrderLists(ctx context.Context, params ListOrderListsParams) (models.OrderListsPage, error) {
	limit, err := PaginationLimit(params.Limit, "limit")
	if err != nil {
		return models.OrderListsPage{}, err
	}
	req := &orderv1.ListOrderListsRequest{Limit: limit, PageToken: params.PageToken, OpenOnly: params.OpenOnly}
	if err := codecs.CheckPageLimit(req); err != nil {
		return models.OrderListsPage{}, err
	}
	if req.Phase, err = codecs.OrderListPhaseFilter(params.Phase); err != nil {
		return models.OrderListsPage{}, err
	}
	if !params.StartTime.IsZero() {
		req.StartTime = timestamppb.New(params.StartTime)
	}
	if !params.EndTime.IsZero() {
		req.EndTime = timestamppb.New(params.EndTime)
	}
	if err := s.scoped.ApplyOptionalSubaccountIDPtr(&req.SubaccountId, params.Account, params.SubAccountID); err != nil {
		return models.OrderListsPage{}, err
	}
	const label = "orders.list_order_lists"
	if err := checkOptionalSymbol(params.Symbol, label); err != nil {
		return models.OrderListsPage{}, err
	}
	if namesSymbol(params.Symbol) {
		if err := s.ensureCatalogs(ctx); err != nil {
			return models.OrderListsPage{}, err
		}
	}
	if req.SymbolId, err = ResolveOptionalSymbolID(s.catalogs, params.Symbol, params.SymbolID, label); err != nil {
		return models.OrderListsPage{}, err
	}
	scales, err := readQuantityScales(ctx, s.catalogs)
	if err != nil {
		return models.OrderListsPage{}, err
	}
	return UnaryAuthDecoded(ctx, s.transport, s.readClient().ListOrderLists, req, scaledRead(decode.OrderListsPageFromProto, decode.ScaleOrderListsPage, scales))
}

// OrderLists iterates the account's order lists from params.PageToken (or
// the newest), following each page's NextPageToken with the same filters
// until it is empty. It stops at the first error.
func (s *OrdersService) OrderLists(ctx context.Context, params ListOrderListsParams) iter.Seq2[models.OrderList, error] {
	return paginate(params.PageToken, func(token string) ([]models.OrderList, string, error) {
		page := params
		page.PageToken = token
		list, err := s.ListOrderLists(ctx, page)
		return list.OrderLists, list.NextPageToken, err
	})
}
