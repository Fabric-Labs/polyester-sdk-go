package models

// OrderListLimitInput is one good-till-canceled limit order of an order
// list: the working order, or the pending order of an OTO list.
//
// Side is "buy" or "sell", independently of the other member. Qty is the
// base quantity, sent at the pair's base quantity scale, and Price the limit
// price, sent at the 1e9 price scale; both must be positive. PostOnly
// refuses the order if it would immediately take liquidity. FeeAsset is
// "quote" or "base"; nil leaves the server's default, quote. "base" is
// accepted only for an eligible buy.
type OrderListLimitInput struct {
	Side     string     `json:"side"`
	Qty      QtyInput   `json:"qty"`
	Price    PriceInput `json:"price"`
	PostOnly bool       `json:"post_only,omitempty"`
	FeeAsset *string    `json:"fee_asset,omitempty"`
}

// OrderListOcoInput is the pending take-profit and stop-loss OCO of an
// OTOCO order list, over Qty, at most the working order's quantity. Side is
// the side both exits trade: "sell" sells base, "buy" buys it back. For a
// sell the take-profit's trigger price is above the stop-loss's, for a buy
// below it. Each leg is the attached take-profit or stop-loss leg an order's
// AttachedRiskInput takes: a market IOC child when its LimitPrice is nil,
// otherwise a resting GTC limit at LimitPrice, watching the price its
// TriggerPriceSource names. Both legs pay their fee in the quote asset.
//
// Once placed, the legs behave as an OCO created with Triggers.CreateOco:
// the first leg to reach its trigger price places its order for the
// remaining quantity, and the other keeps protecting what that order leaves
// unfilled. Canceling either leg, the OCO with Triggers.CancelOco, or the
// list cancels both.
type OrderListOcoInput struct {
	Side       string       `json:"side"`
	Qty        QtyInput     `json:"qty"`
	TakeProfit RiskLegInput `json:"take_profit"`
	StopLoss   RiskLegInput `json:"stop_loss"`
}

// CreateOrderListInput is an order list to create: a working limit order on
// the market Symbol or SymbolID names (one or both, as an order create takes
// them), and exactly one pending member, PendingOrder (OTO) or PendingOco
// (OTOCO). With PendingOco the working order pays its fee in the quote asset.
//
// ClientListID is the list's idempotency key, unique for the account until 90
// seconds after all the list's obligations close: 1 to 36 ASCII letters,
// digits, ".", "_", ":", "/" or "-", sent unchanged (never trimmed). One is
// generated when it is nil. A create with the same key and identical terms
// returns the original receipt during that window, so send a create whose
// outcome is unknown again with the same ClientListID. A refused key is an
// *errors.ValidationError whose Code is ERROR_CODE_CLIENT_LIST_ID_INVALID, as
// for Triggers.CreateOco.
//
// SelfTradePreventionMode is shared by both members: "expire_maker",
// "expire_taker" or "expire_both"; nil leaves the server's default,
// expire_maker. The contract does not allow "decrement" on an order list.
type CreateOrderListInput struct {
	Symbol                  *string              `json:"symbol,omitempty"`
	SymbolID                *uint32              `json:"symbol_id,omitempty"`
	ClientListID            *string              `json:"client_list_id,omitempty"`
	Working                 OrderListLimitInput  `json:"working"`
	PendingOrder            *OrderListLimitInput `json:"pending_order,omitempty"`
	PendingOco              *OrderListOcoInput   `json:"pending_oco,omitempty"`
	SelfTradePreventionMode *string              `json:"self_trade_prevention_mode,omitempty"`
}

// CreateOrderListResult confirms the admission of an order list.
// OrderListID is the list's public ID ("ol_..."), ClientListID its
// idempotency key as first sent, and WorkingOrderID the working order's
// public ID, for the order read. AcceptedTsNs is the original admission time
// in nanoseconds since the Unix epoch: a repeat with the same key returns
// the first one.
type CreateOrderListResult struct {
	OrderListID    string `json:"order_list_id"`
	ClientListID   string `json:"client_list_id,omitempty"`
	SymbolID       uint32 `json:"symbol_id,omitempty"`
	WorkingOrderID string `json:"working_order_id,omitempty"`
	AcceptedTsNs   uint64 `json:"accepted_ts_ns,omitempty"`
}

// CancelOrderListResult is an order list after a cancel, which stops a
// pending activation and requests the cancellation of the live member.
// Executions already committed can still settle. A repeated cancel returns
// the list's current state.
//
// Revision is the latest committed list revision, Phase the list's phase
// after the cancel (see OrderList.Phase), and Drained true once all the
// list's obligations have closed. UpdatedTsNs is the list's last update, in
// nanoseconds since the Unix epoch.
type CancelOrderListResult struct {
	OrderListID    string `json:"order_list_id"`
	Revision       uint32 `json:"revision,omitempty"`
	Phase          string `json:"phase,omitempty"`
	Drained        bool   `json:"drained,omitempty"`
	WorkingOrderID string `json:"working_order_id,omitempty"`
	SymbolID       uint32 `json:"symbol_id,omitempty"`
	UpdatedTsNs    uint64 `json:"updated_ts_ns,omitempty"`
	ClientListID   string `json:"client_list_id,omitempty"`
	// DryRunResult is what the cancel would do, set only for a dry run,
	// whose other fields but OrderListID are then empty; nil otherwise.
	DryRunResult *DryRunResult `json:"dry_run_result,omitempty"`
}

