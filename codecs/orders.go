package codecs

import (
	stderrors "errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/Fabric-Labs/polyester-sdk-go/catalogs"
	"github.com/Fabric-Labs/polyester-sdk-go/errors"
	orderv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/orders/v1"
	"github.com/Fabric-Labs/polyester-sdk-go/internal/localrefusal"
	"github.com/Fabric-Labs/polyester-sdk-go/internal/refusalfault"
	"github.com/Fabric-Labs/polyester-sdk-go/models"
	"google.golang.org/protobuf/types/known/timestamppb"
)

var (
	orderSideToProto = map[string]orderv1.Side{
		"buy":  orderv1.Side_BUY,
		"sell": orderv1.Side_SELL,
	}
	modifyBehaviorToProto = map[string]orderv1.ModifyBehavior{
		"amend_or_replace": orderv1.ModifyBehavior_AMEND_OR_REPLACE,
		"amend_only":       orderv1.ModifyBehavior_AMEND_ONLY,
		"replace_only":     orderv1.ModifyBehavior_REPLACE_ONLY,
	}
	feeAssetToProto = map[string]orderv1.FeeAsset{
		"quote": orderv1.FeeAsset_QUOTE,
		"base":  orderv1.FeeAsset_BASE,
	}
	gtdMinOffset = time.Second
	gtdMaxOffset = 30 * 24 * time.Hour
)

// parseGTDExpireAt reads a GTD order's expiry. With refuse false (a batch
// create item) a missing expiry is sent as none and one out of range as
// written, for the API to answer on the item; a malformed one is refused.
func parseGTDExpireAt(value string, now time.Time, refuse bool) (*timestamppb.Timestamp, error) {
	const path = "order.limit_gtd.expire_at"
	text := strings.TrimSpace(value)
	if text == "" {
		if !refuse {
			return nil, nil
		}
		// CreateOrder answers a missing expiry as one that is no
		// representable timestamp.
		return nil, fieldRefusal(orderv1.ErrorCode_ERROR_CODE_INVALID_TIME_IN_FORCE, "tif='gtd' requires expires_at", path, "timestamp")
	}
	parsed, err := time.Parse(time.RFC3339Nano, text)
	if err != nil {
		parsed, err = time.Parse(time.RFC3339, text)
	}
	if err != nil {
		return nil, &errors.ValidationError{Msg: "expires_at must be an RFC3339 UTC timestamp"}
	}
	parsed = parsed.UTC()
	delta := parsed.Sub(now.UTC())
	if refuse && (delta < gtdMinOffset || delta > gtdMaxOffset) {
		return nil, fieldRefusal(orderv1.ErrorCode_ERROR_CODE_INVALID_TIME_IN_FORCE, "expires_at must be between 1 second and 30 days after validation", path, "range")
	}
	return timestamppb.New(parsed), nil
}

// FormatExpireAt encodes a proto timestamp as RFC3339 UTC, or empty when unset.
func FormatExpireAt(ts *timestamppb.Timestamp) string {
	if ts == nil || !ts.IsValid() {
		return ""
	}
	t := ts.AsTime().UTC()
	if t.Nanosecond() == 0 {
		return t.Format(time.RFC3339)
	}
	return t.Format(time.RFC3339Nano)
}

// ParseOptionalSubaccountID parses an optional sub-account ID to uint64, nil
// only when value is nil. A supplied ID, empty or blank included, is read as
// ParseAccountID does and refused when it is no non-zero public ID.
func ParseOptionalSubaccountID(value *string) (*uint64, error) {
	if value == nil {
		return nil, nil
	}
	parsed, err := ParseAccountID(*value, "sub_account_id")
	if err != nil {
		return nil, err
	}
	return &parsed, nil
}

// QuantityScaleForSymbol returns quantity scale from the spot catalog.
//
// It does not silently fall back to scale 8 when catalogs or symbol are missing
// or unhydrated; write paths that encode decimal quantities must fail loudly.
func QuantityScaleForSymbol(c *catalogs.Manager, symbol *string) (int, error) {
	if c == nil || symbol == nil || *symbol == "" {
		return 0, &errors.ValidationError{Msg: "quantity scale requires catalogs and symbol"}
	}
	scale, ok := c.BaseQuantityScaleForSymbol(*symbol)
	if !ok {
		return 0, &errors.ValidationError{
			Msg: "quantity scale for " + *symbol + " is unavailable; call WaitForCatalogs before placing orders, or pass a scaled Quantity",
		}
	}
	return scale, nil
}

// QuoteQuantityScaleForSymbol returns quote quantity scale from the spot catalog.
//
// Quote-debit budgets must use this scale. It does not fall back to base scale.
func QuoteQuantityScaleForSymbol(c *catalogs.Manager, symbol *string) (int, error) {
	if c == nil || symbol == nil || *symbol == "" {
		return 0, &errors.ValidationError{Msg: "quote quantity scale requires catalogs and symbol"}
	}
	scale, ok := c.QuoteQuantityScaleForSymbol(*symbol)
	if !ok {
		return 0, &errors.ValidationError{
			Msg: "quote quantity scale for " + *symbol + " is unavailable; call WaitForCatalogs before placing quote-budget orders",
		}
	}
	return scale, nil
}

// itemChecks says which of an order's own mistakes an encoder refuses before
// sending. The API answers most mistakes of a batch item on that item alone,
// a rejected result naming the field, while the batch's other items proceed:
// a batch encoder sends those for the API to answer, so one bad item does not
// keep the others from being placed. What the wire can't carry as the caller
// wrote it (an unknown label, two values of one oneof, a malformed decimal or
// one finer than its scale, a field the execution has no slot for) is
// refused before sending on every path.
type itemChecks uint8

const (
	// refuseItemMistakes refuses every mistake the SDK can see: create,
	// preview and modify.
	refuseItemMistakes itemChecks = iota
	// sendReplaceItemMistakes sends a batch replace item's trailing stop
	// with no distance, or with a 10000 bps slippage cap, which the API
	// answers on the item once it knows the order's side.
	sendReplaceItemMistakes
	// sendCreateItemMistakes sends every mistake of a batch create item the
	// API answers on the item, those of sendReplaceItemMistakes included.
	sendCreateItemMistakes
)

// orderChecks are an order encoder's checks: mode, the mistakes it refuses
// before sending, and the refusals of those it holds until the API's one
// order check has found no mistake with a precise code. These are the first
// mistake of the order's shape, which the API answers with
// ERROR_CODE_VALIDATION_ERROR, and the first mistake it checks after the
// order check (one marked by handlerCheck), which answers last.
//
// With request set they are a modify's or batch replace's checks, which the
// API's request validation answers: a held shape refusal answers only when
// no mistake with a precise code of that validation (requestCheckRefusal)
// follows.
type orderChecks struct {
	mode           itemChecks
	request        bool
	shape, handler error
	// grid is the first refusal of a value off the pair's grid, gridRank its
	// place in the order the API checks the grid in (see gridRank).
	grid     error
	gridRank gridRank
	// sent is the first mistake of a batch create item that is sent as
	// written for the API to answer on the item. When a later field makes
	// the item one the wire can't carry, the item is refused before sending,
	// and the API, which checks that mistake first, answers it.
	sent error
}

// keepSent holds err, the refusal of a batch create item's mistake that is
// sent as written, unless an earlier one is held.
func (c *orderChecks) keepSent(err error) {
	if c.sent == nil {
		c.sent = err
	}
}

// gridRank orders the API's check of an order's values against the pair's
// grid, which comes after its one order check: the limit price, then the
// attached legs' prices, then a trailing stop's maximum below its activation
// price, then the quantity's step.
type gridRank uint8

const (
	gridLimitPrice gridRank = iota
	gridLegPrice
	gridTrailingMaximum
	gridQuantity
)

