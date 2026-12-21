package transport

import (
	"errors"
	"fmt"
	"testing"

	sdkerrors "github.com/Fabric-Labs/polyester-sdk-go/errors"
	"github.com/Fabric-Labs/polyester-sdk-go/internal/ordercode"
)

func TestRESTOrderUnavailableClassification(t *testing.T) {
	for _, tc := range []struct {
		code   string
		status int
	}{
		{"RATE_LIMIT_POLICY_UNAVAILABLE", 503},
		{"POLICY_UNAVAILABLE", 503},
		{"FEE_SCHEDULE_UNAVAILABLE", 503},
		{"UNAVAILABLE", 503},
		{"PAIR_BACKLOGGED", 503},
		{"CELL_BACKLOGGED", 503},
		{"SHARD_BACKLOGGED", 503},
		{"CELL_BOOK_FULL", 503},
		{"ORDER_MODIFY_IN_PROGRESS", 503},
		{"ORDER_PLACEMENT_PENDING", 503},
		{"SETTLEMENT_BACKLOGGED", 503},
		{"TRIGGER_CONTROLS_BUSY", 503},
		{"TRIGGER_CONTROL_IN_PROGRESS", 503},
		{"ACCOUNT_ROUTING_INVALID", 503},
		{"UPSTREAM_ERROR", 502},
		{"SERVICE_UNAVAILABLE", 503},
		{"ACCOUNT_SHARD_UNAVAILABLE", 503},
		{"CAPITAL_VIEW_UNAVAILABLE", 503},
		{"CHAIN_METADATA_UNAVAILABLE", 503},
		{"DESTINATION_VALIDATION_UNAVAILABLE", 503},
		{"FEE_UNAVAILABLE", 503},
		{"STEP_UP_UNAVAILABLE", 503},
		{"SUPPLY_UNAVAILABLE", 503},
	} {
		code := tc.code
		err := callOrdersAgainst(t, tc.status, "application/problem+json",
			fmt.Sprintf("{\"code\":%q,\"status\":%d,\"detail\":\"retry later\"}", code, tc.status))
		if code == "ACCOUNT_ROUTING_INVALID" {
			var api *sdkerrors.APIError
			if !errors.As(err, &api) || api.Code != "ERROR_CODE_ACCOUNT_ROUTING_INVALID" || sdkerrors.IsRetryable(err) || sdkerrors.MutationOutcomeUnknown(err) {
				t.Fatalf("%T %+v", err, err)
			}
			continue
		}
		var server *sdkerrors.ServerError
		var auth *sdkerrors.AuthError
		if !errors.As(err, &server) || errors.As(err, &auth) {
			t.Fatalf("%s mapped=%T retryable=%v: %v", code, err, sdkerrors.IsRetryable(err), err)
		}
		// Called on the orders service: an orders code whose own status is
		// 503 changed nothing and may be retried, except the generic
		// UNAVAILABLE. A code orders does not define (the withdraw and
		// internal transfer codes here) and a 502 prove nothing.
		known := map[string]bool{"FEE_SCHEDULE_UNAVAILABLE": true, "POLICY_UNAVAILABLE": true, "RATE_LIMIT_POLICY_UNAVAILABLE": true, "PAIR_BACKLOGGED": true, "CELL_BACKLOGGED": true, "SHARD_BACKLOGGED": true, "CELL_BOOK_FULL": true, "CAPITAL_VIEW_UNAVAILABLE": true, "SETTLEMENT_BACKLOGGED": true, "ORDER_MODIFY_IN_PROGRESS": true, "ORDER_PLACEMENT_PENDING": true, "TRIGGER_CONTROLS_BUSY": true, "TRIGGER_CONTROL_IN_PROGRESS": true}[code]
		if sdkerrors.IsRetryable(err) != known || sdkerrors.MutationOutcomeUnknown(err) == known {
			t.Fatalf("%s retryable=%v unknown=%v", code, sdkerrors.IsRetryable(err), sdkerrors.MutationOutcomeUnknown(err))
		}
		if server.Code != ordercode.FromName(code) || server.Status != tc.status {
			t.Fatalf("%s server code=%q status=%d", code, server.Code, server.Status)
		}
	}
}
