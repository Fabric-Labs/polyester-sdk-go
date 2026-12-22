package services

import (
	"context"
	"fmt"
	"iter"
	"strings"
	"time"

	"github.com/Fabric-Labs/polyester-sdk-go/codecs"
	"github.com/Fabric-Labs/polyester-sdk-go/codecs/decode"
	"github.com/Fabric-Labs/polyester-sdk-go/errors"
	lifecyclev1 "github.com/Fabric-Labs/polyester-sdk-go/gen/chain/lifecycle/v1"
	"github.com/Fabric-Labs/polyester-sdk-go/gen/chain/lifecycle/v1/chainlifecyclev1connect"
	"github.com/Fabric-Labs/polyester-sdk-go/models"
	"github.com/Fabric-Labs/polyester-sdk-go/realtime"
	"github.com/Fabric-Labs/polyester-sdk-go/transport"
)

type LifecycleService struct {
	transport *transport.Factory
	realtime  RealtimeClient
	scoped    ScopedSubAccount
}

// NewLifecycleService builds the lifecycle service. defaultSubAccountID is the
// sub-account ListAccountFlows and GetAccountFlow read when a call selects
// none, as for the other account reads.
func NewLifecycleService(factory *transport.Factory, realtime RealtimeClient, defaultSubAccountID *string) *LifecycleService {
	return &LifecycleService{transport: factory, realtime: realtime, scoped: ScopedSubAccount{DefaultSubAccountID: defaultSubAccountID}}
}

func (s *LifecycleService) client() chainlifecyclev1connect.LifecycleReadServiceClient {
	return chainlifecyclev1connect.NewLifecycleReadServiceClient(s.transport.HTTP, s.transport.Config.APIURL, s.transport.ConnectOptions(false)...)
}

func (s *LifecycleService) signedClient() chainlifecyclev1connect.LifecycleReadServiceClient {
	return chainlifecyclev1connect.NewLifecycleReadServiceClient(s.transport.HTTP, s.transport.Config.APIURL, s.transport.ConnectOptions(true)...)
}

// ListFlowsParams selects a page of lifecycle flows for ListFlowsWith.
type ListFlowsParams struct {
	// Limit is the page size; 0 uses 50.
	Limit int
	// PageToken continues from a previous page's NextPageToken. A token is
	// bound to the request it was returned for: send it with the same
	// account, participation, filters, scope and order; only Limit may
	// change.
	PageToken *string
	// Scope is "all", "open_only" or "terminal_only"; nil lists all.
	Scope *string
	// SmartAccountAddress selects one account by its Polyester Chain smart
	// account address, its public identity. Without it, the list covers every
	// account. To list the caller's own flows, including those no chain
	// transaction started, use ListAccountFlows.
	SmartAccountAddress *string
	// Participation narrows a list that selects an account: "owner" for the
	// flows it owns, "recipient" for the transfers other accounts sent to it.
	// nil or "" returns both. The server refuses it without an account.
	Participation *string
	// FlowKinds and FlowStates keep the flows of any of these kinds and any
	// of these states, as for ListAccountFlowsParams.
	FlowKinds  []string
	FlowStates []string
	// TxRef, PolyesterChainIDs, ZippedAssetIDs and UnifiedAssetIDs keep the
	// flows of this transaction and of these IDs, and OrderBy names the
	// timestamp that orders and pages the list, as for
	// ListAccountFlowsParams, and are refused before sending as there.
	TxRef             *string
	PolyesterChainIDs []uint32
	ZippedAssetIDs    []uint32
	UnifiedAssetIDs   []uint32
	OrderBy           *string
	// StartTime and EndTime bound the list on the timestamp OrderBy names,
	// both inclusive, to the millisecond. Every filter reads within them. A
	// zero EndTime is now on the server's clock. A zero StartTime sets no
	// lower bound in last-activity order, the default: the list covers the
	// whole flow history up to the end, and NextPageToken leads through all
	// of it. In started-at order a zero StartTime is the 7 days before the
	// end. A set StartTime limits the window to at most 31 days
	// (codecs.FlowListMaxRange) in either order. A longer window, or an
	// EndTime before the StartTime, is refused before sending when both are
	// set. The server refuses a StartTime alone more than 31 days before its
	// clock with ERROR_CODE_TIME_RANGE_TOO_LONG.
	StartTime time.Time
	EndTime   time.Time
	// Reversed lists oldest first.
	Reversed bool
}

