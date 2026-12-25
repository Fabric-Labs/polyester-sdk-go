package models

// DryRunResult is the answer to a write sent as a dry run: what submitting
// the same request would do if it arrived at EvaluatedAtTsNs. A dry run
// changes nothing: it creates, amends, replaces, cancels and reserves
// nothing, and claims no identifier, its request ID included. It is
// advisory: balances, orders, triggers and the market can change before a
// submit arrives, and every submit is evaluated again. A dry run counts
// against the account's trading read budget, never its order placement
// budget.
type DryRunResult struct {
	// Admissible is true when a submit at EvaluatedAtTsNs would pass every
	// check reported here. A market check "not_checked" or "at_risk" does not
	// make it false.
	Admissible bool `json:"admissible"`
	// Rejection is the refusal a submit would receive, with the same code;
	// nil when Admissible.
	Rejection *DryRunRejection `json:"rejection,omitempty"`
	// EvaluatedAtTsNs is when the evaluation ran, in nanoseconds since the
	// Unix epoch; 0 when the server sent no time.
	EvaluatedAtTsNs uint64 `json:"evaluated_at_ts_ns,omitempty"`
	// Holds lists, per asset, what a submit would take from and give back
	// to the free balance. Empty when not Admissible.
	Holds []DryRunHold `json:"holds"`
	// Orders are the orders a submit would amend, replace or end.
	Orders []DryRunOrderEffect `json:"orders"`
	// Triggers are the triggers, attached legs included, a submit would end,
	// move, replace, keep, change, pause, resume or install.
	Triggers []DryRunTriggerEffect `json:"triggers"`
	// EndedOrderListIDs are the order lists a submit would end.
	EndedOrderListIDs []string `json:"ended_order_list_ids"`
	// UnplacedLegs are attached legs the request declares that a submit
	// would never place.
	UnplacedLegs []DryRunUnplacedLeg `json:"unplaced_legs"`
	// MarketChecks are the checks against recently published market prices,
	// and of a trigger's state, in the order a submit meets them.
	MarketChecks []MarketCheck `json:"market_checks"`
	// ReplaysEarlierRequest is true when the request ID names an earlier
	// request: a submit would return that request's result and change
	// nothing.
	ReplaysEarlierRequest bool `json:"replays_earlier_request,omitempty"`
	// ModifyAction is the action an admissible order modification would
	// take, "amended" or "replaced"; empty otherwise.
	ModifyAction string `json:"modify_action,omitempty"`
}

// DryRunRejection is the refusal a submit would receive. Code is the
// orders.v1 ErrorCode name (ERROR_CODE_INSUFFICIENT_FUNDS), as every order
// path names a refusal; a name this SDK does not know is kept as sent.
// CauseCode is the code behind a ladder level's refusal, when one is named.
type DryRunRejection struct {
	Code       string                `json:"code"`
	CauseCode  string                `json:"cause_code,omitempty"`
	Violations []OrderFieldViolation `json:"violations,omitempty"`
}

// DryRunHold is what a submit would take from (Reserve, FeeReserve) and
// give back to (Release, FeeRelease) the free balance of one asset, decimal
// strings in the asset's units. An asset the submit leaves unchanged is
// listed with zero amounts.
type DryRunHold struct {
	AssetID    uint32 `json:"asset_id"`
	Reserve    string `json:"reserve"`
	FeeReserve string `json:"fee_reserve"`
	Release    string `json:"release"`
	FeeRelease string `json:"fee_release"`
}

// DryRunOrderEffect is what a submit would do to one order: Effect is
// "amended", "replaced", "canceled" or "ends_at_filled_quantity".
type DryRunOrderEffect struct {
	OrderID string `json:"order_id"`
	Effect  string `json:"effect"`
}

// DryRunTriggerEffect is what a submit would do to one trigger or attached
// leg. Effect is "ends", "moves_to_replacement", "replaced", "kept",
// "changed", "paused", "resumed", "installed" or "ends_below_minimum";
// TriggerID is empty for a leg the submit would install, and
// ReplacesTriggerID names the leg it replaces. "ends_below_minimum" says the
// order's filled quantity is too small for this exit to place an order: once
// the fill has settled the exit ends failed, and what was filled is left
// without it. Read an effect this SDK does not name as "cannot preview",
// never as "no effect". Leg is "take_profit", "stop_loss" or "trailing_stop" for an
// attached leg, and empty for a standalone trigger. IfUnfilled is true when
// the effect happens only if the order is still unfilled when the submit
// applies. PauseKept is true when the leg keeps its pause state; a leg that
// is "replaced" never does, as its new leg is never paused.
//
// TriggerPrice and SelfTradePreventionMode are the terms a "resumed" trigger
// resumes with, and unset for any other effect: the trigger price of a
// stop-loss or take-profit (nil for a trailing stop, whose trigger price
// follows the market), and the mode of the order the trigger places
// ("expire_taker", "expire_maker", "expire_both" or "decrement").
type DryRunTriggerEffect struct {
	TriggerID         string `json:"trigger_id,omitempty"`
	Effect            string `json:"effect"`
	Leg               string `json:"leg,omitempty"`
	IfUnfilled        bool   `json:"if_unfilled,omitempty"`
	PauseKept         bool   `json:"pause_kept,omitempty"`
	ReplacesTriggerID string `json:"replaces_trigger_id,omitempty"`

	TriggerPrice            *PriceTicks `json:"trigger_price,omitempty"`
	SelfTradePreventionMode string      `json:"self_trade_prevention_mode,omitempty"`
}

// DryRunUnplacedLeg is an attached leg a submit would never place: Leg is
// its kind and Code the orders.v1 ErrorCode name a submit refusing it
// returns.
type DryRunUnplacedLeg struct {
	Leg  string `json:"leg"`
	Code string `json:"code"`
}

// MarketCheck is one check of a dry run against a recently published market
// price, or of a trigger's state. Kind is "price_band", "post_only_cross",
// "fok_visible_liquidity", "peg_price", "trailing_exit_bid" or
// "trigger_state"; Result is "passed", "at_risk", "refused" or
// "not_checked". Price is the price the check used (the band limit or the
// best opposite price) and ObservedAtTsNs when it was published, in
// nanoseconds since the Unix epoch; both are unset for "not_checked". The
// exchange decides again when a submit arrives.
type MarketCheck struct {
	Kind           string      `json:"kind"`
	Result         string      `json:"result"`
	Price          *PriceTicks `json:"price,omitempty"`
	ObservedAtTsNs uint64      `json:"observed_at_ts_ns,omitempty"`
}

// DryRunOptions are the trailing options of an order or trigger write that
// takes a dry run (Orders.Cancel, Orders.Modify, Orders.CancelOrderList,
// Triggers.Cancel, Triggers.Pause, Triggers.Resume and Triggers.CancelOco):
// with DryRun set, the call checks the request without making it, and the
// result's DryRunResult says what the same request would do now. Pass at
// most one.
//
// A dry run is always sent as JSON, whatever the client's WireFormat. A
// backend older than 0.94.13 does not know these dry runs and refuses one
// with an *errors.ValidationError (HTTP 400) that says nothing was applied;
// it is final, so do not retry it.
type DryRunOptions struct {
	DryRun bool
}
