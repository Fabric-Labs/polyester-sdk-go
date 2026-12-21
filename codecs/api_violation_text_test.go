package codecs

import (
	"regexp"
	"strings"
	"testing"
)

// The messages buf.build/go/protovalidate v1.3.0's native rules report.
const (
	greaterThanZero = "must be greater than 0"
	gtZeroLte10000  = "must be greater than 0 and less than or equal to 10000"
	oneofRequired   = "exactly one field is required in oneof"
	valueRequired   = "value is required"
	atLeastOneChar  = "must be at least 1 characters"
	atLeastOneItem  = "must contain at least 1 item(s)"
	idPattern       = "does not match regex pattern `^[A-Za-z0-9._:/-]+$`"
)

// apiViolationTexts pins the message the API's request validation reports for
// a violation, keyed by its field path (item indexes as [i]) and rule ID,
// optionally scoped to one request where requests differ: the message of
// protovalidate v1.3.0's native rules, or the contract's CEL message,
// exactly as the API sends it.
// enumDefinedOnly is protovalidate's text for a value no enum value names.
const enumDefinedOnly = "value must be one of the defined enum values"

var apiViolationTexts = map[string]string{
	// Orders and triggers.
	" batch_cancel_item.key_required":            "exactly one of order_id or client_order_id must be set",
	" batch_replace_item.patch_required":         "at least one patch field must be set",
	" batch_replace_orders.unique_targets":       "each item target must be unique within a batch",
	" cancel_order.key_required":                 "exactly one of order_id or client_order_id must be set",
	" modify_order.patch_required":               "at least one of new_price_ticks, new_qty_scaled, or new_attached_risk must be set",
	"client_order_id string.max_len":             "must be at most 36 characters",
	"client_order_id string.min_len":             atLeastOneChar,
	"client_order_id string.pattern":             idPattern,
	"items repeated.min_items":                   atLeastOneItem,
	"items[i] batch_cancel_item.key_required":    "exactly one of order_id or client_order_id must be set",
	"items[i] batch_replace_item.patch_required": "at least one patch field must be set",
	"items[i].client_order_id string.max_len":    "must be at most 36 characters",
	// A batch create or cancel item's client order ID may be empty; a batch
	// replace item's may not.
	"items[i].client_order_id string.pattern":                             "does not match regex pattern `^[A-Za-z0-9._:/-]*$`",
	"batch_cancel_item client_order_id string.pattern":                    "does not match regex pattern `^[A-Za-z0-9._:/-]*$`",
	"batch_replace items[i].client_order_id string.pattern":               idPattern,
	"items[i].key required":                                               oneofRequired,
	"items[i].new_attached_risk risk_policy.oco_requires_tp_and_one_stop": "oco requires take_profit and exactly one stop leg (stop_loss or trailing_stop)",
	"items[i].new_client_order_id string.max_len":                         "must be at most 36 characters",
	"items[i].new_client_order_id string.pattern":                         idPattern,
	"items[i].new_price_ticks int64.gt":                                   greaterThanZero,
	"items[i].new_qty_scaled int64.gt":                                    greaterThanZero,
	"key required":                                                        oneofRequired,
	"new_attached_risk risk_policy.oco_requires_tp_and_one_stop":          "oco requires take_profit and exactly one stop leg (stop_loss or trailing_stop)",
	"new_client_order_id string.max_len":                                  "must be at most 36 characters",
	"new_client_order_id string.pattern":                                  idPattern,
	"new_price_ticks int64.gt":                                            greaterThanZero,
	"new_attached_risk.take_profit.trigger_price_ticks int64.gt":          greaterThanZero,
	// A trigger create's labels, which request validation reads as enums.
	"trigger.fee_asset enum.defined_only":                                         enumDefinedOnly,
	"trigger.self_trade_prevention_mode enum.defined_only":                        enumDefinedOnly,
	"trigger.stop_loss.side enum.defined_only":                                    enumDefinedOnly,
	"trigger.take_profit.side enum.defined_only":                                  enumDefinedOnly,
	"trigger.trailing_stop.side enum.defined_only":                                enumDefinedOnly,
	"trigger.twap.side enum.defined_only":                                         enumDefinedOnly,
	"trigger.ladder.side enum.defined_only":                                       enumDefinedOnly,
	"trigger.pov.side enum.defined_only":                                          enumDefinedOnly,
	"new_attached_risk.stop_loss.trigger_price_ticks int64.gt":                    greaterThanZero,
	"new_attached_risk.take_profit.child.limit_gtc.price_ticks int64.gt":          greaterThanZero,
	"new_attached_risk.stop_loss.child.limit_gtc.price_ticks int64.gt":            greaterThanZero,
	"new_attached_risk.trailing_stop.trailing_distance_ticks int64.gt":            greaterThanZero,
	"new_attached_risk.trailing_stop.trailing_distance_bps int32.gt_lte":          gtZeroLte10000,
	"new_attached_risk.trailing_stop.max_slippage_ticks int64.gt":                 greaterThanZero,
	"new_attached_risk.trailing_stop.max_slippage_bps int32.gt_lte":               gtZeroLte10000,
	"items[i].new_attached_risk.take_profit.trigger_price_ticks int64.gt":         greaterThanZero,
	"items[i].new_attached_risk.stop_loss.trigger_price_ticks int64.gt":           greaterThanZero,
	"items[i].new_attached_risk.take_profit.child.limit_gtc.price_ticks int64.gt": greaterThanZero,
	"items[i].new_attached_risk.stop_loss.child.limit_gtc.price_ticks int64.gt":   greaterThanZero,
	"items[i].new_attached_risk.trailing_stop.trailing_distance_ticks int64.gt":   greaterThanZero,
	"items[i].new_attached_risk.trailing_stop.trailing_distance_bps int32.gt_lte": gtZeroLte10000,
	"items[i].new_attached_risk.trailing_stop.max_slippage_ticks int64.gt":        greaterThanZero,
	"items[i].new_attached_risk.trailing_stop.max_slippage_bps int32.gt_lte":      gtZeroLte10000,
	"order_id fixed64.gt":                                  greaterThanZero,
	"items[i].order_id fixed64.gt":                         greaterThanZero,
	"new_qty_scaled int64.gt":                              greaterThanZero,
	"oco.symbol_id uint32.gt":                              greaterThanZero,
	"oco.qty_scaled int64.gt":                              greaterThanZero,
	"oco.client_list_id string.min_len":                    atLeastOneChar,
	"oco.client_list_id string.max_len":                    "must be at most 36 characters",
	"oco.client_list_id string.pattern":                    idPattern,
	"oco.take_profit.trigger_price_ticks int64.gt":         greaterThanZero,
	"oco.stop_loss.trigger_price_ticks int64.gt":           greaterThanZero,
	"oco.take_profit.child.limit_gtc.price_ticks int64.gt": greaterThanZero,
	"oco.stop_loss.child.limit_gtc.price_ticks int64.gt":   greaterThanZero,
	"trigger_price_ticks int64.gt":                         greaterThanZero,
	"trailing_distance_ticks int64.gt":                     greaterThanZero,
	"trailing_distance_bps int32.gte_lte":                  "must be greater than or equal to 1 and less than or equal to 10000",
	"max_slippage_ticks int64.gte":                         "must be greater than or equal to 0",
	"max_slippage_bps int32.gte":                           "must be greater than or equal to 0",
	"request_id string.max_len":                            "must be at most 64 characters",
	"request_id string.min_len":                            atLeastOneChar,
	"request_id string.pattern":                            idPattern,
	"symbol_id uint32.gt":                                  greaterThanZero,
	"symbol_ids repeated.max_items":                        "must contain no more than 100 item(s)",
	"timeout_sec cancel_all_after.timeout_range":           "timeout_sec must be 0 or between 10 and 120",
	"trigger.symbol_id uint32.gt":                          greaterThanZero,
	"trigger_id fixed64.gt":                                greaterThanZero,
	"trigger_ids repeated.min_items":                       atLeastOneItem,
	"trigger_ids[i] fixed64.gt":                            greaterThanZero,
	"trigger_types repeated.max_items":                     "must contain no more than 5 item(s)",
	// Withdraw.
	"destination_address string.min_len":     atLeastOneChar,
	"destination_chain_id uint64.gt":         greaterThanZero,
	"payload required":                       valueRequired,
	"payload.action enum.defined_only":       "value must be one of the defined enum values",
	"payload.action required":                valueRequired,
	"payload.asset_id uint32.gt":             greaterThanZero,
	"payload.deadline_ts_sec uint64.gt":      greaterThanZero,
	"payload.idempotency_key string.min_len": atLeastOneChar,
	"payload.nonce required":                 valueRequired,
	"payload_signature bytes.min_len":        "must be at least 1 bytes",
	"signer_wallet string.pattern":           "does not match regex pattern `^0x[0-9a-fA-F]{40}$`",
	// Internal transfers.
	" message.oneof":                                           "one of request_id, idempotency_key must be set",
	"asset_id uint32.gt":                                       greaterThanZero,
	"destination required":                                     oneofRequired,
	"destination_account_id fixed64.gt":                        greaterThanZero,
	"destination_smart_account_address string.min_len":         atLeastOneChar,
	"destination_subaccount_id fixed64.gt":                     greaterThanZero,
	"idempotency_key string.max_len":                           "must be at most 128 characters",
	"idempotency_key string.min_len":                           atLeastOneChar,
	"legs repeated.min_items":                                  atLeastOneItem,
	"legs[i].asset_id uint32.gt":                               greaterThanZero,
	"legs[i].destination required":                             oneofRequired,
	"legs[i].destination_account_id fixed64.gt":                greaterThanZero,
	"legs[i].destination_smart_account_address string.min_len": atLeastOneChar,
	"transfer request_id string.max_len":                       "must be at most 39 characters",
	"transfer request_id string.pattern":                       "does not match regex pattern `^[1-9][0-9]*$`",
}