// ListFlows lists lifecycle flows a chain transaction started, newest first
// unless reversed. It is public: a flow settled without a chain transaction,
// such as a transfer between Trading accounts, is not listed. A list that
// selects a smart account includes the transfers it received as well as the
// flows it owns; each row's Participation says which. Use ListFlowsWith to
// narrow it to one side, and ListAccountFlows for the caller's own flows.
func (s *LifecycleService) ListFlows(ctx context.Context, limit int, pageToken *string, scope *string, smartAccountAddress *string, reversed bool) (models.LifecycleFlowsList, error) {
	return s.ListFlowsWith(ctx, ListFlowsParams{
		Limit:               limit,
		PageToken:           pageToken,
		Scope:               scope,
		SmartAccountAddress: smartAccountAddress,
		Reversed:            reversed,
	})
}

// ListFlowsWith lists lifecycle flows selected by params.
func (s *LifecycleService) ListFlowsWith(ctx context.Context, params ListFlowsParams) (models.LifecycleFlowsList, error) {
	parsedLimit, err := PaginationLimitOrDefault(params.Limit, 50, "limit")
	if err != nil {
		return models.LifecycleFlowsList{}, err
	}
	req := &lifecyclev1.ListFlowsRequest{Limit: parsedLimit}
	if err := codecs.CheckPageLimit(req); err != nil {
		return models.LifecycleFlowsList{}, err
	}
	if req.Participation, err = flowParticipationParam(params.Participation); err != nil {
		return models.LifecycleFlowsList{}, err
	}
	req.Sort = flowSort(params.Reversed)
	if params.PageToken != nil {
		req.PageToken = *params.PageToken
	}
	if req.Scope, err = flowListScope(params.Scope); err != nil {
		return models.LifecycleFlowsList{}, err
	}
	if req.FlowKinds, req.FlowStates, err = flowKindsAndStates(params.FlowKinds, params.FlowStates); err != nil {
		return models.LifecycleFlowsList{}, err
	}
	if req.StartMs, req.EndMs, err = flowWindow(params.StartTime, params.EndTime); err != nil {
		return models.LifecycleFlowsList{}, err
	}
	filters, err := readFlowFilters(params.OrderBy, params.TxRef, params.PolyesterChainIDs, params.ZippedAssetIDs, params.UnifiedAssetIDs)
	if err != nil {
		return models.LifecycleFlowsList{}, err
	}
	req.OrderBy, req.TxRef = filters.orderBy, filters.txRef
	req.PolyesterChainIds, req.ZippedAssetIds, req.UnifiedAssetIds = filters.polyesterChainIDs, filters.zippedAssetIDs, filters.unifiedAssetIDs
	if params.SmartAccountAddress != nil {
		req.AccountSelector = &lifecyclev1.ListFlowsRequest_SmartAccountAddress{SmartAccountAddress: *params.SmartAccountAddress}
	}
	return UnaryPublicDecoded(ctx, s.transport, s.client().ListFlows, req, decode.FlowsListFromProto)
}