// gridPlaceholder stands for a value held as off the pair's grid while the
// other checks run on, as the API's REST conversion of a decimal finer than
// its scale does: positive and in range, it lets no other check refuse the
// value. The order is never sent with it: the held refusal answers.
const gridPlaceholder = 1

// keepGrid holds err, the refusal of a value off the pair's grid at rank: a
// mistake of the order check answers before it, and one the API checks
// earlier in the grid answers instead.
func (c *orderChecks) keepGrid(err error, rank gridRank) {
	if c.grid == nil || rank < c.gridRank {
		c.grid, c.gridRank = err, rank
	}
}

// refuses reports whether the encoder refuses the mistakes the API answers
// on a batch create item, as every encoder but a batch create item's does.
func (c *orderChecks) refuses() bool {
	return c.mode != sendCreateItemMistakes
}

// holdShape holds err, the refusal of a mistake of the order's shape: a
// later refusal with a precise code answers before it.
func (c *orderChecks) holdShape(err error) {
	if c.shape == nil {
		c.shape = err
	}
}

// holdValidation holds err when it refuses a mistake the API's request
// validation answers with ERROR_CODE_VALIDATION_ERROR, and returns nil for
// the checks to run on; any other error is returned as it is.
func (c *orderChecks) holdValidation(err error) error {
	var validation *errors.ValidationError
	if !stderrors.As(err, &validation) || validation.Code != orderv1.ErrorCode_ERROR_CODE_VALIDATION_ERROR.String() ||
		stderrors.Is(err, refusalfault.ErrHandlerCheck) {
		return err
	}
	c.holdShape(err)
	return nil
}

// keep holds err when it is the refusal of a mistake the API checks after
// the order check (marked by handlerCheck), and reports whether it was one.
// The first one held answers, except that on a batch replace item a mistake
// of the item's shape answers before one held earlier that is not
// (heldBefore).
func (c *orderChecks) keep(err error) bool {
	if !stderrors.Is(err, refusalfault.ErrHandlerCheck) {
		return false
	}
	if c.handler == nil || (c.mode == sendReplaceItemMistakes && heldBefore(err, c.handler)) {
		c.handler = err
	}
	return true
}

// heldBefore reports whether err, a batch replace item's refusal the API's
// handler answers, answers before held, one held earlier: the handler checks
// every item's shape (refusalfault.ErrItemShape) before any item's values
// against the pair's grid, and refuses the whole request for it.
func heldBefore(err, held error) bool {
	return stderrors.Is(err, refusalfault.ErrItemShape) && !stderrors.Is(held, refusalfault.ErrItemShape)
}

// settle is the refusal of an order whose checks found nothing to refuse at
// once: the held shape refusal, else the held grid refusal, else the held
// later one, nil for none.
func (c *orderChecks) settle() error {
	switch {
	case c.shape != nil:
		return c.shape
	case c.grid != nil:
		return c.grid
	}
	return c.handler
}

// answer is the refusal of an order whose checks stopped at err. Only a
// refusal with a code the API's order check answers comes before a held shape
// or grid refusal. One the API answers later, such as a quantity or display finer
// than the pair's step, and one of the SDK's own, which names no code and no
// field, answer after a refusal already held, as when every refusal was
// returned where it was found.
func (c *orderChecks) answer(err error) error {
	switch {
	case c.sent != nil:
		return c.sent
	case c.shape != nil && !c.answersFirst(err):
		return c.shape
	case c.grid != nil && !orderCheckRefusal(err):
		return c.grid
	case c.handler != nil && sdkOnlyRefusal(err):
		return c.handler
	}
	return err
}

// answersFirst reports whether err, a refusal found after a held shape
// refusal, answers before it: on an order one with a code of the API's order
// check, on a modify or batch replace one with a precise code of its request
// validation.
func (c *orderChecks) answersFirst(err error) bool {
	if c.request {
		return requestCheckRefusal(err)
	}
	return orderCheckRefusal(err)
}

// requestCheckCodes are the precise codes a modify's or batch replace's
// request validation answers for a field's mistake, as the API's one order
// check names them (ordercheck.Code of the violation's path and rule): any of
// them answers before ERROR_CODE_VALIDATION_ERROR,
// the code of the request's shape (no change, no key, a malformed request
// ID, an OCO without its legs, a symbol ID of 0, two batch items with one
// target).
var requestCheckCodes = map[string]bool{}

func init() {
	for _, code := range []orderv1.ErrorCode{
		orderv1.ErrorCode_ERROR_CODE_INVALID_ORDER_ID,
		orderv1.ErrorCode_ERROR_CODE_INVALID_CLIENT_ORDER_ID,
		orderv1.ErrorCode_ERROR_CODE_BAD_PRICE,
		orderv1.ErrorCode_ERROR_CODE_BAD_QTY,
		orderv1.ErrorCode_ERROR_CODE_TRIGGER_PRICE_INVALID,
		orderv1.ErrorCode_ERROR_CODE_TRAILING_DISTANCE_INVALID,
		orderv1.ErrorCode_ERROR_CODE_SLIPPAGE_TICKS_INVALID,
		orderv1.ErrorCode_ERROR_CODE_SLIPPAGE_BPS_INVALID,
		orderv1.ErrorCode_ERROR_CODE_MAX_SLIPPAGE_INVALID,
		orderv1.ErrorCode_ERROR_CODE_TRIGGER_BUY_REQUIRES_LIMIT,
	} {
		requestCheckCodes[code.String()] = true
	}
}

// requestCheckRefusal reports whether err refuses a mistake with a precise
// code of a modify's or batch replace's request validation, which names the
// field's violation. One the API's handler checks after it (marked by
// handlerCheck) does not, nor one that can't be put on the wire (a label
// the contract has no value for, an order ID that is no public ID), which
// names no violation and answers where it is met: after a held shape.
func requestCheckRefusal(err error) bool {
	var validation *errors.ValidationError
	return stderrors.As(err, &validation) && requestCheckCodes[validation.Code] && len(validation.Violations) > 0 &&
		!stderrors.Is(err, refusalfault.ErrHandlerCheck)
}

// orderCheckCodes are the codes of the API's one order check, which answers
// an order's fields before the pair and the account are consulted.
var orderCheckCodes = map[string]bool{}

func init() {
	for _, code := range []orderv1.ErrorCode{
		orderv1.ErrorCode_ERROR_CODE_VALIDATION_ERROR,
		orderv1.ErrorCode_ERROR_CODE_INVALID_SIDE,
		orderv1.ErrorCode_ERROR_CODE_BAD_QTY,
		orderv1.ErrorCode_ERROR_CODE_INVALID_CLIENT_ORDER_ID,
		orderv1.ErrorCode_ERROR_CODE_FEE_ASSET_NOT_ALLOWED,
		orderv1.ErrorCode_ERROR_CODE_INVALID_STP_MODE,
		orderv1.ErrorCode_ERROR_CODE_INVALID_ORDER_TYPE,
		orderv1.ErrorCode_ERROR_CODE_INVALID_TIME_IN_FORCE,
		orderv1.ErrorCode_ERROR_CODE_BAD_PRICE,
		orderv1.ErrorCode_ERROR_CODE_MAX_SLIPPAGE_INVALID,
		orderv1.ErrorCode_ERROR_CODE_INVALID_PEG,
		orderv1.ErrorCode_ERROR_CODE_TRIGGER_PRICE_INVALID,
		orderv1.ErrorCode_ERROR_CODE_TRIGGER_PRICE_SOURCE_UNSUPPORTED,
		orderv1.ErrorCode_ERROR_CODE_TRAILING_DISTANCE_INVALID,
		orderv1.ErrorCode_ERROR_CODE_SLIPPAGE_TICKS_INVALID,
		orderv1.ErrorCode_ERROR_CODE_SLIPPAGE_BPS_INVALID,
		orderv1.ErrorCode_ERROR_CODE_TRIGGER_ACTIVATION_PRICE_INVALID,
		orderv1.ErrorCode_ERROR_CODE_TRIGGER_BUY_REQUIRES_LIMIT,
		orderv1.ErrorCode_ERROR_CODE_TRAILING_LIMIT_PRICE_BUY_ONLY,
	} {
		orderCheckCodes[code.String()] = true
	}
}