// handlerCheckedRules are the field paths and rule IDs the API's order
// handler answers with its own message ("symbol ID is required"), though they
// look like contract rules: the refusal keeps the SDK's message there.
var handlerCheckedRules = map[string]bool{
	"order.symbol_id required":    true,
	"order.sizing required":       true,
	"order.execution required":    true,
	"order.side required":         true,
	"items[i].symbol_id required": true,
	"items[i].sizing required":    true,
	"items[i].execution required": true,
	"items[i].side required":      true,
	// An attached trailing stop without a distance: the order check's own
	// rule (the contract's trailing_distance oneof is not required).
	"order.attached_risk.trailing_stop.trailing_distance required":    true,
	"items[i].attached_risk.trailing_stop.trailing_distance required": true,
}

var itemIndex = regexp.MustCompile(`\[[0-9]+\]`)

// apiViolationText is the message a local refusal's violation of rule at path
// carries, so it compares equal to the API's: the pinned text for a contract
// rule (scope's own first, scope naming the request where requests differ),
// the refusal's own message msg for a rule the API's handler checks.
func apiViolationText(t *testing.T, scope, path, rule, msg string) string {
	t.Helper()
	key := itemIndex.ReplaceAllString(path, "[i]") + " " + rule
	if text, ok := apiViolationTexts[scope+" "+key]; ok && scope != "" {
		return text
	}
	if text, ok := apiViolationTexts[key]; ok {
		return text
	}
	if (strings.Contains(rule, ".") || rule == "required") && !handlerCheckedRules[key] {
		t.Errorf("pin the API's violation text for %q", key)
	}
	return msg
}