// ListAccountFlowsParams selects a page of the caller's own flows for
// ListAccountFlows.
type ListAccountFlowsParams struct {
	// Account and SubAccountID select the account as for Transfers.List: pass
	// one or neither. With neither, the client's DefaultSubAccountID is used,
	// and without one the account the credentials authenticate (a
	// sub-account-scoped key's own sub-account).
	Account      AccountScope
	SubAccountID *string
	// Limit is the page size; 0 uses 50. At most
	// codecs.ListAccountFlowsLimitMax.
	Limit int
	// PageToken continues from a previous page's NextPageToken. A token is
	// bound to the account and the request it was returned for: send it with
	// the same account, participation, scope and order; only Limit may change.
	PageToken *string
	// Scope is "all", "open_only" or "terminal_only"; nil lists all.
	Scope *string
	// Participation is "owner" for the flows the account owns, "recipient"
	// for the transfers other accounts sent to it; nil or "" returns both.
	Participation *string
	// FlowKinds keeps the flows of any of these kinds: "deposit", "withdraw"
	// or "transfer". FlowStates keeps the flows in any of these states:
	// "pending_source", "pending_polyester_chain", "pending_ledger",
	// "completed", "failed" or "dropped". A flow must match both, the scope
	// and every other filter, so an "open_only" list of "failed" flows is
	// empty. Each takes labels in any case, with or without their KIND_ or
	// STATE_ prefix, and at most codecs.ListFlowsFilterValuesMax entries;
	// order and repeats do not matter. Empty keeps every kind, and every
	// state the scope allows. A blank or unknown label is refused before
	// sending.
	FlowKinds  []string
	FlowStates []string
	// TxRef keeps the flows whose source or latest activity transaction is
	// this transaction identifier, on any supported chain; nil or "" keeps
	// every flow.
	TxRef *string
	// PolyesterChainIDs, ZippedAssetIDs and UnifiedAssetIDs keep the flows of
	// these Polyester Chain IDs, chain asset mapping IDs and unified asset IDs:
	// each at most codecs.ListAccountFlowsFilterIDsMax unique positive IDs;
	// empty keeps every one.
	PolyesterChainIDs []uint32
	ZippedAssetIDs    []uint32
	UnifiedAssetIDs   []uint32
	// OrderBy is the timestamp that orders and pages the list:
	// "last_activity" (the default) or "started_at".
	OrderBy *string
	// StartTime and EndTime bound the list on the timestamp OrderBy names,
	// both inclusive, to the millisecond. Every filter reads within them. A
	// zero EndTime is now on the server's clock. A zero StartTime sets no
	// lower bound in last-activity order, the default: the list covers the
	// whole flow history up to the end, and NextPageToken leads through all
	// of it. In started-at order a zero StartTime is the 7 days before the
	// end. A set StartTime limits the window to at most 31 days
	// (codecs.FlowListMaxRange) in either order. A longer window, or an
	// EndTime before the StartTime, is refused before sending when both are
	// set. The server refuses a StartTime alone more than 31 days before its
	// clock with ERROR_CODE_TIME_RANGE_TOO_LONG.
	StartTime time.Time
	EndTime   time.Time
	// Reversed lists oldest first.
	Reversed bool
}

// ListAccountFlows lists the selected account's own lifecycle flows, newest
// first unless reversed: the flows it owns and the transfers it receives,
// including those no chain transaction started, such as a transfer between
// Trading accounts or a Trading withdrawal not yet sent to a chain. Each row's
// Participation says whether the account owns or receives it. The call is
// signed; an API key needs READ_FUNDING_FLOWS on its policy.
func (s *LifecycleService) ListAccountFlows(ctx context.Context, params ListAccountFlowsParams) (models.LifecycleFlowsList, error) {
	req, err := s.accountFlowsRequest(params)
	if err != nil {
		return models.LifecycleFlowsList{}, err
	}
	return UnaryAuthDecoded(ctx, s.transport, s.signedClient().ListAccountFlows, req, decode.AccountFlowsListFromProto)
}

// AccountFlows iterates the selected account's own flows from
// params.PageToken (or the first page), following each page's NextPageToken
// with the same request. It stops at the first error.
func (s *LifecycleService) AccountFlows(ctx context.Context, params ListAccountFlowsParams) iter.Seq2[models.LifecycleFlowSummary, error] {
	start := ""
	if params.PageToken != nil {
		start = *params.PageToken
	}
	return paginate(start, func(token string) ([]models.LifecycleFlowSummary, string, error) {
		page := params
		page.PageToken = &token
		list, err := s.ListAccountFlows(ctx, page)
		return list.Flows, list.NextPageToken, err
	})
}

