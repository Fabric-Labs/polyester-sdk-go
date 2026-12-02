package services

import (
	"context"

	sdkerrors "github.com/Fabric-Labs/polyester-sdk-go/errors"
	"github.com/Fabric-Labs/polyester-sdk-go/models"
)

// StopAllTradingScope selects what StopAllTrading stops. SubAccountID and
// Symbol narrow both the triggers and the orders; nil means every sub-account
// the account scope reaches and every market. A blank Symbol is refused
// before anything is sent, as OrdersService.CancelAllWith refuses it.
//
// It takes no request ID: every StopAllTrading call, a retry included,
// cancels fresh, with a request ID generated for that call alone. A reused
// cancel-all request ID would replay the first answer and leave working
// every order admitted since.
type StopAllTradingScope struct {
	SubAccountID *string
	Symbol       *string
}

// StopAllTradingResult reports what StopAllTrading stopped: its one
// cancel-all, sent with IncludeTriggers. CancelAll.MatchedTriggers counts the
// triggers it stopped and CancelAll.MatchedOrders the open orders it covered,
// those triggers placed included.
type StopAllTradingResult struct {
	CancelAll models.CancelAllOrdersResult
}

// StopAllTrading stops all automated and resting trading in scope with one
// OrdersService.CancelAllWith that sets IncludeTriggers. It stops every
// matching trigger created before the request is accepted, attached legs and
// both legs of an OCO included, and requests the cancellation of every
// matching open order, those triggers placed included. None of those triggers
// places an order after the answer. The result confirms admission, not
// completion.
//
// A matched order the server could not submit for cancellation is not
// canceled: when FailedCancels is above 0, or the answer is not "submitted",
// StopAllTrading returns the result with a *errors.StopAllTradingIncompleteError
// that names what was left and says to call it again. Per the public
// contract, every matched trigger is still stopped whenever the request is
// accepted and is not a dry run, even when some order cancels fail:
// FailedCancels counts orders only.
//
// It lists no triggers first, so no listing can fail before the orders are
// canceled, and a trigger created while it runs is stopped too.
//
// Every call, a retry included, cancels every trigger and open order live
// when it runs: its cancel-all gets a fresh request ID (see
// StopAllTradingScope). After a timeout or an unknown outcome, call it again.
func StopAllTrading(ctx context.Context, orders *OrdersService, account AccountScope, scope StopAllTradingScope) (StopAllTradingResult, error) {
	// No RequestID: the cancel-all generates a fresh one, so a retried stop
	// never replays an earlier cancel-all.
	cancelAll, err := orders.CancelAllWith(ctx, account, CancelAllParams{
		SubAccountID:    scope.SubAccountID,
		Symbol:          scope.Symbol,
		IncludeTriggers: true,
	})
	if err != nil {
		return StopAllTradingResult{}, err
	}
	result := StopAllTradingResult{CancelAll: cancelAll}
	if cancelAll.Status != "submitted" || cancelAll.FailedCancels > 0 {
		return result, &sdkerrors.StopAllTradingIncompleteError{Status: cancelAll.Status, FailedCancels: cancelAll.FailedCancels}
	}
	return result, nil
}