// orderCheckRefusal reports whether err refuses a mistake with a code of the
// API's order check.
func orderCheckRefusal(err error) bool {
	var validation *errors.ValidationError
	return stderrors.As(err, &validation) && orderCheckCodes[validation.Code]
}

// OrderIntentToProto encodes the transport-independent OrderIntent shared by
// single and batch create. The flat public params (order_type/tif/post_only)
// are mapped onto the appropriate execution variant.
//
// quoteQuantityScale is required when MaxQuoteDebitScaled or
// QuoteProceedsScaled is set; otherwise it is ignored.
func OrderIntentToProto(req models.CreateOrderRequest, quantityScale, quoteQuantityScale int) (*orderv1.OrderIntent, error) {
	return orderIntentToProto(req, quantityScale, quoteQuantityScale, refuseItemMistakes)
}

// orderIntentToProto is OrderIntentToProto refusing the mistakes mode
// names. With sendCreateItemMistakes it encodes a batch create item: a
// mistake the API answers on the item is sent as written.
func orderIntentToProto(req models.CreateOrderRequest, quantityScale, quoteQuantityScale int, mode itemChecks) (*orderv1.OrderIntent, error) {
	checks := &orderChecks{mode: mode}
	intent, err := encodeOrderIntent(req, quantityScale, quoteQuantityScale, checks)
	if err != nil {
		return nil, checks.answer(err)
	}
	if held := checks.settle(); held != nil {
		return nil, held
	}
	return intent, nil
}

// encodeOrderIntent is orderIntentToProto's encoding, with the refusals the
// API answers after a precise one held in checks.
//
// The checks follow the one order check the API applies to a create, a
// preview and a batch create item: symbol_id, side, sizing, client_order_id,
// fee asset, STP, the execution, ioc_only, the limit price, the peg,
// allow_borrow, then attached risk. A refusal with a precise code answers at once. A mistake of
// the order's shape, which the API answers with ERROR_CODE_VALIDATION_ERROR
// (no size, a quote size's side or attached risk, no order type, ioc_only,
// attached risk on an order that may borrow, an OCO without its legs), is held: it answers only if no precise refusal
// follows. A mistake that can't be put on the wire, such as an unknown side
// or order type label, is refused where it is met. A missing side, size or
// order type is refused where the API checks the side, the sizing and the
// execution it leaves unset.
func encodeOrderIntent(req models.CreateOrderRequest, quantityScale, quoteQuantityScale int, checks *orderChecks) (*orderv1.OrderIntent, error) {
	refuse := checks.refuses()
	var symbolID uint32
	if req.SymbolID != nil {
		symbolID = *req.SymbolID
	}
	if symbolID == 0 {
		// The order check's rule, answered with its own message. A batch
		// create item without one is sent, for the API to answer on the item.
		refused := localrefusal.Own(orderv1.ErrorCode_ERROR_CODE_SYMBOL_REQUIRED, "orders.create requires a resolved non-zero symbol_id", "order.symbol_id", "required")
		if refuse {
			return nil, refused
		}
		checks.keepSent(refused)
	}
	side := orderv1.Side_SIDE_UNSPECIFIED
	if req.Side == "" {
		if refuse {
			return nil, localrefusal.Own(orderv1.ErrorCode_ERROR_CODE_INVALID_SIDE, "orders.create requires side 'buy' or 'sell'", "order.side", "required")
		}
	} else {
		known, ok := orderSideToProto[strings.ToLower(req.Side)]
		if !ok {
			return nil, fieldRefusal(orderv1.ErrorCode_ERROR_CODE_INVALID_SIDE, "side must be 'buy' or 'sell'", "order.side", "defined")
		}
		side = known
	}
	orderType := strings.ToLower(req.OrderType)
	if orderType != "" && orderType != "limit" && orderType != "market" {
		return nil, refusal(orderv1.ErrorCode_ERROR_CODE_INVALID_ORDER_TYPE, "order_type must be 'limit' or 'market'")
	}
	symbol := ""
	if req.Symbol != nil {
		symbol = *req.Symbol
	}
	intent := &orderv1.OrderIntent{
		SymbolId:    symbolID,
		Side:        side,
		FeeAsset:    orderv1.FeeAsset_QUOTE,
		AllowBorrow: req.AllowBorrow,
	}
	hasQty := req.Qty.IsSet()
	hasQuoteBudget := req.MaxQuoteDebitScaled.IsSet()
	hasQuoteProceeds := req.QuoteProceedsScaled.IsSet()
	sizings := 0
	for _, set := range []bool{hasQty, hasQuoteBudget, hasQuoteProceeds} {
		if set {
			sizings++
		}
	}
	if sizings > 1 || (sizings == 0 && refuse) {
		const msg = "orders.create requires exactly one of qty, max_quote_debit_scaled or quote_proceeds_scaled"
		if sizings > 1 {
			// Several sizings can't be put on the wire: the contract's sizing
			// is a oneof.
			return nil, &errors.ValidationError{Msg: msg}
		}
		// The API's order handler answers it, with its own message.
		checks.holdShape(localrefusal.OwnSchema(&errors.ValidationError{Msg: msg}, "order.sizing", "required"))
	}
	// A quote amount is read before its side rule, as CreateOrder reads
	// it: an amount of 0 is refused with ERROR_CODE_BAD_QTY whatever the
	// side.
	switch {
	case hasQty:
		if err := negativeAmount(req.Qty, "qty"); err != nil {
			return nil, codedNotPositive(err, orderv1.ErrorCode_ERROR_CODE_BAD_QTY, "order.base_qty_scaled")
		}
		qty, err := orderQtyScaled(req.Qty, quantityScale, "qty", symbol, req.SymbolID)
		if grid := gridField(err, orderv1.ErrorCode_ERROR_CODE_QTY_STEP_SIZE, "order.base_qty_scaled", "step_size"); grid != nil {
			// Finer than the scale: off the pair's step, which the API checks
			// after the order check, the quantity last. The held value is a
			// placeholder (gridPlaceholder) the order is never sent with.
			checks.keepGrid(grid, gridQuantity)
			qty = gridPlaceholder
		} else if err != nil {
			refused := codedNotPositive(err, orderv1.ErrorCode_ERROR_CODE_BAD_QTY, "order.base_qty_scaled")
			if qty, err = sentNotPositive(err, req.Qty, refuse); err != nil {
				return nil, refused
			}
			checks.keepSent(refused)
		}
		intent.Sizing = &orderv1.OrderIntent_BaseQtyScaled{BaseQtyScaled: qty}
	case hasQuoteBudget:
		if err := negativeAmount(req.MaxQuoteDebitScaled, "max_quote_debit_scaled"); err != nil {
			return nil, codedNotPositive(err, orderv1.ErrorCode_ERROR_CODE_BAD_QTY, "order.max_quote_debit_scaled")
		}
		budget, err := ResolveQuoteQtyScaled(req.MaxQuoteDebitScaled, quoteQuantityScale, "max_quote_debit_scaled", symbol, req.SymbolID)
		if err != nil {
			refused := codedNotPositive(err, orderv1.ErrorCode_ERROR_CODE_BAD_QTY, "order.max_quote_debit_scaled")
			if budget, err = sentNotPositive(err, req.MaxQuoteDebitScaled, refuse); err != nil {
				return nil, refused
			}
			checks.keepSent(refused)
		}
		if side != orderv1.Side_BUY && refuse {
			checks.holdShape(schemaError("max_quote_debit_scaled is only valid for buy orders", "order.max_quote_debit_scaled", "buy_only"))
		}
		intent.Sizing = &orderv1.OrderIntent_MaxQuoteDebitScaled{MaxQuoteDebitScaled: budget}
	case hasQuoteProceeds:
		if err := negativeAmount(req.QuoteProceedsScaled, "quote_proceeds_scaled"); err != nil {
			return nil, codedNotPositive(err, orderv1.ErrorCode_ERROR_CODE_BAD_QTY, "order.quote_proceeds_scaled")
		}
		target, err := ResolveQuoteQtyScaled(req.QuoteProceedsScaled, quoteQuantityScale, "quote_proceeds_scaled", symbol, req.SymbolID)
		if err != nil {
			refused := codedNotPositive(err, orderv1.ErrorCode_ERROR_CODE_BAD_QTY, "order.quote_proceeds_scaled")
			if target, err = sentNotPositive(err, req.QuoteProceedsScaled, refuse); err != nil {
				return nil, refused
			}
			checks.keepSent(refused)
		}
		if side != orderv1.Side_SELL && refuse {
			checks.holdShape(schemaError("quote_proceeds_scaled is only valid for sell orders", "order.quote_proceeds_scaled", "sell_only"))
		}
		if req.AttachedRisk != nil && refuse {
			checks.holdShape(schemaError("quote_proceeds_scaled cannot carry attached_risk", "order.quote_proceeds_scaled", "no_attached_risk"))
		}
		intent.Sizing = &orderv1.OrderIntent_QuoteProceedsScaled{QuoteProceedsScaled: target}
	}
	clientOrderID, err := optionalNewClientOrderID(req.ClientOrderID, "client_order_id", "order.client_order_id")
	if err != nil {
		// Its format, length and reserved prefix are the API's to answer on
		// the item, so it is sent as given; a string that is no UTF-8 can't
		// be put on the wire, and a blank one is refused everywhere.
		sent := *req.ClientOrderID
		switch {
		case blankClientOrderID(sent, "client_order_id") != nil:
			return nil, err
		case refuse && checks.keep(err):
			// The reserved trigger prefix: the account cell refuses it after
			// the order check, so it answers after the order's other
			// mistakes.
		case refuse || !utf8.ValidString(sent):
			return nil, err
		default:
			checks.keepSent(err)
		}
		clientOrderID = &sent
	}
	if clientOrderID != nil {
		intent.ClientOrderId = *clientOrderID
	}
	if req.FeeAsset != nil {
		feeAsset, ok := feeAssetToProto[strings.ToLower(*req.FeeAsset)]
		if !ok {
			return nil, fieldRefusal(orderv1.ErrorCode_ERROR_CODE_INVALID_FEE_ASSET, "fee_asset must be quote or base", "order.fee_asset", "defined")
		}
		if feeAsset == orderv1.FeeAsset_BASE && side != orderv1.Side_BUY && refuse {
			return nil, fieldRefusal(orderv1.ErrorCode_ERROR_CODE_FEE_ASSET_NOT_ALLOWED, "fee_asset=base is only valid for buy orders", "order.fee_asset", "sell_quote_only")
		}
		intent.FeeAsset = feeAsset
	}
	if req.SelfTradePreventionMode != nil {
		mode, ok := selfTradePreventionModeToProto[strings.ToLower(*req.SelfTradePreventionMode)]
		if !ok {
			return nil, fieldRefusal(orderv1.ErrorCode_ERROR_CODE_INVALID_STP_MODE, "self_trade_prevention_mode must be expire_taker, expire_maker, expire_both, or decrement", "order.self_trade_prevention_mode", "defined")
		}
		intent.SelfTradePreventionMode = mode
	}
	// The order type selects the execution, which carries the price, the
	// time in force and the market settings: without it they are not read.
	// A batch item with none of them goes without an execution, for the API
	// to answer; one with any has nowhere to put them.
	if orderType == "" {
		// The API's order handler answers it, with its own message.
		noExecution := localrefusal.OwnSchema(&errors.ValidationError{Msg: "orders.create requires order_type 'limit' or 'market'"}, "order.execution", "required")
		switch {
		case refuse:
			checks.holdShape(noExecution)
		case hasExecutionFields(req):
			return nil, noExecution
		}
	} else if err := applyExecution(intent, req, orderType, side, quantityScale, symbol, checks); err != nil {
		return nil, err
	}
	if req.Peg != nil {
		peg, err := orderPegToProto(*req.Peg, orderType, hasQty, req.AttachedRisk != nil, refuse)
		if err != nil {
			return nil, err
		}
		intent.Peg = peg
	}
	if req.AllowBorrow && req.AttachedRisk != nil && refuse {
		checks.holdShape(schemaError("an order that may borrow cannot carry attached risk", "order.allow_borrow", "no_attached_risk"))
	}
	risk, err := encodeRiskPolicy(req.AttachedRisk, "attached_risk", symbol, checks)
	if err != nil {
		return nil, err
	}
	if refuse {
		if err := validateTrailingLimitForSide(risk, side, "attached_risk"); err != nil {
			return nil, err
		}
	} else if err := trailingNoMaximumError(req.AttachedRisk, risk, side, "attached_risk"); err != nil {
		return nil, err
	}
	intent.AttachedRisk = risk
	return intent, nil
}