func (s *LifecycleService) accountFlowsRequest(params ListAccountFlowsParams) (*lifecyclev1.ListAccountFlowsRequest, error) {
	parsedLimit, err := PaginationLimitOrDefault(params.Limit, 50, "limit")
	if err != nil {
		return nil, err
	}
	req := &lifecyclev1.ListAccountFlowsRequest{Limit: parsedLimit, Sort: flowSort(params.Reversed)}
	if err := codecs.CheckPageLimit(req); err != nil {
		return nil, err
	}
	if req.Participation, err = flowParticipationParam(params.Participation); err != nil {
		return nil, err
	}
	if req.Scope, err = flowListScope(params.Scope); err != nil {
		return nil, err
	}
	if params.PageToken != nil {
		req.PageToken = *params.PageToken
	}
	if req.FlowKinds, req.FlowStates, err = flowKindsAndStates(params.FlowKinds, params.FlowStates); err != nil {
		return nil, err
	}
	if req.StartMs, req.EndMs, err = flowWindow(params.StartTime, params.EndTime); err != nil {
		return nil, err
	}
	filters, err := readFlowFilters(params.OrderBy, params.TxRef, params.PolyesterChainIDs, params.ZippedAssetIDs, params.UnifiedAssetIDs)
	if err != nil {
		return nil, err
	}
	req.OrderBy, req.TxRef = filters.orderBy, filters.txRef
	req.PolyesterChainIds, req.ZippedAssetIds, req.UnifiedAssetIds = filters.polyesterChainIDs, filters.zippedAssetIDs, filters.unifiedAssetIDs
	if err := s.scoped.ApplyOptionalSubaccountIDPtr(&req.SubaccountId, params.Account, params.SubAccountID); err != nil {
		return nil, err
	}
	return req, nil
}

// flowFilters are the order and the transaction and ID filters both flow
// lists take, as the request carries them.
type flowFilters struct {
	orderBy                                            lifecyclev1.ListOrderBy
	txRef                                              string
	polyesterChainIDs, zippedAssetIDs, unifiedAssetIDs []uint32
}

// readFlowFilters reads a flow list's order and its transaction and ID
// filters, refusing an unknown order and an ID filter the contract refuses.
// The ID lists are copied, so the request does not share the caller's.
func readFlowFilters(orderBy, txRef *string, polyesterChainIDs, zippedAssetIDs, unifiedAssetIDs []uint32) (flowFilters, error) {
	var out flowFilters
	var err error
	if out.orderBy, err = enumParam[lifecyclev1.ListOrderBy](orderBy, "ORDER_BY_", lifecyclev1.ListOrderBy_value, "order_by", "'last_activity' or 'started_at'"); err != nil {
		return flowFilters{}, err
	}
	if txRef != nil {
		out.txRef = *txRef
	}
	for _, ids := range []struct {
		name string
		in   []uint32
		out  *[]uint32
	}{
		{"polyester_chain_ids", polyesterChainIDs, &out.polyesterChainIDs},
		{"zipped_asset_ids", zippedAssetIDs, &out.zippedAssetIDs},
		{"unified_asset_ids", unifiedAssetIDs, &out.unifiedAssetIDs},
	} {
		if err := checkFilterIDs(ids.name, ids.in); err != nil {
			return flowFilters{}, err
		}
		*ids.out = append([]uint32(nil), ids.in...)
	}
	return out, nil
}

// flowWindow converts a flow list's window to start_ms and end_ms, leaving
// out a zero bound. A bound at or before the Unix epoch, an end before the
// start, and a window over codecs.FlowListMaxRange are refused.
func flowWindow(start, end time.Time) (startMs, endMs *uint64, err error) {
	bound := func(t time.Time, field string) (*uint64, error) {
		if t.IsZero() {
			return nil, nil
		}
		if t.UnixMilli() <= 0 {
			return nil, &errors.ValidationError{Msg: field + " must be after 1970-01-01T00:00:00Z"}
		}
		ms := uint64(t.UnixMilli())
		return &ms, nil
	}
	if startMs, err = bound(start, "start_time"); err != nil {
		return nil, nil, err
	}
	if endMs, err = bound(end, "end_time"); err != nil {
		return nil, nil, err
	}
	if startMs != nil && endMs != nil {
		if *endMs < *startMs {
			return nil, nil, &errors.ValidationError{Msg: "end_time must not be before start_time"}
		}
		if *endMs-*startMs > uint64(codecs.FlowListMaxRange.Milliseconds()) {
			return nil, nil, &errors.ValidationError{Msg: "start_time to end_time must be at most 31 days", Code: lifecyclev1.ErrorCode_ERROR_CODE_TIME_RANGE_TOO_LONG.String()}
		}
	}
	return startMs, endMs, nil
}

