package services

import (
	"context"
	"fmt"
	"strings"

	"github.com/Fabric-Labs/polyester-sdk-go/catalogs"
	"github.com/Fabric-Labs/polyester-sdk-go/codecs"
	"github.com/Fabric-Labs/polyester-sdk-go/codecs/decode"
	sdkerrors "github.com/Fabric-Labs/polyester-sdk-go/errors"
	triggersv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/triggers/v1"
	"github.com/Fabric-Labs/polyester-sdk-go/gen/triggers/v1/triggersv1connect"
	"github.com/Fabric-Labs/polyester-sdk-go/internal/localrefusal"
	"github.com/Fabric-Labs/polyester-sdk-go/models"
	"github.com/Fabric-Labs/polyester-sdk-go/realtime"
	"github.com/Fabric-Labs/polyester-sdk-go/transport"
	"google.golang.org/protobuf/proto"
)

type TriggersService struct {
	transport            *transport.Factory
	catalogs             *catalogs.Manager
	scoped               ScopedSubAccount
	defaultAccountID     *string
	realtime             RealtimeClient
	catalogHydrationDone <-chan struct{}
	catalogLastError     func() error
}

func NewTriggersService(
	factory *transport.Factory,
	cats *catalogs.Manager,
	defaultSubAccountID *string,
	realtime RealtimeClient,
	defaultAccountID *string,
	catalogHydrationDone <-chan struct{},
	catalogLastError func() error,
) *TriggersService {
	return &TriggersService{
		transport:            factory,
		catalogs:             cats,
		scoped:               ScopedSubAccount{DefaultSubAccountID: defaultSubAccountID},
		realtime:             realtime,
		defaultAccountID:     defaultAccountID,
		catalogHydrationDone: catalogHydrationDone,
		catalogLastError:     catalogLastError,
	}
}