// OrderListLimit is a limit member's terms as created. Side is "buy" or
// "sell", Qty the base quantity at the pair's base quantity scale (unscaled
// when the catalogs are not loaded, as other order reads), Price the limit
// price, and FeeAsset "quote" or "base" ("" when the server sent none,
// "unknown(N)" for one newer than this SDK).
type OrderListLimit struct {
	Side     string     `json:"side,omitempty"`
	Qty      QtyScaled  `json:"qty"`
	Price    PriceTicks `json:"price"`
	PostOnly bool       `json:"post_only,omitempty"`
	FeeAsset string     `json:"fee_asset,omitempty"`
}

// OrderListOco is a pending OCO's terms as created: the side both exits
// trade, their quantity, and each leg as an order's attached take-profit or
// stop-loss reads (RiskLeg): its trigger price, OrderType "market" (a market
// IOC child) or "limit" (a GTC limit child at LimitPrice), and the price it
// watches, TriggerPriceSource "last" or "index". A leg is nil when the server
// sent none.
type OrderListOco struct {
	Side       string    `json:"side,omitempty"`
	Qty        QtyScaled `json:"qty"`
	TakeProfit *RiskLeg  `json:"take_profit,omitempty"`
	StopLoss   *RiskLeg  `json:"stop_loss,omitempty"`
}

// OrderList is the most recent committed revision of an order list. A
// member's executions have their own revisions: read each member's fills
// with Orders.Get by WorkingOrderID or PendingOrderID, and a pending OCO's
// legs with Triggers.Get by TakeProfitTriggerID and StopLossTriggerID.
//
// Phase is "waiting_working" (waiting for the working order to fully
// execute), "waiting_settlement" (waiting for its fills to settle),
// "pending_submitted" (the pending order or OCO was submitted: check its
// order or trigger status), "failed" (a member or its activation was
// refused, and completed trades stand), "canceled" (a cancel fenced the
// activation, and member holds can still be open) or "ended" (no further
// list action is due). It is "" when the server sent none, and "unknown(N)"
// for a phase newer than this SDK. Drained is true once all the list's
// obligations have closed, and Revision increases on each state change,
// starting at one. CreatedTsNs and UpdatedTsNs are in nanoseconds since the
// Unix epoch.
//
// Working holds the working order's terms, and exactly one of PendingOrder or
// PendingOco the pending member's, as created: funds are reserved for it at
// activation only. PendingOrderID is set only once the pending limit is
// submitted, and TakeProfitTriggerID and StopLossTriggerID ("trg_...") only
// once the pending OCO is; each is "" before.
//
// SelfTradePreventionMode is the mode both members share, as Order reads it.
// Failure is the refusal of the working member, the activation or the
// submitted pending member, as an order error code name
// (ERROR_CODE_INSUFFICIENT_FUNDS, as errors.APIError.Code names it) or
// UNKNOWN_ERROR_CODE(N), and FailureStage the step that failed:
// "working_refused", "activation_refused" or "pending_refused". Both are ""
// without a refusal. CanceledByCancelAll is true when a bulk cancellation
// ended the list. FundingPolicy is when the pending member's funds are
// checked and locked: "on_activation". An unknown stage or policy reads
// "unknown(N)".
type OrderList struct {
	OrderListID             string          `json:"order_list_id"`
	ClientListID            string          `json:"client_list_id,omitempty"`
	SymbolID                uint32          `json:"symbol_id,omitempty"`
	CreatedTsNs             uint64          `json:"created_ts_ns,omitempty"`
	UpdatedTsNs             uint64          `json:"updated_ts_ns,omitempty"`
	Revision                uint32          `json:"revision,omitempty"`
	Phase                   string          `json:"phase,omitempty"`
	Drained                 bool            `json:"drained,omitempty"`
	Working                 OrderListLimit  `json:"working"`
	PendingOrder            *OrderListLimit `json:"pending_order,omitempty"`
	PendingOco              *OrderListOco   `json:"pending_oco,omitempty"`
	WorkingOrderID          string          `json:"working_order_id,omitempty"`
	PendingOrderID          string          `json:"pending_order_id,omitempty"`
	TakeProfitTriggerID     string          `json:"take_profit_trigger_id,omitempty"`
	StopLossTriggerID       string          `json:"stop_loss_trigger_id,omitempty"`
	SelfTradePreventionMode string          `json:"self_trade_prevention_mode,omitempty"`
	Failure                 string          `json:"failure,omitempty"`
	CanceledByCancelAll     bool            `json:"canceled_by_cancel_all,omitempty"`
	FundingPolicy           string          `json:"funding_policy,omitempty"`
	FailureStage            string          `json:"failure_stage,omitempty"`
}

// OrderListsPage is one page of order lists, newest creation first.
// NextPageToken continues the list with the same filters, and is empty on
// the last page.
type OrderListsPage struct {
	OrderLists    []OrderList `json:"order_lists"`
	NextPageToken string      `json:"next_page_token,omitempty"`
}