// enumParam reads a lowercase label such as "deposit", in any case and with
// or without its prefix; nil or "" is the zero value.
func enumParam[E ~int32](label *string, prefix string, values map[string]int32, field, allowed string) (E, error) {
	if label == nil || strings.TrimSpace(*label) == "" {
		return 0, nil
	}
	name := strings.TrimPrefix(strings.ToUpper(strings.TrimSpace(*label)), prefix)
	if v, ok := values[prefix+name]; ok && v != 0 {
		return E(v), nil
	}
	return 0, &errors.ValidationError{Msg: field + " must be one of " + allowed}
}

// flowKindsAndStates reads the kind and state filters of a flow list. Each
// holds at most codecs.ListFlowsFilterValuesMax labels, every one naming a
// kind or a state; repeats are kept, as the contract takes them.
func flowKindsAndStates(kindLabels, stateLabels []string) ([]lifecyclev1.FlowKind, []lifecyclev1.FlowState, error) {
	kinds, err := enumListParam[lifecyclev1.FlowKind](kindLabels, "KIND_", lifecyclev1.FlowKind_value, "flow_kinds", "'deposit', 'withdraw' or 'transfer'")
	if err != nil {
		return nil, nil, err
	}
	states, err := enumListParam[lifecyclev1.FlowState](stateLabels, "STATE_", lifecyclev1.FlowState_value, "flow_states",
		"'pending_source', 'pending_polyester_chain', 'pending_ledger', 'completed', 'failed' or 'dropped'")
	if err != nil {
		return nil, nil, err
	}
	return kinds, states, nil
}

// enumListParam reads each label as enumParam does, refusing a blank one,
// and more than codecs.ListFlowsFilterValuesMax labels.
func enumListParam[E ~int32](labels []string, prefix string, values map[string]int32, field, allowed string) ([]E, error) {
	if len(labels) > codecs.ListFlowsFilterValuesMax {
		return nil, &errors.ValidationError{Msg: fmt.Sprintf("%s holds at most %d entries, not %d", field, codecs.ListFlowsFilterValuesMax, len(labels))}
	}
	if len(labels) == 0 {
		return nil, nil
	}
	out := make([]E, 0, len(labels))
	for i, label := range labels {
		v, err := enumParam[E](&label, prefix, values, fmt.Sprintf("%s[%d]", field, i), allowed)
		if err != nil {
			return nil, err
		}
		if v == 0 {
			return nil, &errors.ValidationError{Msg: fmt.Sprintf("%s[%d] must be one of %s", field, i, allowed)}
		}
		out = append(out, v)
	}
	return out, nil
}

// checkFilterIDs refuses an ID filter the contract refuses: more than
// codecs.ListAccountFlowsFilterIDsMax IDs, a zero ID or a repeated one.
func checkFilterIDs(name string, ids []uint32) error {
	if len(ids) > codecs.ListAccountFlowsFilterIDsMax {
		return &errors.ValidationError{Msg: fmt.Sprintf("%s holds at most %d IDs, not %d", name, codecs.ListAccountFlowsFilterIDsMax, len(ids))}
	}
	seen := make(map[uint32]struct{}, len(ids))
	for _, id := range ids {
		if id == 0 {
			return &errors.ValidationError{Msg: name + " IDs must be positive"}
		}
		if _, dup := seen[id]; dup {
			return &errors.ValidationError{Msg: fmt.Sprintf("%s repeats %d", name, id)}
		}
		seen[id] = struct{}{}
	}
	return nil
}