func (s *TriggersService) ensureCatalogs(ctx context.Context) error {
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

func (s *TriggersService) client() triggersv1connect.TriggersServiceClient {
	return triggersv1connect.NewTriggersServiceClient(s.transport.HTTP, s.transport.Config.APIURL, s.transport.ConnectOptions(true)...)
}

// List reads triggers. It retries UNAVAILABLE with the same request for
// about 2 s (25 ms, doubling, capped at 500 ms): trigger reads answer it until
// they reflect every answered trigger change.
//
// limit is the page size, 1 to 1000; 0 uses the server's default of 100,
// and a larger one is refused before sending.
//
// One optional models.ListTriggersOptions filters by trigger type, by
// parent order and by market ID; an invalid filter is refused before
// sending.
func (s *TriggersService) List(ctx context.Context, account AccountScope, subAccountID, symbol *string, status []string, limit int, pageToken *string, opts ...models.ListTriggersOptions) (models.TriggersList, error) {
	if len(opts) > 1 {
		return models.TriggersList{}, &sdkerrors.ValidationError{Msg: "triggers.List accepts at most one ListTriggersOptions value"}
	}
	parsedLimit, err := PaginationLimit(limit, "limit")
	if err != nil {
		return models.TriggersList{}, err
	}
	req := &triggersv1.ListTriggersRequest{Limit: parsedLimit}
	if err := codecs.CheckPageLimit(req); err != nil {
		return models.TriggersList{}, err
	}
	if len(opts) == 1 {
		if err := applyListTriggersOptions(req, opts[0]); err != nil {
			return models.TriggersList{}, err
		}
	}
	if pageToken != nil && *pageToken != "" {
		req.PageToken = *pageToken
	}
	sub, err := s.scoped.ResolveSubAccountID(subAccountID, account)
	if err != nil {
		return models.TriggersList{}, err
	}
	if parsed, err := codecs.ParseOptionalSubaccountID(sub); err != nil {
		return models.TriggersList{}, err
	} else if parsed != nil {
		req.SubaccountId = parsed
	}
	var symbolID *uint32
	if len(opts) == 1 {
		symbolID = opts[0].SymbolID
	}
	if symbolID != nil {
		// As the Rust SDK: a blank symbol, then an ID of 0, then an ID with a
		// symbol is refused; an ID alone is sent as given.
		if err := checkOptionalSymbol(symbol, "triggers.list"); err != nil {
			return models.TriggersList{}, err
		}
		if *symbolID == 0 {
			return models.TriggersList{}, &sdkerrors.ValidationError{Msg: "triggers.list symbol_id must be non-zero when explicitly supplied"}
		}
		if symbol != nil {
			return models.TriggersList{}, &sdkerrors.ValidationError{Msg: "triggers.list accepts symbol or symbol_id, not both"}
		}
		req.SymbolId = *symbolID
	} else {
		if namesSymbol(symbol) {
			if err := s.ensureCatalogs(ctx); err != nil {
				return models.TriggersList{}, err
			}
		}
		resolvedSymbolID, err := ResolveOptionalSymbolID(s.catalogs, symbol, nil, "triggers.list")
		if err != nil {
			return models.TriggersList{}, err
		}
		req.SymbolId = resolvedSymbolID
	}
	for _, label := range status {
		st, err := decode.TriggerStatusFromLabel(label)
		if err != nil {
			return models.TriggersList{}, err
		}
		req.Status = append(req.Status, st)
	}
	scales, err := readQuantityScales(ctx, s.catalogs)
	if err != nil {
		return models.TriggersList{}, err
	}
	return UnaryAuthDecoded(ctx, s.transport, retryUnavailable(triggerReadRetry, s.client().ListTriggers), req, scaledRead(decode.TriggersListFromProto, s.readTriggersList, scales))
}

// Get reads one trigger. Like List, it retries a catching-up UNAVAILABLE
// with the same request for about 2 s, so a read after an answered Modify,
// Pause or Resume returns the trigger as changed. A trigger that has ended
// stays readable with no expiry; NOT_FOUND means the account has no trigger
// of that ID.
func (s *TriggersService) Get(ctx context.Context, account AccountScope, triggerID string, subAccountID *string) (*models.Trigger, error) {
	req := &triggersv1.GetTriggerRequest{}
	id, err := codecs.ParseFieldID(req, "trigger_id", triggerID, "trigger_id")
	if err != nil {
		return nil, err
	}
	req.TriggerId = id
	sub, err := s.scoped.ResolveSubAccountID(subAccountID, account)
	if err != nil {
		return nil, err
	}
	if parsed, err := codecs.ParseOptionalSubaccountID(sub); err != nil {
		return nil, err
	} else if parsed != nil {
		req.SubaccountId = parsed
	}
	scales, err := readQuantityScales(ctx, s.catalogs)
	if err != nil {
		return nil, err
	}
	decodeFn := echoed("GetTrigger", "trigger_id", codecs.PublicID(req, "trigger_id"), func(msg *triggersv1.GetTriggerResponse) (string, bool) {
		return codecs.PublicID(msg.GetTrigger(), "trigger_id"), msg.GetTrigger() != nil
	}, scaledRead(decode.GetTriggerFromProto, s.readTrigger, scales))
	return UnaryAuthDecoded(ctx, s.transport, retryUnavailable(triggerReadRetry, s.client().GetTrigger), req, decodeFn)
}

func (s *TriggersService) Create(ctx context.Context, account AccountScope, symbol, triggerType string, triggerPrice *models.PriceInput, side string, qty models.QtyInput, orderType string, limitPrice *models.PriceInput, triggerPriceSource, tif string, subAccountID *string, clientTriggerID *string, postOnly bool, opts codecs.CreateTriggerOptions) (models.TriggerMutationResult, error) {
	if err := s.ensureCatalogs(ctx); err != nil {
		return models.TriggerMutationResult{}, err
	}
	sub, err := s.scoped.resolveWriteSubAccountID(subAccountID, account)
	if err != nil {
		return models.TriggerMutationResult{}, err
	}
	// The API checks the trigger's shape and its schema, then authorizes
	// the sub-account, then looks up the pair: a mistake that needs no pair
	// (all but the quantity's scale) and then a sub-account of 0 are refused
	// before a symbol or scale the SDK can't resolve.
	//
	// With hydration on, the catalogs are loaded by now: an unknown symbol is
	// refused as unknown, not for its scale. Without it the scale comes first.
	beforeLookup := codecs.CreateTriggerRefusalBeforeLookup(symbol, triggerType, triggerPrice, side, qty, orderType, limitPrice, triggerPriceSource, tif, clientTriggerID, postOnly, opts)
	hydrated := s.catalogs != nil && s.catalogs.Hydration() != nil
	var symbolID uint32
	if hydrated {
		if symbolID, err = resolveTradedSymbolID(s.catalogs, &symbol, nil, "triggers.create"); err != nil {
			return models.TriggerMutationResult{}, firstRefusal(beforeLookup, zeroSubAccountRefusal(sub), err)
		}
	}
	scale, err := codecs.QuantityScaleForSymbol(s.catalogs, &symbol)
	if err != nil {
		return models.TriggerMutationResult{}, firstRefusal(beforeLookup, zeroSubAccountRefusal(sub), err)
	}
	if !hydrated {
		if symbolID, err = resolveTradedSymbolID(s.catalogs, &symbol, nil, "triggers.create"); err != nil {
			return models.TriggerMutationResult{}, firstRefusal(beforeLookup, zeroSubAccountRefusal(sub), err)
		}
	}
	req, err := codecs.CreateTriggerToProto(symbolID, symbol, triggerType, triggerPrice, side, qty, orderType, limitPrice, triggerPriceSource, tif, sub, clientTriggerID, postOnly, scale, opts)
	if err != nil {
		return models.TriggerMutationResult{}, err
	}
	return UnaryAuthDecoded(ctx, s.transport, s.client().CreateTrigger, req, decode.TriggerMutationFromProto)
}

// PreviewLadder shows, without sending anything, the orders a ladder created
// by Create with the same symbol, side, qty, postOnly and opts would place,
// lowest price first: each price and base quantity, split in whole lots as
// codecs.PreviewLadder describes. A ladder Create would refuse before sending
// is refused the same way here, and a level below the pair's minimums
// returns its ERROR_CODE_LADDER_LEVEL_REJECTED refusal with the levels.
func (s *TriggersService) PreviewLadder(ctx context.Context, symbol, side string, qty models.QtyInput, postOnly bool, opts codecs.CreateTriggerOptions) ([]codecs.LadderLevelPreview, error) {
	if err := s.ensureCatalogs(ctx); err != nil {
		return nil, err
	}
	symbolID, err := resolveTradedSymbolID(s.catalogs, &symbol, nil, "triggers.preview_ladder")
	if err != nil {
		return nil, err
	}
	scale, err := codecs.QuantityScaleForSymbol(s.catalogs, &symbol)
	if err != nil {
		return nil, err
	}
	pair, ok := s.catalogs.PairConstraintsForSymbolID(symbolID)
	if !ok {
		return nil, &sdkerrors.ValidationError{Msg: "no trading constraints are loaded for " + symbol}
	}
	req, err := codecs.CreateTriggerToProto(symbolID, symbol, "ladder", nil, side, qty, "", nil, "", "", nil, nil, postOnly, scale, opts)
	if err != nil {
		return nil, err
	}
	return codecs.PreviewLadder(pair, req.GetTrigger().GetQtyScaled(), req.GetTrigger().GetLadder())
}

// Cancel cancels a trigger. A trigger that has already ended (completed,
// canceled or failed) is refused with ERROR_CODE_TRIGGER_STATUS_INVALID for at
// least 60 seconds after it ended, a repeat of a cancel that succeeded
// included; errors.IsTriggerAlreadyEnded reports it, and it means "already
// done": read the trigger for how it ended. Later the same cancel may answer
// ERROR_CODE_TRIGGER_NOT_FOUND, which Get still resolves for a trigger that
// ended; treat it as done too for a trigger you know you created. Pause,
// Resume and Modify of an ended trigger, a ladder, TWAP or POV included, answer the
// same way. Trigger IDs are opaque, account-scoped public IDs: use one only as
// the API gave it, for the account that owns it.
//
// With models.DryRunOptions{DryRun: true}, the cancel is checked, not made:
// the result's DryRunResult says what it would do now.
func (s *TriggersService) Cancel(ctx context.Context, account AccountScope, triggerID string, subAccountID *string, opts ...models.DryRunOptions) (models.TriggerMutationResult, error) {
	dryRun, err := dryRunOption("triggers.cancel", opts)
	if err != nil {
		return models.TriggerMutationResult{}, err
	}
	id, err := triggerWriteID((*triggersv1.CancelTriggerRequest)(nil), triggerID)
	if err != nil {
		return models.TriggerMutationResult{}, err
	}
	req := &triggersv1.CancelTriggerRequest{TriggerId: id}
	req.DryRun = dryRun
	sub, err := s.scoped.ResolveSubAccountID(subAccountID, account)
	if err != nil {
		return models.TriggerMutationResult{}, err
	}
	if parsed, err := codecs.ParseOptionalSubaccountID(sub); err != nil {
		return models.TriggerMutationResult{}, err
	} else if parsed != nil {
		req.SubaccountId = parsed
	}
	result, err := UnaryAuthDecoded(ctx, s.transport, s.client().CancelTrigger, req, decode.TriggerMutationFromCancel)
	if err == nil {
		err = dryRunAnswered("CancelTrigger", dryRun, result.DryRunResult)
	}
	return result, err
}

// CreateOco creates a one-cancels-the-other order list: a take-profit and a
// stop-loss over a quantity the account already holds, reserved once for both
// legs. When one leg's order trades the whole quantity, the other is
// canceled; a partly filled order's rest stays protected by the other leg.
// Cancel All Orders and the dead-man switch do not cancel OCOs; an OCO leg's
// working order they cancel cancels the OCO.
//
// The result names the OCO's OrderListID, which both legs carry as
// Trigger.OrderListID, and each leg's trigger ID. A create whose outcome is
// unknown can be sent again with the same in.ClientListID and intent: it
// returns the same OCO (see models.CreateOcoInput).
func (s *TriggersService) CreateOco(ctx context.Context, account AccountScope, in models.CreateOcoInput, subAccountID *string) (models.CreateOcoResult, error) {
	if err := s.ensureCatalogs(ctx); err != nil {
		return models.CreateOcoResult{}, err
	}
	sub, err := s.scoped.resolveWriteSubAccountID(subAccountID, account)
	if err != nil {
		return models.CreateOcoResult{}, err
	}
	// The API checks the OCO's schema, then authorizes the sub-account,
	// then looks up the pair: a mistake that needs no pair (all but the
	// quantity's scale) and then a sub-account of 0 are refused before a
	// symbol or scale the SDK can't resolve.
	//
	// As in Create: with hydration on, an unknown symbol is refused as
	// unknown, not for its scale.
	beforeLookup := codecs.CreateOcoRefusalBeforeLookup(in)
	hydrated := s.catalogs != nil && s.catalogs.Hydration() != nil
	var symbolID uint32
	if hydrated {
		if symbolID, err = resolveTradedSymbolID(s.catalogs, &in.Symbol, nil, "triggers.create_oco"); err != nil {
			return models.CreateOcoResult{}, firstRefusal(beforeLookup, zeroSubAccountRefusal(sub), err)
		}
	}
	scale, err := codecs.QuantityScaleForSymbol(s.catalogs, &in.Symbol)
	if err != nil {
		return models.CreateOcoResult{}, firstRefusal(beforeLookup, zeroSubAccountRefusal(sub), err)
	}
	if !hydrated {
		if symbolID, err = resolveTradedSymbolID(s.catalogs, &in.Symbol, nil, "triggers.create_oco"); err != nil {
			return models.CreateOcoResult{}, firstRefusal(beforeLookup, zeroSubAccountRefusal(sub), err)
		}
	}
	req, err := codecs.CreateOcoToProto(symbolID, in, sub, scale)
	if err != nil {
		return models.CreateOcoResult{}, err
	}
	return UnaryAuthDecoded(ctx, s.transport, s.client().CreateOco, req, decode.CreateOcoFromProto)
}

// CancelOco cancels an OCO by the OrderListID CreateOco returned: both legs
// end canceled and the reserved quantity is released. Canceling either leg
// with Cancel does the same. An ID that is not an OCO of the account, such as
// a trigger ID or a leg's ID, is refused with TRIGGER_NOT_FOUND and nothing
// is canceled. An OCO that has already ended is refused with
// ERROR_CODE_TRIGGER_STATUS_INVALID (errors.IsTriggerAlreadyEnded).
//
// The list ID is an opaque public ID of the account or sub-account, the same
// on both legs (Trigger.OrderListID) and in every read. A live OCO's list ID
// changed once when the API moved to these IDs: before canceling by a saved
// one, read either leg with Get, or List with the OCO's ClientListID, and pass
// the leg's current OrderListID; an old ID answers TRIGGER_NOT_FOUND and leaves
// the legs live.
//
// With models.DryRunOptions{DryRun: true}, the cancel is checked, not made:
// the result's DryRunResult says what it would do now.
func (s *TriggersService) CancelOco(ctx context.Context, account AccountScope, orderListID string, subAccountID *string, opts ...models.DryRunOptions) (models.CancelOcoResult, error) {
	dryRun, err := dryRunOption("triggers.cancel_oco", opts)
	if err != nil {
		return models.CancelOcoResult{}, err
	}
	id, err := codecs.ParseFieldID((*triggersv1.CancelOcoRequest)(nil), "order_list_id", orderListID, "order_list_id")
	if err != nil {
		return models.CancelOcoResult{}, err
	}
	if id == 0 {
		return models.CancelOcoResult{}, &sdkerrors.ValidationError{Msg: "order_list_id must be a non-zero OCO ID"}
	}
	req := &triggersv1.CancelOcoRequest{OrderListId: id, DryRun: dryRun}
	sub, err := s.scoped.ResolveSubAccountID(subAccountID, account)
	if err != nil {
		return models.CancelOcoResult{}, err
	}
	if req.SubaccountId, err = codecs.ParseOptionalSubaccountID(sub); err != nil {
		return models.CancelOcoResult{}, err
	}
	result, err := UnaryAuthDecoded(ctx, s.transport, s.client().CancelOco, req, decode.CancelOcoFromProto)
	if err == nil {
		err = dryRunAnswered("CancelOco", dryRun, result.DryRunResult)
	}
	return result, err
}

// BatchCancel cancels 1 to codecs.MaxBatchCancelTriggers distinct triggers
// in one request, each as Cancel cancels it: a TWAP's or ladder's open child
// orders are canceled with it. Results come back per trigger, in request
// order (see models.BatchCancelTriggersResultItem). Each trigger counts one
// against the account's cancel rate limit, as a Cancel does.
//
// requestID identifies the request for 90 seconds from the first attempt; one
// is generated when it is nil or empty. Within that time a request whose
// outcome is unknown can be sent again unchanged, with the same requestID and
// trigger IDs: it returns the original results and cancels nothing again.
// After that a repeat is a new request. The same requestID with other
// trigger IDs rejects every item with CONFLICT_IDEMPOTENCY_KEY_REUSE.
//
// A reply without exactly one result per trigger is a
// *errors.ResponseContractError: triggers may have been canceled, so read them
// back.
func (s *TriggersService) BatchCancel(ctx context.Context, account AccountScope, triggerIDs []string, subAccountID *string, requestID *string) (models.BatchCancelTriggersResult, error) {
	// The codec checks the sub-account ID, refusing one that decodes to 0
	// with ERROR_CODE_INVALID_ARGUMENT.
	sub, err := scopedSubAccountID(account, subAccountID, s.scoped.DefaultSubAccountID)
	if err != nil {
		return models.BatchCancelTriggersResult{}, err
	}
	req, err := codecs.BatchCancelTriggersToProto(triggerIDs, sub, requestID)
	if err != nil {
		return models.BatchCancelTriggersResult{}, err
	}
	return UnaryAuthDecoded(ctx, s.transport, s.client().BatchCancelTriggers, req, func(msg *triggersv1.BatchCancelTriggersResponse) (models.BatchCancelTriggersResult, error) {
		if err := batchResultCount("BatchCancelTriggers", len(triggerIDs), len(msg.GetResults())); err != nil {
			return models.BatchCancelTriggersResult{}, err
		}
		return decode.BatchCancelTriggersFromProto(msg)
	})
}

// CancelAllTriggersParams selects the triggers Triggers.CancelAll cancels.
// Every filter is optional; together they narrow the match.
type CancelAllTriggersParams struct {
	SubAccountID *string
	// Symbol, Symbols or SymbolIDs (at most one of them) select the pairs,
	// at most codecs.MaxCancelAllTriggerSymbols; none matches every pair. A
	// supplied symbol must name a pair: a blank Symbol, or a blank entry in
	// Symbols, is refused rather than read as every pair. Leave Symbol nil
	// and Symbols empty to cancel on every pair.
	Symbol    *string
	Symbols   []string
	SymbolIDs []uint32
	// Side ("buy" or "sell") matches triggers whose orders trade on that
	// side: a sell stop-loss matches "sell". Nil matches both sides.
	Side *string
	// TriggerTypes lists up to codecs.MaxCancelAllTriggerTypes types
	// (stop_loss, take_profit, trailing_stop, twap, ladder, pov), as List reports
	// them; empty matches every type.
	TriggerTypes []string
	// DryRun counts the matching triggers without canceling any.
	DryRun bool
	// RequestID is the idempotency key, 1 to 64 characters of
	// [A-Za-z0-9._:/-], sent exactly as given: an empty, padded or otherwise
	// malformed one is refused, never trimmed or replaced. Generate it once
	// per user action and keep it: a retry needs the same key and criteria.
	// When nil a key is generated, but it is not returned, so such a request
	// cannot be retried safely; supply your own whenever a retry may follow.
	RequestID *string
}

// CancelAll cancels, in one request, every trigger of the account that
// matches params, and no order (CancelAllTriggers). What it cancels is fixed
// when its request ID is first accepted: triggers created later keep
// running. Each matching trigger ends canceled with cancel reason
// "cancel_all" and releases its reserved funds, and none places an order
// after the response. A TWAP's working slice, a ladder's open levels and an
// attached leg's working exit are canceled with their trigger; an order a
// stop already placed stays open. An order's attached take-profit, stop-loss
// and trailing legs end together, as do an OCO's two legs: when one matches,
// all are canceled and counted.
//
// The result lists no trigger IDs: read the triggers again afterwards. Every
// request counts 10 units of the cancel rate limit, a dry run and a retry
// included. A retry with the same RequestID and criteria within two minutes
// returns the original count and cancels nothing again; the same RequestID
// with other criteria is refused with CONFLICT_IDEMPOTENCY_KEY_REUSE. After
// an unknown outcome, retry with the same RequestID, so supply one. Request IDs are a
// separate key space from Orders.CancelAll.
//
// A RequestID that is not 1 to 64 characters of [A-Za-z0-9._:/-] exactly as
// given is refused before sending. Given with symbol names, it is refused
// once they are resolved, after the catalog wait, so that a symbol the
// catalogs don't list or more than 100 pairs is refused with its own code,
// as the API checks symbol_ids first; it is refused at once if the catalogs
// fail to load.
func (s *TriggersService) CancelAll(ctx context.Context, account AccountScope, params CancelAllTriggersParams) (models.CancelAllTriggersResult, error) {
	// A blank symbol filter would resolve to no pair and so match every pair.
	if params.Symbol != nil && strings.TrimSpace(*params.Symbol) == "" {
		return models.CancelAllTriggersResult{}, &sdkerrors.ValidationError{Msg: "triggers.cancel_all symbol must not be blank; leave it nil to match every pair"}
	}
	for i, symbol := range params.Symbols {
		if strings.TrimSpace(symbol) == "" {
			return models.CancelAllTriggersResult{}, &sdkerrors.ValidationError{Msg: fmt.Sprintf("triggers.cancel_all symbols[%d] must not be blank; leave symbols empty to match every pair", i)}
		}
	}
	// A supplied request ID is sent as given or refused, before any request:
	// a trimmed or generated one would turn a retry into a new cancel. The
	// API validates request_id (field 5) after symbol_ids and side (fields 2
	// and 3): its refusal is found now, so that a failed or pending catalog
	// load never hides it, and returned after theirs.
	var requestIDRefusal error
	if params.RequestID != nil {
		if _, err := codecs.ExactRequestID(*params.RequestID); err != nil {
			requestIDRefusal = localrefusal.RequestID(err, *params.RequestID)
		}
	}
	sub, err := s.scoped.resolveWriteSubAccountID(params.SubAccountID, account)
	if err != nil {
		return models.CancelAllTriggersResult{}, err
	}
	if namesSymbol(params.Symbol, params.Symbols...) {
		// The request ID and a sub-account of 0, which the API checks after
		// the pairs, are refused once they are resolved, or here.
		if err := s.ensureCatalogs(ctx); err != nil {
			return models.CancelAllTriggersResult{}, firstRefusal(requestIDRefusal, zeroSubAccountRefusal(sub), err)
		}
	}
	symbolIDs, err := ResolveCancelAllSymbolIDs(s.catalogs, params.Symbol, params.Symbols, params.SymbolIDs, "triggers.cancel_all")
	if err != nil {
		return models.CancelAllTriggersResult{}, err
	}
	// The codec refuses the request ID in its place among the fields.
	req, err := codecs.CancelAllTriggersToProto(sub, symbolIDs, params.Side, params.TriggerTypes, params.DryRun, params.RequestID)
	if err != nil {
		return models.CancelAllTriggersResult{}, err
	}
	return UnaryAuthDecoded(ctx, s.transport, s.client().CancelAllTriggers, req, decode.CancelAllTriggersFromProto)
}

// triggerWriteID decodes the trigger ID of a trigger write (cancel, pause,
// resume) as codecs.ParseFieldID does. One that decodes to 0 is refused as the API
// refuses it, with ERROR_CODE_VALIDATION_ERROR naming trigger_id and the rule
// ID fixed64.gt.
func triggerWriteID(req proto.Message, triggerID string) (uint64, error) {
	id, err := codecs.ParseFieldID(req, "trigger_id", triggerID, "trigger_id")
	if err != nil {
		return 0, localrefusal.ZeroID(err, "trigger_id", "fixed64.gt")
	}
	return id, nil
}

// Pause pauses a trigger. An ended trigger is refused with
// ERROR_CODE_TRIGGER_STATUS_INVALID (errors.IsTriggerAlreadyEnded), as for
// Cancel.
//
// With models.DryRunOptions{DryRun: true}, the pause is checked, not made:
// the result's DryRunResult says what it would do now.
func (s *TriggersService) Pause(ctx context.Context, account AccountScope, triggerID string, subAccountID *string, opts ...models.DryRunOptions) (models.TriggerMutationResult, error) {
	dryRun, err := dryRunOption("triggers.pause", opts)
	if err != nil {
		return models.TriggerMutationResult{}, err
	}
	id, err := triggerWriteID((*triggersv1.PauseTriggerRequest)(nil), triggerID)
	if err != nil {
		return models.TriggerMutationResult{}, err
	}
	req := &triggersv1.PauseTriggerRequest{TriggerId: id}
	req.DryRun = dryRun
	sub, err := s.scoped.ResolveSubAccountID(subAccountID, account)
	if err != nil {
		return models.TriggerMutationResult{}, err
	}
	if parsed, err := codecs.ParseOptionalSubaccountID(sub); err != nil {
		return models.TriggerMutationResult{}, err
	} else if parsed != nil {
		req.SubaccountId = parsed
	}
	result, err := UnaryAuthDecoded(ctx, s.transport, s.client().PauseTrigger, req, decode.TriggerMutationFromPause)
	if err == nil {
		err = dryRunAnswered("PauseTrigger", dryRun, result.DryRunResult)
	}
	return result, err
}

// Resume resumes a paused trigger; an ended one is refused with
// ERROR_CODE_TRIGGER_STATUS_INVALID, as for Cancel. Read the status a resume
// leaves from the result's Status rather than assume "armed": a standalone
// stop-loss or take-profit resumes "armed"; a trailing stop "armed", or
// "created" while its activation price has not activated it; an attached leg
// "running" once its parent order has a settled fill, else "created"; an OCO
// leg "running". A TWAP, ladder or POV cannot be paused or resumed. symbol and symbolID are optional: omitted,
// the request targets the trigger's own market; when set, it must be that
// market. An API key limited to specific markets must pass one.
//
// The trigger is checked at once: when the latest price has already passed
// its trigger price, it places its order immediately. A standalone stop-loss,
// take-profit or trailing stop is refused on a market that would refuse
// creating it now, with the code a create gets there, such as
// ERROR_CODE_MARKET_HALTED, and stays paused. When the answer to a resume is
// lost and it is sent again, ERROR_CODE_TRIGGER_STATUS_INVALID can mean the
// trigger has already placed its order: read the trigger before acting on it.
//
// With models.DryRunOptions{DryRun: true}, the resume is checked, not made:
// the result's DryRunResult says what it would do now, and names the trigger
// price and self-trade prevention mode the trigger resumes with.
func (s *TriggersService) Resume(ctx context.Context, account AccountScope, triggerID string, subAccountID, symbol *string, symbolID *uint32, opts ...models.DryRunOptions) (models.TriggerMutationResult, error) {
	dryRun, err := dryRunOption("triggers.resume", opts)
	if err != nil {
		return models.TriggerMutationResult{}, err
	}
	id, err := triggerWriteID((*triggersv1.ResumeTriggerRequest)(nil), triggerID)
	if err != nil {
		return models.TriggerMutationResult{}, err
	}
	if namesSymbol(symbol) {
		if err := s.ensureCatalogs(ctx); err != nil {
			return models.TriggerMutationResult{}, err
		}
	}
	resolvedSymbolID, err := ResolveOptionalSymbolID(s.catalogs, symbol, symbolID, "triggers.resume")
	if err != nil {
		return models.TriggerMutationResult{}, err
	}
	req := &triggersv1.ResumeTriggerRequest{TriggerId: id, SymbolId: resolvedSymbolID, DryRun: dryRun}
	sub, err := s.scoped.ResolveSubAccountID(subAccountID, account)
	if err != nil {
		return models.TriggerMutationResult{}, err
	}
	if parsed, err := codecs.ParseOptionalSubaccountID(sub); err != nil {
		return models.TriggerMutationResult{}, err
	} else if parsed != nil {
		req.SubaccountId = parsed
	}
	result, err := UnaryAuthDecoded(ctx, s.transport, s.client().ResumeTrigger, req, decode.TriggerMutationFromResume)
	if err == nil {
		err = dryRunAnswered("ResumeTrigger", dryRun, result.DryRunResult)
	}
	return result, err
}

// Modify patches a trigger. An ended trigger is refused with
// ERROR_CODE_TRIGGER_STATUS_INVALID, as for Cancel; a running ladder, TWAP or
// POV, which supports only cancel, with ERROR_CODE_TRIGGER_NOT_MODIFIABLE. symbol
// and symbolID are optional, as for Resume.
// When either is given, a price bound to another market is refused.
// opts.DryRun checks the patch without making it: the result's DryRunResult
// says what it would do now.
func (s *TriggersService) Modify(ctx context.Context, account AccountScope, triggerID string, subAccountID, symbol *string, symbolID *uint32, opts codecs.ModifyTriggerOptions) (models.TriggerMutationResult, error) {
	sub, err := s.scoped.resolveWriteSubAccountID(subAccountID, account)
	if err != nil {
		return models.TriggerMutationResult{}, err
	}
	// The API authorizes the sub-account before it looks up the pair: a
	// sub-account of 0 is refused before a symbol or scale it can't resolve.
	if namesSymbol(symbol) {
		if err := s.ensureCatalogs(ctx); err != nil {
			return models.TriggerMutationResult{}, firstRefusal(zeroSubAccountRefusal(sub), err)
		}
	}
	resolvedSymbolID, err := ResolveOptionalSymbolID(s.catalogs, symbol, symbolID, "triggers.modify")
	if err != nil {
		return models.TriggerMutationResult{}, firstRefusal(zeroSubAccountRefusal(sub), err)
	}
	// A bound price is checked against the named market; one that can't be
	// named can't be checked, so the price is refused.
	market := ""
	if bound := boundPriceSymbol(opts.TriggerPrice, opts.ActivationPrice); resolvedSymbolID != 0 && bound != "" {
		if s.catalogs != nil {
			if err := s.ensureCatalogs(ctx); err != nil {
				return models.TriggerMutationResult{}, firstRefusal(zeroSubAccountRefusal(sub), err)
			}
			if canonical := s.catalogs.SymbolForSymbolID(resolvedSymbolID); canonical != nil {
				market = *canonical
			}
		}
		if market == "" {
			return models.TriggerMutationResult{}, firstRefusal(zeroSubAccountRefusal(sub), &sdkerrors.ValidationError{Msg: fmt.Sprintf(
				"triggers.modify cannot check a price bound to %s against symbol_id %d: the market is not in the catalogs; hydrate catalogs or pass an unbound price",
				bound, resolvedSymbolID,
			)})
		}
	}
	req, err := codecs.ModifyTriggerToProto(triggerID, resolvedSymbolID, market, sub, opts)
	if err != nil {
		return models.TriggerMutationResult{}, err
	}
	result, err := UnaryAuthDecoded(ctx, s.transport, s.client().ModifyTrigger, req, decode.TriggerMutationFromModify)
	if err == nil {
		err = dryRunAnswered("ModifyTrigger", opts.DryRun, result.DryRunResult)
	}
	return result, err
}

// ListEvents lists a trigger's events, newest first. eventType (fired,
// canceled, updated, failed, activated, armed or fire_refused) filters them;
// nil lists every type. A supplied eventType that names none, "" included,
// is refused with *errors.ValidationError before sending. limit is the page
// size, 1 to 1000; 0 uses the server's default of 100, and a larger one is
// refused before sending.
func (s *TriggersService) ListEvents(ctx context.Context, account AccountScope, triggerID string, subAccountID *string, limit int, eventType *string, pageToken *string) (models.TriggerEventsList, error) {
	id, err := codecs.ParseFieldID((*triggersv1.ListTriggerEventsRequest)(nil), "trigger_id", triggerID, "trigger_id")
	if err != nil {
		return models.TriggerEventsList{}, err
	}
	parsedLimit, err := PaginationLimit(limit, "limit")
	if err != nil {
		return models.TriggerEventsList{}, err
	}
	req := &triggersv1.ListTriggerEventsRequest{TriggerId: id, Limit: parsedLimit}
	if err := codecs.CheckPageLimit(req); err != nil {
		return models.TriggerEventsList{}, err
	}
	sub, err := s.scoped.ResolveSubAccountID(subAccountID, account)
	if err != nil {
		return models.TriggerEventsList{}, err
	}
	if parsed, err := codecs.ParseOptionalSubaccountID(sub); err != nil {
		return models.TriggerEventsList{}, err
	} else if parsed != nil {
		req.SubaccountId = parsed
	}
	if eventType != nil {
		parsed, err := decode.TriggerEventTypeFromLabel(*eventType)
		if err != nil {
			return models.TriggerEventsList{}, err
		}
		req.EventType = parsed
	}
	if pageToken != nil && *pageToken != "" {
		req.PageToken = *pageToken
	}
	return UnaryAuthDecoded(ctx, s.transport, retryUnavailable(triggerReadRetry, s.client().ListTriggerEvents), req, decode.TriggerEventsListFromProto)
}

func (s *TriggersService) Subscribe(ctx context.Context, accountID any) (*realtime.Subscription[realtime.Event[models.Trigger]], error) {
	return SubscribeAccountProto(ctx, s.realtime, "private:spot:triggers:{account_id}:proto", accountID, s.defaultAccountID, s.decodeStreamTrigger)
}

// decodeStreamTrigger decodes one trigger stream publication with the
// catalogs loaded when it arrives.
func (s *TriggersService) decodeStreamTrigger(payload []byte) (models.Trigger, error) {
	trigger, err := decode.TriggerFromBytes(payload)
	return s.nameTrigger(decode.ScaleTrigger(trigger, streamQuantityScales(s.catalogs))), err
}

// applyListTriggersOptions sets ListTriggers' trigger type and parent order
// filters.
func applyListTriggersOptions(req *triggersv1.ListTriggersRequest, opts models.ListTriggersOptions) error {
	if opts.TriggerType != "" {
		triggerType, err := codecs.TriggerTypeFromLabel(opts.TriggerType)
		if err != nil {
			return err
		}
		req.TriggerType = triggerType
	}
	if opts.ParentOrderID != nil {
		id, err := codecs.ParseFieldID(req, "parent_order_id", *opts.ParentOrderID, "parent_order_id")
		if err != nil {
			return err
		}
		if id == 0 {
			return &sdkerrors.ValidationError{Msg: "parent_order_id must be a non-zero order ID"}
		}
		req.ParentOrderId = &id
	}
	if opts.OrderListID != nil {
		id, err := codecs.ParseFieldID(req, "order_list_id", *opts.OrderListID, "order_list_id")
		if err != nil {
			return err
		}
		if id == 0 {
			return &sdkerrors.ValidationError{Msg: "order_list_id must be a non-zero OCO ID"}
		}
		req.OrderListId = &id
	}
	if opts.ClientListID != nil {
		id, err := codecs.ValidateClientListID(*opts.ClientListID)
		if err != nil {
			return codecs.ClientListIDRefusal(err, req, "client_list_id", *opts.ClientListID)
		}
		req.ClientListId = &id
	}
	if opts.ClientTriggerID != nil {
		id, err := codecs.ValidateClientTriggerID(*opts.ClientTriggerID)
		if err != nil {
			return err
		}
		req.ClientTriggerId = &id
	}
	return nil
}

// nameTrigger sets a trigger's Symbol from the loaded catalogs; it stays
// empty when they do not know the pair.
func (s *TriggersService) nameTrigger(trigger models.Trigger) models.Trigger {
	if trigger.Symbol == "" && s.catalogs != nil {
		if symbol := s.catalogs.SymbolForSymbolID(trigger.SymbolID); symbol != nil {
			trigger.Symbol = *symbol
		}
	}
	return trigger
}

func (s *TriggersService) SubscribeEvents(ctx context.Context, accountID any) (*realtime.Subscription[realtime.Event[models.TriggerEvent]], error) {
	return SubscribeAccountProtoBatch(ctx, s.realtime, "private:spot:triggers:events:{account_id}:proto", accountID, s.defaultAccountID, decode.TriggerEventBatchFromBytes)
}

// boundPriceSymbol returns the market the first bound price is bound to, or
// "" when no price carries a market binding.
func boundPriceSymbol(prices ...*models.PriceInput) string {
	for _, price := range prices {
		if price == nil {
			continue
		}
		if ticks, ok := price.TicksValue(); ok && ticks.Symbol() != "" {
			return ticks.Symbol()
		}
	}
	return ""
}

// readTriggersList attaches the pair's base quantity scale and name to each
// trigger.
func (s *TriggersService) readTriggersList(list models.TriggersList, scales decode.BaseQuantityScales) models.TriggersList {
	for i := range list.Triggers {
		list.Triggers[i] = s.nameTrigger(decode.ScaleTrigger(list.Triggers[i], scales))
	}
	return list
}

// readTrigger attaches the pair's base quantity scale and name to a trigger
// read.
func (s *TriggersService) readTrigger(trigger *models.Trigger, scales decode.BaseQuantityScales) *models.Trigger {
	if trigger == nil {
		return nil
	}
	read := s.nameTrigger(decode.ScaleTrigger(*trigger, scales))
	return &read
}