// hasExecutionFields reports whether req sets a field only an execution
// carries: its price, time in force, expiry, post_only, display quantity,
// or a market order's reference price or slippage cap.
func hasExecutionFields(req models.CreateOrderRequest) bool {
	return (req.Price != nil && req.Price.IsSet()) || req.TIF != nil ||
		(req.ExpiresAt != nil && strings.TrimSpace(*req.ExpiresAt) != "") || req.PostOnly ||
		(req.DisplayQty != nil && req.DisplayQty.IsSet()) ||
		(req.MarketClientRefPrice != nil && req.MarketClientRefPrice.IsSet()) ||
		req.MaxSlippageTicks != nil || req.MaxSlippageBps != nil
}

// sentNotPositive is the value a quantity that is not positive (err is
// refusalfault.ErrNotPositive) is sent as when refuse is false: the scaled
// value as given, or 0 for a decimal, the only one the strict grammar reads
// as not positive. Any other error, and every error when refuse is true, is
// returned.
func sentNotPositive(err error, in models.QtyInput, refuse bool) (int64, error) {
	if refuse || !stderrors.Is(err, refusalfault.ErrNotPositive) {
		return 0, err
	}
	if scaled, ok := in.ScaledValue(); ok {
		return scaled.Scaled(), nil
	}
	return 0, nil
}