// GetAccountFlow reads one flow the selected account owns or receives,
// including one no chain transaction started; any other flow is not found.
// Account and subAccountID select the account as for ListAccountFlows. The
// call is signed; an API key needs READ_FUNDING_FLOWS on its policy. The flow
// comes with its observed steps, as GetFlow returns them.
func (s *LifecycleService) GetAccountFlow(ctx context.Context, flowID string, account AccountScope, subAccountID *string) (models.LifecycleFlowDetail, error) {
	if err := checkFlowID(flowID); err != nil {
		return models.LifecycleFlowDetail{}, err
	}
	req := &lifecyclev1.GetAccountFlowRequest{FlowId: flowID}
	if err := s.scoped.ApplyOptionalSubaccountIDPtr(&req.SubaccountId, account, subAccountID); err != nil {
		return models.LifecycleFlowDetail{}, err
	}
	return UnaryAuthDecoded(ctx, s.transport, s.signedClient().GetAccountFlow, req, echoed("GetAccountFlow", "flow_id", flowID, func(msg *lifecyclev1.GetAccountFlowResponse) (string, bool) {
		return msg.GetFlow().GetSummary().GetFlowId(), msg.GetFlow().GetSummary() != nil
	}, decode.AccountFlowFromGetResponse))
}

func flowSort(reversed bool) lifecyclev1.Sort {
	if reversed {
		return lifecyclev1.Sort_SORT_OLDEST
	}
	return lifecyclev1.Sort_SORT_NEWEST
}

func flowListScope(scope *string) (lifecyclev1.ListScope, error) {
	if scope == nil {
		return lifecyclev1.ListScope_LIST_UNSPECIFIED, nil
	}
	name := strings.ToUpper(*scope)
	if !strings.HasPrefix(name, "LIST_") {
		name = "LIST_" + name
	}
	if v, ok := lifecyclev1.ListScope_value[name]; ok {
		return lifecyclev1.ListScope(v), nil
	}
	return 0, &errors.ValidationError{Msg: "scope must be one of 'all', 'open_only', or 'terminal_only'"}
}

func flowParticipationParam(label *string) (lifecyclev1.FlowParticipation, error) {
	if label == nil {
		return lifecyclev1.FlowParticipation_PARTICIPATION_UNSPECIFIED, nil
	}
	return flowParticipationFromLabel(*label)
}

// flowParticipationFromLabel reads "owner" or "recipient", in any case and
// with or without the PARTICIPATION_ prefix; "" is unspecified.
func flowParticipationFromLabel(label string) (lifecyclev1.FlowParticipation, error) {
	name := strings.ToUpper(strings.TrimSpace(label))
	if name == "" {
		return lifecyclev1.FlowParticipation_PARTICIPATION_UNSPECIFIED, nil
	}
	name = strings.TrimPrefix(name, "PARTICIPATION_")
	switch name {
	case "OWNER":
		return lifecyclev1.FlowParticipation_PARTICIPATION_OWNER, nil
	case "RECIPIENT":
		return lifecyclev1.FlowParticipation_PARTICIPATION_RECIPIENT, nil
	}
	return 0, &errors.ValidationError{Msg: "participation must be one of 'owner' or 'recipient'"}
}

// GetFlow reads one flow by flowID, or by intentID when flowID is nil: its
// summary and its observed steps (ObservedSteps), each with the activities
// that advanced it. It is public. It finds the flows that carry a chain
// transaction (SourceTxHash), and the flows the ledger settled without one:
// each transfer of an atomic batch between Trading accounts, or a single
// transfer whose Polyester Chain transaction is not observed yet. Any other
// flow without a chain transaction, such as a Trading withdrawal not yet sent
// to a chain, is not found: its account reads it with GetAccountFlow.
func (s *LifecycleService) GetFlow(ctx context.Context, intentID, flowID *string) (models.LifecycleFlowDetail, error) {
	// Only a nil flow ID is unset: a supplied one never falls back to the
	// intent ID.
	resolved := flowID
	if resolved == nil {
		resolved = intentID
	}
	if resolved == nil {
		return models.LifecycleFlowDetail{}, &errors.ValidationError{Msg: "flow_id or intent_id is required"}
	}
	if err := checkFlowID(*resolved); err != nil {
		return models.LifecycleFlowDetail{}, err
	}
	req := &lifecyclev1.GetFlowByIdRequest{FlowId: *resolved}
	return UnaryPublicDecoded(ctx, s.transport, s.client().GetFlowById, req, echoed("GetFlowById", "flow_id", *resolved, func(msg *lifecyclev1.GetFlowResponse) (string, bool) {
		return msg.GetFlow().GetSummary().GetFlowId(), msg.GetFlow().GetSummary() != nil
	}, decode.FlowFromGetResponse))
}