// applyExecution sets the execution of orderType ("limit" or "market") on
// intent, with its price, time in force and settings, checked as CreateOrder
// checks them: the execution, ioc_only, the limit price, then the display
// quantity. A mistake of the order's shape (ioc_only) and one the API checks
// after the order check (a sell's slippage cap of 10000) are held in checks.
// When checks does not refuse them, the mistakes the API answers on a batch
// item are sent as written.
func applyExecution(intent *orderv1.OrderIntent, req models.CreateOrderRequest, orderType string, side orderv1.Side, quantityScale int, symbol string, checks *orderChecks) error {
	refuse := checks.refuses()
	hasPrice := req.Price != nil && req.Price.IsSet()
	// A market order takes no price, whatever its value: refuse it as set
	// before reading it. The contract has no code for this mistake.
	if orderType == "market" && hasPrice {
		return &errors.ValidationError{
			Msg: "price is not valid for market orders; use market_client_ref_price for a reservation reference",
		}
	}
	// A limit price that is missing or not positive is refused after the
	// execution and ioc_only checks, where CreateOrder checks it.
	var priceTicks int64
	var priceRefusal error
	var negativePrice error
	if hasPrice {
		negativePrice = negativeAmount(*req.Price, "price")
	}
	if negativePrice != nil {
		// A negative price can't be sent as written, so even a batch create
		// item refuses it here, where a price of 0 is sent for the API to
		// answer on the item.
		priceRefusal = limitPriceRefusal(negativePrice, req.TIF)
	} else if hasPrice {
		ticks, err := orderPriceTicks(*req.Price, "price", symbol)
		if grid := gridField(err, orderv1.ErrorCode_ERROR_CODE_PRICE_TICK_SIZE, limitPricePath(req.TIF), "tick_size"); grid != nil {
			// Finer than a tick: off the pair's tick, which the API checks
			// after the order check, the limit price first.
			checks.keepGrid(grid, gridLimitPrice)
			ticks = gridPlaceholder
		} else if err != nil {
			return err
		}
		if ticks <= 0 {
			refused := limitPriceRefusal(refusalfault.New("price must be positive", refusalfault.ErrNotPositive), req.TIF)
			if refuse {
				priceRefusal = refused
			} else {
				checks.keepSent(refused)
			}
		}
		priceTicks = ticks
	}
	tif := ""
	if req.TIF != nil {
		tif = strings.ToLower(*req.TIF)
		if tif != "gtc" && tif != "ioc" && tif != "fok" && tif != "gtd" {
			return refusal(orderv1.ErrorCode_ERROR_CODE_INVALID_TIME_IN_FORCE, "tif must be one of 'gtc', 'ioc', 'fok', or 'gtd'")
		}
	}
	if req.ExpiresAt != nil && strings.TrimSpace(*req.ExpiresAt) != "" && tif != "gtd" {
		return refusal(orderv1.ErrorCode_ERROR_CODE_INVALID_TIME_IN_FORCE, "expires_at is only valid for limit GTD orders")
	}

	switch orderType {
	case "market":
		// The contract's only market execution is MarketIoc: "Market orders
		// always execute as immediate-or-cancel". Any other time in force is
		// refused, never sent as IOC.
		if tif != "" && tif != "ioc" {
			return refusal(orderv1.ErrorCode_ERROR_CODE_INVALID_TIME_IN_FORCE, "tif='"+tif+"' is only valid for limit orders")
		}
		if req.PostOnly {
			return refusal(orderv1.ErrorCode_ERROR_CODE_POST_ONLY_LIMIT_ONLY, "post_only is not supported for market orders")
		}
		market := &orderv1.MarketIoc{}
		if req.MarketClientRefPrice != nil && req.MarketClientRefPrice.IsSet() {
			ticks, err := marketClientRefPriceTicks(*req.MarketClientRefPrice, symbol)
			if err != nil {
				return err
			}
			market.ClientRefPriceTicks = &ticks
		}
		// A sell's cap of 10000, which the API refuses after its order
		// check, is held.
		if err := applyMarketMaxSlippage(market, side, req.MaxSlippageTicks, req.MaxSlippageBps, refuse); err != nil && !checks.keep(err) {
			return err
		}
		intent.Execution = &orderv1.OrderIntent_MarketIoc{MarketIoc: market}
	case "limit":
		if req.MaxSlippageTicks != nil || req.MaxSlippageBps != nil {
			return &errors.ValidationError{Msg: "max_slippage_ticks and max_slippage_bps are only valid for market orders"}
		}
		if req.MarketClientRefPrice != nil && req.MarketClientRefPrice.IsSet() {
			return &errors.ValidationError{Msg: "market_client_ref_price is only valid for market orders"}
		}
		if !hasPrice && refuse {
			// A limit order without a price would carry a price of 0.
			priceRefusal = limitPriceRefusal(refusalfault.New("limit orders require price", refusalfault.ErrNotPositive), req.TIF)
		}
		switch tif {
		case "ioc":
			if req.PostOnly {
				return refusal(orderv1.ErrorCode_ERROR_CODE_INVALID_ORDER_FLAGS, "post_only is not supported for ioc limit orders")
			}
			intent.Execution = &orderv1.OrderIntent_LimitIoc{LimitIoc: &orderv1.LimitIoc{PriceTicks: priceTicks}}
		case "fok":
			if req.PostOnly {
				return refusal(orderv1.ErrorCode_ERROR_CODE_INVALID_ORDER_FLAGS, "post_only is not supported for fok limit orders")
			}
			intent.Execution = &orderv1.OrderIntent_LimitFok{LimitFok: &orderv1.LimitFok{PriceTicks: priceTicks}}
		case "gtd":
			expires := ""
			if req.ExpiresAt != nil {
				expires = *req.ExpiresAt
			}
			expireAt, err := parseGTDExpireAt(expires, time.Now(), refuse)
			if err != nil {
				return err
			}
			intent.Execution = &orderv1.OrderIntent_LimitGtd{LimitGtd: &orderv1.LimitGtd{
				PriceTicks: priceTicks,
				PostOnly:   req.PostOnly,
				ExpireAt:   expireAt,
			}}
		default: // gtc or unspecified
			intent.Execution = &orderv1.OrderIntent_LimitGtc{LimitGtc: &orderv1.LimitGtc{PriceTicks: priceTicks, PostOnly: req.PostOnly}}
		}
	}
	if refuse && req.MaxQuoteDebitScaled.IsSet() && orderType == "limit" && tif != "ioc" {
		checks.holdShape(schemaError("max_quote_debit_scaled is only valid for buy market or limit IOC orders", "order.max_quote_debit_scaled", "ioc_only"))
	}
	if refuse && req.QuoteProceedsScaled.IsSet() && orderType == "limit" && tif != "ioc" {
		checks.holdShape(schemaError("quote_proceeds_scaled is only valid for sell market or limit IOC orders", "order.quote_proceeds_scaled", "ioc_only"))
	}
	if priceRefusal != nil {
		return priceRefusal
	}
	if req.DisplayQty != nil && req.DisplayQty.IsSet() {
		if path := displayQtyPath(intent); path != "" && negativeAmount(*req.DisplayQty, "display_qty") != nil {
			// The order check's non_negative rule, a mistake of the order's
			// shape: a precise mistake answers before it. A signed decimal
			// can't be put on the wire.
			refused := schemaError("display_qty must be non-negative", path, "non_negative")
			if !refuse {
				return refused
			}
			checks.holdShape(refused)
			return nil
		}
		display, err := resolveDisplayQty(*req.DisplayQty, orderType, tif, quantityScale, symbol, req.SymbolID)
		if err != nil {
			return err
		}
		switch execution := intent.Execution.(type) {
		case *orderv1.OrderIntent_LimitGtc:
			execution.LimitGtc.DisplayQtyScaled = display
		case *orderv1.OrderIntent_LimitGtd:
			execution.LimitGtd.DisplayQtyScaled = display
		}
	}
	return nil
}

// displayQtyPath is the field path of the display quantity intent's
// execution carries, "" for an execution that carries none.
func displayQtyPath(intent *orderv1.OrderIntent) string {
	switch intent.Execution.(type) {
	case *orderv1.OrderIntent_LimitGtc:
		return "order.limit_gtc.display_qty_scaled"
	case *orderv1.OrderIntent_LimitGtd:
		return "order.limit_gtd.display_qty_scaled"
	}
	return ""
}

// resolveDisplayQty encodes an iceberg display quantity. Only limit GTC and
// GTD orders carry one (ERROR_CODE_ICEBERG_NOT_ALLOWED otherwise), and one
// finer than the pair's quantity scale is refused with
// ERROR_CODE_ICEBERG_DISPLAY_INVALID; the API checks it against the order
// and the pair.
func resolveDisplayQty(in models.QtyInput, orderType, tif string, quantityScale int, symbol string, symbolID *uint32) (int64, error) {
	if orderType != "limit" || (tif != "" && tif != "gtc" && tif != "gtd") {
		return 0, refusal(orderv1.ErrorCode_ERROR_CODE_ICEBERG_NOT_ALLOWED, "display_qty is only valid for limit GTC or GTD orders")
	}
	display, err := ResolveQtyScaled(in, quantityScale, "display_qty", symbol, symbolID)
	if err != nil {
		return 0, codedTooPrecise(err, orderv1.ErrorCode_ERROR_CODE_ICEBERG_DISPLAY_INVALID)
	}
	if display <= 0 {
		return 0, &errors.ValidationError{Msg: "display_qty must be positive; leave it unset for a plain order"}
	}
	return display, nil
}

// limitPriceRefusal codes the refusal of a limit order's price that is
// missing or not positive (refusalfault.ErrNotPositive) with
// ERROR_CODE_BAD_PRICE, naming the price field of its execution
// (order.limit_gtc.price_ticks for GTC or no time in force). It names no
// field when the time in force is not one of gtc, ioc, fok or gtd. Any other
// error is returned as it is.
func limitPriceRefusal(err error, tif *string) error {
	if !stderrors.Is(err, refusalfault.ErrNotPositive) {
		return err
	}
	path := limitPricePath(tif)
	if path == "" {
		return coded(err, orderv1.ErrorCode_ERROR_CODE_BAD_PRICE)
	}
	return codedField(err, orderv1.ErrorCode_ERROR_CODE_BAD_PRICE, path, "positive")
}

// limitPricePath is the request path of a limit order's price for its time
// in force tif: order.limit_gtc.price_ticks for GTC or none, "" for a time in
// force that is not one of gtc, ioc, fok or gtd.
func limitPricePath(tif *string) string {
	execution := "limit_gtc"
	if tif != nil {
		switch label := strings.ToLower(*tif); label {
		case "gtc":
		case "ioc", "fok", "gtd":
			execution = "limit_" + label
		default:
			return ""
		}
	}
	return "order." + execution + ".price_ticks"
}

// gridField is err, a refusal of a value finer than its scale or a tick that
// carries code (QTY_STEP_SIZE or PRICE_TICK_SIZE), named as the API names a
// value off the pair's grid: the field at path with ruleID, step_size or
// tick_size, keeping the SDK's message; nil for any other error. With path
// empty the refusal keeps its code alone.
func gridField(err error, code orderv1.ErrorCode, path, ruleID string) error {
	var validation *errors.ValidationError
	if err == nil || !stderrors.As(err, &validation) || validation.Code != code.String() || len(validation.Violations) > 0 {
		return nil
	}
	if path == "" {
		return err
	}
	return fieldRefusal(code, validation.Msg, path, ruleID)
}

var pegReferenceToProto = map[string]orderv1.PegReference{
	"best_bid": orderv1.PegReference_BEST_BID,
	"best_ask": orderv1.PegReference_BEST_ASK,
}

// orderPegToProto encodes a static entry peg. The contract allows it only on
// limit orders sized by base quantity and without attached risk, with a book
// reference. A refusal carries ERROR_CODE_INVALID_PEG and names the field
// order.peg with the rule ID "combination". With refuse false (a batch create
// item) a peg on any order is sent for the API to answer on the item; an
// unknown reference, which the wire can't carry, is refused.
func orderPegToProto(peg models.OrderPeg, orderType string, baseSized, hasAttachedRisk, refuse bool) (*orderv1.StaticPeg, error) {
	combination := func(msg string) error {
		return fieldRefusal(orderv1.ErrorCode_ERROR_CODE_INVALID_PEG, msg, "order.peg", "combination")
	}
	reference, ok := pegReferenceToProto[strings.ToLower(strings.TrimSpace(peg.Reference))]
	if !ok {
		return nil, combination("peg.reference must be best_bid or best_ask")
	}
	switch {
	case !refuse:
	case orderType != "limit":
		return nil, combination("peg is only valid for limit orders")
	case !baseSized:
		return nil, combination("peg is only valid for orders sized by qty, not by a quote amount")
	case hasAttachedRisk:
		return nil, combination("peg is not valid with attached_risk")
	}
	return &orderv1.StaticPeg{Reference: reference, OffsetIncrements: peg.OffsetIncrements}, nil
}

// negativeAmount is the refusal of in, the order amount field, when it is a
// decimal for a negative number ("-1", "-0.5"): not positive
// (refusalfault.ErrNotPositive), as 0 is, rather than malformed. The strict
// decimal grammar has no sign, and only a minus sign directly followed by a
// well-formed decimal is a number; "- 1" or "-.5" stays malformed. nil for
// any other input.
func negativeAmount(in interface{ Decimal() (string, bool) }, field string) error {
	dec, ok := in.Decimal()
	if !ok {
		return nil
	}
	if magnitude, negative := strings.CutPrefix(strings.TrimSpace(dec), "-"); negative && strictDecimal.MatchString(magnitude) {
		return refusalfault.New(field+" must be positive", refusalfault.ErrNotPositive)
	}
	return nil
}

// marketClientRefPriceTicks resolves an explicit market client reference
// price, refusing it before sending with ERROR_CODE_BAD_PRICE unless it is
// positive, as the API refuses an explicit zero or negative reference.
func marketClientRefPriceTicks(in models.PriceInput, symbol string) (int64, error) {
	const field = "market_client_ref_price"
	notPositive := fieldRefusal(orderv1.ErrorCode_ERROR_CODE_BAD_PRICE, field+" must be positive", "order.market_ioc.client_ref_price_ticks", "positive")
	if dec, ok := in.Decimal(); ok {
		// The strict decimal grammar has no sign: name a negative number
		// as such rather than as malformed, whatever its scale or size.
		// Only a minus sign directly followed by a well-formed decimal is a
		// number; "- 1" or "-.5" stays malformed.
		if magnitude, negative := strings.CutPrefix(strings.TrimSpace(dec), "-"); negative && strictDecimal.MatchString(magnitude) {
			return 0, notPositive
		}
	}
	ticks, err := ResolvePriceTicks(in, field, symbol)
	if err != nil {
		return 0, err
	}
	if ticks <= 0 {
		return 0, notPositive
	}
	return ticks, nil
}

// applyMarketMaxSlippage sets a market order's optional slippage cap. Both
// units are refused with ERROR_CODE_SLIPPAGE_BOUNDS_CONFLICT, and a cap out of
// range with ERROR_CODE_MAX_SLIPPAGE_INVALID, naming its field. With refuse
// false (a batch create item) a cap out of range is sent as written, for the
// API to answer on the item; both units, which the wire can't carry, are
// refused.
func applyMarketMaxSlippage(market *orderv1.MarketIoc, side orderv1.Side, ticks *int64, bps *int32, refuse bool) error {
	if ticks != nil && bps != nil {
		return refusal(orderv1.ErrorCode_ERROR_CODE_SLIPPAGE_BOUNDS_CONFLICT, "market_ioc allows at most one of max_slippage_ticks or max_slippage_bps")
	}
	if ticks != nil {
		if *ticks <= 0 && refuse {
			return fieldRefusal(orderv1.ErrorCode_ERROR_CODE_MAX_SLIPPAGE_INVALID, "max_slippage_ticks must be positive", "order.market_ioc.max_slippage_ticks", "positive")
		}
		market.MaxSlippage = &orderv1.MarketIoc_MaxSlippageTicks{MaxSlippageTicks: *ticks}
	}
	if bps != nil {
		maxBps := MaxSlippageBpsLimit
		if side == orderv1.Side_SELL {
			maxBps = MaxSellingSlippageBps
		}
		if err := validateBpsAtMost("max_slippage_bps", *bps, false, maxBps); err != nil && refuse {
			refused := codedField(err, orderv1.ErrorCode_ERROR_CODE_MAX_SLIPPAGE_INVALID, "order.market_ioc.max_slippage_bps", "range")
			// A sell's 10000 is in the schema's range: the API refuses it
			// after the request's schema and sub-account.
			if *bps == MaxSlippageBpsLimit {
				return handlerCheck(refused)
			}
			return refused
		}
		market.MaxSlippage = &orderv1.MarketIoc_MaxSlippageBps{MaxSlippageBps: *bps}
	}
	return nil
}