// GetFlowByTx returns all matches in the first response page for a transaction.
// A chain transaction can contain multiple bundled lifecycle flows. Use
// ListFlowsByTx to follow NextPageToken when the result spans multiple pages.
// lookupKind is "source" or "any", as for ListFlowsByTx.
func (s *LifecycleService) GetFlowByTx(ctx context.Context, txHash, lookupKind string, limit int) (models.LifecycleFlowsList, error) {
	parsedLimit, err := PaginationLimitOrDefault(limit, 50, "limit")
	if err != nil {
		return models.LifecycleFlowsList{}, err
	}
	kind, err := codecs.TxLookupKindFromLabel(lookupKind)
	if err != nil {
		return models.LifecycleFlowsList{}, err
	}
	req := &lifecyclev1.ListFlowsByTxRequest{
		TxHash:     txHash,
		LookupKind: kind,
		Limit:      parsedLimit,
	}
	if err := codecs.CheckPageLimit(req); err != nil {
		return models.LifecycleFlowsList{}, err
	}
	return UnaryPublicDecoded(ctx, s.transport, s.client().ListFlowsByTx, req, decode.FlowFromGetByTxResponse)
}

// ListFlowsByTx returns one page of the flows a chain transaction references.
// lookupKind is "any" (any transaction of a flow) or "source" (only the
// transaction that started it); any other value, "" included, is refused with
// a *errors.ValidationError before anything is sent.
func (s *LifecycleService) ListFlowsByTx(ctx context.Context, txHash, lookupKind string, limit int, pageToken *string) (models.LifecycleFlowsList, error) {
	parsedLimit, err := PaginationLimitOrDefault(limit, 50, "limit")
	if err != nil {
		return models.LifecycleFlowsList{}, err
	}
	kind, err := codecs.TxLookupKindFromLabel(lookupKind)
	if err != nil {
		return models.LifecycleFlowsList{}, err
	}
	req := &lifecyclev1.ListFlowsByTxRequest{
		TxHash:     txHash,
		LookupKind: kind,
		Limit:      parsedLimit,
	}
	if err := codecs.CheckPageLimit(req); err != nil {
		return models.LifecycleFlowsList{}, err
	}
	if pageToken != nil {
		req.PageToken = *pageToken
	}
	return UnaryPublicDecoded(ctx, s.transport, s.client().ListFlowsByTx, req, decode.FlowsByTxListFromProto)
}

func (s *LifecycleService) SubscribeOpenFlows(ctx context.Context, accountID any) (*realtime.Subscription[realtime.Event[models.LifecycleFlowSummary]], error) {
	id, set, err := publicID(accountID, "account_id")
	if err != nil {
		return nil, err
	}
	// Only an unset account is the public feed: a supplied one, blank
	// included, is read strictly and refused when it is no public ID.
	if set {
		if _, err := codecs.ParseAccountID(id, "account_id"); err != nil {
			return nil, err
		}
		return SubscribeAccountProto(ctx, s.realtime, "private:chain:lifecycle:flows:{account_id}:proto", id, nil, decode.FlowSummaryFromBytes)
	}
	return SubscribePublicProto(ctx, s.realtime, "public:chain:lifecycle:flows:proto", decode.FlowSummaryFromBytes)
}

// SubscribeFlowDetail streams one flow's detail: each update carries its
// summary and its observed steps, as GetFlow returns them.
func (s *LifecycleService) SubscribeFlowDetail(ctx context.Context, flowID string) (*realtime.Subscription[realtime.Event[models.LifecycleFlowDetail]], error) {
	if err := checkFlowID(flowID); err != nil {
		return nil, err
	}
	channel := fmt.Sprintf("public:chain:lifecycle:flow:%s:proto", flowID)
	return SubscribePublicProto(ctx, s.realtime, channel, decode.FlowDetailFromBytes)
}

// checkFlowID refuses a flow ID the contract's flow_id rule does not take
// ("flow_" and base58, 6 to 64 characters): empty, blank or spaced text is
// no flow ID.
func checkFlowID(flowID string) error {
	return codecs.CheckContractString(&lifecyclev1.GetFlowByIdRequest{}, "flow_id", flowID, "flow_id")
}