// PreviewOrderToProto encodes the preview request from the same public input
// shape as create. Wire PreviewOrderRequest matches CreateOrderRequest:
// optional subaccount_id plus a full OrderIntent in order.
//
// The API checks a preview as it checks a create: the sub-account first, so
// a sub-account of 0 is refused before the order, then the order with
// create's checks, codes, field paths and rule IDs.
func PreviewOrderToProto(req models.CreateOrderRequest, quantityScale, quoteQuantityScale int) (*orderv1.PreviewOrderRequest, error) {
	sub, err := ParseOptionalSubaccountID(req.SubAccountID)
	if err != nil {
		return nil, err
	}
	intent, err := OrderIntentToProto(req, quantityScale, quoteQuantityScale)
	if err != nil {
		return nil, err
	}
	return &orderv1.PreviewOrderRequest{Order: intent, SubaccountId: sub}, nil
}

// CreateOrderToProto encodes create order request. CreateOrder checks the
// sub-account before the order, so a sub-account of 0 is refused first.
func CreateOrderToProto(req models.CreateOrderRequest, quantityScale, quoteQuantityScale int) (*orderv1.CreateOrderRequest, error) {
	sub, err := ParseOptionalSubaccountID(req.SubAccountID)
	if err != nil {
		return nil, err
	}
	intent, err := OrderIntentToProto(req, quantityScale, quoteQuantityScale)
	if err != nil {
		return nil, err
	}
	return &orderv1.CreateOrderRequest{Order: intent, SubaccountId: sub}, nil
}

// ModifyOrderToProto encodes modify order request.
func ModifyOrderToProto(
	symbol string,
	symbolID uint32,
	key models.OrderKey,
	subAccountID *string,
	requestID *string,
	newPrice *models.PriceInput,
	newQty *models.QtyInput,
	newAttachedRisk *models.AttachedRiskInput,
	clearAttachedRisk bool,
	behavior *string,
	newClientOrderID *string,
	quantityScale int,
) (*orderv1.ModifyOrderRequest, error) {
	sub, zero, err := writeSubaccount(subAccountID)
	if err != nil {
		return nil, err
	}
	proto, err := modifyOrderToProto(symbol, symbolID, key, requestID, newPrice, newQty, newAttachedRisk, clearAttachedRisk, behavior, newClientOrderID, quantityScale)
	if err := subaccountInPlace(err, zero); err != nil {
		return nil, err
	}
	proto.SubaccountId = sub
	return proto, nil
}

// modifyOrderToProto is ModifyOrderToProto without the sub-account.
//
// The API's request validation reports every mistake of the request and
// answers the first with a precise code (BAD_PRICE, INVALID_ORDER_ID, ...),
// so a mistake of the request's shape, ERROR_CODE_VALIDATION_ERROR (no
// change, no key, a malformed request ID, an OCO without its legs, a symbol
// ID of 0), is held and answers only when none follows.
func modifyOrderToProto(
	symbol string,
	symbolID uint32,
	key models.OrderKey,
	requestID *string,
	newPrice *models.PriceInput,
	newQty *models.QtyInput,
	newAttachedRisk *models.AttachedRiskInput,
	clearAttachedRisk bool,
	behavior *string,
	newClientOrderID *string,
	quantityScale int,
) (*orderv1.ModifyOrderRequest, error) {
	// A mistake of the request's shape and one the API's handler checks
	// after the request's fields (a value off the pair's grid, an attached
	// risk's handler rule) are held while the checks run on.
	checks := &orderChecks{request: true}
	proto, err := encodeModify(symbol, symbolID, key, requestID, newPrice, newQty, newAttachedRisk, clearAttachedRisk, behavior, newClientOrderID, quantityScale, checks)
	if err != nil {
		return nil, checks.answer(err)
	}
	if held := checks.settle(); held != nil {
		return nil, held
	}
	return proto, nil
}

// encodeModify is modifyOrderToProto's encoding, with the refusals of the
// request's shape and those the API's handler answers after the request's
// fields held in checks.
func encodeModify(
	symbol string,
	symbolID uint32,
	key models.OrderKey,
	requestID *string,
	newPrice *models.PriceInput,
	newQty *models.QtyInput,
	newAttachedRisk *models.AttachedRiskInput,
	clearAttachedRisk bool,
	behavior *string,
	newClientOrderID *string,
	quantityScale int,
	checks *orderChecks,
) (*orderv1.ModifyOrderRequest, error) {
	// The checks follow the order the API validates the request in: the
	// patch rule, the key oneof and its fields, then request_id,
	// new_price_ticks, new_qty_scaled, new_attached_risk, behavior,
	// new_client_order_id and symbol_id.
	if (newPrice == nil || !newPrice.IsSet()) && (newQty == nil || !newQty.IsSet()) && newAttachedRisk == nil && !clearAttachedRisk {
		checks.holdShape(schemaError("modify requires new_price, new_qty, new_attached_risk, and/or clear_attached_risk", "", "modify_order.patch_required"))
	}
	proto := &orderv1.ModifyOrderRequest{SymbolId: symbolID}
	if err := checks.holdValidation(ApplyOrderKeyToModify(proto, key)); err != nil {
		return nil, err
	}
	resolvedRequestID, err := writeRequestID(requestID, "mod")
	if err := checks.holdValidation(err); err != nil {
		return nil, err
	}
	proto.RequestId = resolvedRequestID
	if newPrice != nil && newPrice.IsSet() {
		ticks, err := positivePriceTicks(*newPrice, "new_price", symbol)
		if err != nil {
			if err := holdReplacementGrid(checks, err, "", "new_price_ticks", "tick_size"); err != nil {
				return nil, err
			}
			ticks = gridPlaceholder
		}
		proto.NewPriceTicks = &ticks
	}
	if newQty != nil && newQty.IsSet() {
		qty, err := orderQtyScaled(*newQty, quantityScale, "new_qty", symbol, &symbolID)
		if err != nil {
			if err := holdReplacementGrid(checks, err, "", "new_qty_scaled", "step_size"); err != nil {
				return nil, err
			}
			qty = gridPlaceholder
		}
		proto.NewQtyScaled = &qty
	}
	risk, err := ReplacementRiskPolicyToProto(newAttachedRisk, clearAttachedRisk, symbol)
	if err != nil && !checks.keep(err) && checks.holdValidation(err) != nil {
		return nil, err
	}
	proto.NewAttachedRisk = risk
	if behavior != nil {
		b, ok := modifyBehaviorToProto[strings.ToLower(*behavior)]
		if !ok {
			return nil, refusal(orderv1.ErrorCode_ERROR_CODE_INVALID_MODIFY_BEHAVIOR, "behavior must be amend_or_replace, amend_only, or replace_only")
		}
		proto.Behavior = b
	}
	validatedNewID, err := optionalClientOrderID(newClientOrderID, "new_client_order_id", "new_client_order_id")
	if err := checks.holdValidation(err); err != nil {
		return nil, err
	}
	if validatedNewID != nil {
		proto.NewClientOrderId = *validatedNewID
	}
	if symbolID == 0 {
		checks.holdShape(localrefusal.Contract(orderv1.ErrorCode_ERROR_CODE_VALIDATION_ERROR, "modify requires a resolved non-zero symbol_id", &orderv1.ModifyOrderRequest{}, "symbol_id", "uint32.gt"))
	}
	return proto, nil
}

// holdReplacementGrid is the refusal of a modify's or batch replace item's
// new price or new quantity, err from its resolution, at field (new_price_ticks
// or new_qty_scaled) of the item at item ("" for a modify): one finer than a
// tick or the scale is held in checks as the API's handler answers a value off
// the pair's grid, naming the field with ruleID (tick_size or step_size),
// after the request's fields; one that is not positive is the request
// validation's refusal of it, with the field's code (ERROR_CODE_BAD_PRICE or
// ERROR_CODE_BAD_QTY) and the contract's int64.gt, returned. nil when err is
// nil or held.
func holdReplacementGrid(checks *orderChecks, err error, item, field, ruleID string) error {
	code, notPositive := orderv1.ErrorCode_ERROR_CODE_PRICE_TICK_SIZE, orderv1.ErrorCode_ERROR_CODE_BAD_PRICE
	if ruleID == "step_size" {
		code, notPositive = orderv1.ErrorCode_ERROR_CODE_QTY_STEP_SIZE, orderv1.ErrorCode_ERROR_CODE_BAD_QTY
	}
	if grid := gridField(err, code, itemPath(item, field), ruleID); grid != nil {
		checks.keep(handlerCheck(grid))
		return nil
	}
	return itemRefusal(item, notPositiveField(err, notPositive, itemPath(item, field), "int64.gt"))
}

const maxCancelAllSymbolIDs = 100

// CancelAllOrdersToProto encodes cancel-all request.
// An empty symbolIDs slice means all symbols.
func CancelAllOrdersToProto(subAccountID *string, symbolIDs []uint32, side *string, dryRun bool, requestID *string) (*orderv1.CancelAllOrdersRequest, error) {
	sub, zero, err := writeSubaccount(subAccountID)
	if err != nil {
		return nil, err
	}
	proto, err := cancelAllOrdersToProto(symbolIDs, side, dryRun, requestID)
	if err := subaccountInPlace(err, zero); err != nil {
		return nil, err
	}
	proto.SubaccountId = sub
	return proto, nil
}

// cancelAllOrdersToProto is CancelAllOrdersToProto without the sub-account.
func cancelAllOrdersToProto(symbolIDs []uint32, side *string, dryRun bool, requestID *string) (*orderv1.CancelAllOrdersRequest, error) {
	unique := make([]uint32, 0, len(symbolIDs))
	seen := make(map[uint32]struct{}, len(symbolIDs))
	for _, id := range symbolIDs {
		if id == 0 {
			return nil, &errors.ValidationError{Msg: "cancel_all symbol_ids must be positive"}
		}
		if _, ok := seen[id]; ok {
			continue
		}
		seen[id] = struct{}{}
		unique = append(unique, id)
	}
	if len(unique) > maxCancelAllSymbolIDs {
		return nil, fieldRefusal(orderv1.ErrorCode_ERROR_CODE_CANCEL_SCOPE_TOO_LARGE, "cancel_all accepts at most 100 symbol_ids", "symbol_ids", "repeated.max_items")
	}
	proto := &orderv1.CancelAllOrdersRequest{
		DryRun:    dryRun,
		SymbolIds: unique,
	}
	if side != nil {
		s, ok := orderSideToProto[strings.ToLower(*side)]
		if !ok {
			return nil, refusal(orderv1.ErrorCode_ERROR_CODE_INVALID_SIDE, "side must be buy or sell")
		}
		proto.Side = s
	}
	// request_id is the request's one schema refusal: every mistake with a
	// specific code is refused before it.
	resolvedRequestID, err := writeRequestID(requestID, "cancel-all")
	if err != nil {
		return nil, err
	}
	proto.RequestId = resolvedRequestID
	return proto, nil
}

// OrderSideFilter reads an order or fill read's side filter, "buy" or
// "sell" in any case; nil is no filter. Another value is refused with
// ERROR_CODE_INVALID_SIDE.
func OrderSideFilter(side *string) (orderv1.Side, error) {
	if side == nil {
		return orderv1.Side_SIDE_UNSPECIFIED, nil
	}
	value, ok := orderSideToProto[strings.ToLower(*side)]
	if !ok {
		return value, refusal(orderv1.ErrorCode_ERROR_CODE_INVALID_SIDE, "side must be buy or sell")
	}
	return value, nil
}

// orderHistoryStatuses are the statuses an order in the history ended with.
var orderHistoryStatuses = map[string]orderv1.OrderStatus{
	"filled":   orderv1.OrderStatus_FILLED,
	"canceled": orderv1.OrderStatus_CANCELED,
	"rejected": orderv1.OrderStatus_REJECTED,
}

// OrderHistoryStatusFilter reads an order history's status filter,
// "filled", "canceled" or "rejected" in any case; nil is no filter.
func OrderHistoryStatusFilter(status *string) (orderv1.OrderStatus, error) {
	if status == nil {
		return orderv1.OrderStatus_ORDER_STATUS_UNSPECIFIED, nil
	}
	value, ok := orderHistoryStatuses[strings.ToLower(*status)]
	if !ok {
		return value, &errors.ValidationError{Msg: "status must be filled, canceled or rejected"}
	}
	return value, nil
}

// CancelAllAfterToProto encodes cancel-all-after request.
// symbolID 0 (or nil) means all symbols.
func CancelAllAfterToProto(subAccountID *string, timeoutSec int, symbolID *uint32, side *string, requestID *string) (*orderv1.CancelAllAfterRequest, error) {
	sub, zero, err := writeSubaccount(subAccountID)
	if err != nil {
		return nil, err
	}
	proto, err := cancelAllAfterToProto(timeoutSec, symbolID, side, requestID)
	if err := subaccountInPlace(err, zero); err != nil {
		return nil, err
	}
	proto.SubaccountId = sub
	return proto, nil
}

// cancelAllAfterToProto is CancelAllAfterToProto without the sub-account.
func cancelAllAfterToProto(timeoutSec int, symbolID *uint32, side *string, requestID *string) (*orderv1.CancelAllAfterRequest, error) {
	// The contract takes 0 (disarm) or 10..120; checking the range also
	// keeps a value from wrapping the wire uint32 (1<<32 would send 0).
	if timeoutSec != 0 && (timeoutSec < CancelAllAfterMinTimeoutSec || timeoutSec > CancelAllAfterMaxTimeoutSec) {
		return nil, fieldRefusal(orderv1.ErrorCode_ERROR_CODE_CANCEL_ALL_AFTER_TIMEOUT_INVALID, fmt.Sprintf("cancel_all_after timeout_sec must be 0 or between %d and %d; received %d", CancelAllAfterMinTimeoutSec, CancelAllAfterMaxTimeoutSec, timeoutSec), "timeout_sec", "cancel_all_after.timeout_range")
	}
	proto := &orderv1.CancelAllAfterRequest{TimeoutSec: uint32(timeoutSec)}
	if symbolID != nil {
		proto.SymbolId = *symbolID
	}
	if side != nil {
		s, ok := orderSideToProto[strings.ToLower(*side)]
		if !ok {
			return nil, refusal(orderv1.ErrorCode_ERROR_CODE_INVALID_SIDE, "side must be buy or sell")
		}
		proto.Side = s
	}
	// request_id is the request's one schema refusal: every mistake with a
	// specific code is refused before it.
	resolvedRequestID, err := writeRequestID(requestID, "cancel-after")
	if err != nil {
		return nil, err
	}
	proto.RequestId = resolvedRequestID
	return proto, nil
}
