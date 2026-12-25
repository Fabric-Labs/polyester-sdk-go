package wire

import (
	"strings"
	"testing"

	"connectrpc.com/connect"
	sdkerrors "github.com/Fabric-Labs/polyester-sdk-go/errors"
	aiv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/ai/v1"
	alertsv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/alerts/v1"
	authv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/auth/v1"
	withdrawv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/chain/withdraw/v1"
	claimsv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/claims/v1"
	ledgerrdv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/ledger/read/v1"
	marketdatav1 "github.com/Fabric-Labs/polyester-sdk-go/gen/marketdata/v1"
	marketoverviewv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/marketoverview/v1"
	notificationsv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/notifications/v1"
	orderbookv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/orderbook/v1"
	orderv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/orders/v1"
	strategiesv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/strategies/v1"
	quickswapv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/swap/quickswap/v1"
	swapv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/swap/v1"
	transferv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/transfer/v1"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
)

// retryableUnderAborted are the codes the contract marks retryable, which
// stay retryable answered aborted: by service, without the ERROR_CODE_ or
// AUTH_ prefix. Every other named code answered aborted is a refusal that is
// not retryable.
var retryableUnderAborted = map[string]map[string]bool{
	ordersPackage: {
		"ACCOUNT_REPAIRING": true, "BORROW_CAPACITY_UNAVAILABLE": true, "CAPITAL_VIEW_UNAVAILABLE": true,
		"INDEX_PRICE_STALE": true, "LENDING_POOL_UNAVAILABLE": true, "REQUEST_DEADLINE_EXCEEDED": true, "REQUEST_TIMESTAMP_AHEAD": true,
		"OVERLOADED": true, "SYSTEM_RATE_LIMITED": true, "RATE_LIMIT_EXCEEDED": true, "PRICE_LEVELS_EXHAUSTED": true,
		"CLIENT_ORDER_IDS_EXHAUSTED": true, "CLIENT_ORDER_ID_CAPACITY_REACHED": true, "MARKET_LADDER_LIMIT_EXCEEDED": true,
		"MARKET_TRIGGER_LIMIT_EXCEEDED": true, "MARKET_TWAP_LIMIT_EXCEEDED": true, "NEW_ACCOUNT_CAPACITY_REACHED": true,
		"REQUEST_RECEIPTS_EXHAUSTED": true, "RESERVATION_CAPACITY_REACHED": true, "TRIGGER_CAPACITY_REACHED": true,
		"TRIGGER_CONTROL_SHARE_EXHAUSTED": true, "TWAP_CAPACITY_REACHED": true,
	},
	// "Send the request again, with the same idempotency key."
	withdrawPackage: {"RATE_LIMIT_EXCEEDED": true, "REQUEST_DEADLINE_EXCEEDED": true},
	transferPackage: {"RATE_LIMIT_EXCEEDED": true, "REQUEST_DEADLINE_EXCEEDED": true, "DUST_BUSY": true},
	// "Retry the request." and "Please try again later."
	claimsPackage: {"RATE_LIMIT_EXCEEDED": true, "CONFLICT": true, "CLAIM_TEMPORARILY_UNAVAILABLE": true},
	alertsPackage: {"PRICE_UNAVAILABLE": true},
	authPackage:   {"REPLAY_CAPACITY_EXHAUSTED": true, "TEMPORARILY_UNAVAILABLE": true, "TIMESTAMP_SKEW": true},
}

// A recognised code answered aborted, as a version or ID mismatch is, is the
// server's refusal and not retryable, in every decoded service: the
// assistant, swap, QuickSwap, strategies, notifications, market overview,
// market data, order book and profile services included. The exceptions are the
// codes read before it, an unknown outcome (a code ending in _OUTCOME_UNKNOWN
// and the generic set), and the codes the contract marks retryable.
func TestRecognisedCodeAnsweredAbortedIsADefiniteRefusal(t *testing.T) {
	details := []proto.Message{
		&orderv1.ErrorDetail{}, &withdrawv1.ErrorDetail{}, &transferv1.ErrorDetail{}, &ledgerrdv1.ErrorDetail{},
		&claimsv1.ErrorDetail{}, &alertsv1.ErrorDetail{}, &aiv1.ErrorDetail{}, &swapv1.ErrorDetail{},
		&quickswapv1.ErrorDetail{}, &strategiesv1.ErrorDetail{}, &notificationsv1.ErrorDetail{},
		&marketoverviewv1.ErrorDetail{}, &marketdatav1.ErrorDetail{}, &orderbookv1.ErrorDetail{},
		&authv1.AuthErrorDetail{}, &authv1.ProfileErrorDetail{},
	}
	checked := 0
	for _, prototype := range details {
		descriptor := prototype.ProtoReflect().Descriptor()
		field := descriptor.Fields().ByName("code")
		if field == nil || field.Kind() != protoreflect.EnumKind {
			t.Fatalf("%s has no code enum", descriptor.FullName())
		}
		pkg := string(descriptor.ParentFile().Package())
		values := field.Enum().Values()
		for i := range values.Len() {
			value := values.Get(i)
			if value.Number() == 0 {
				continue
			}
			name := strings.TrimPrefix(strings.TrimPrefix(string(value.Name()), "ERROR_CODE_"), "AUTH_")
			detail := prototype.ProtoReflect().New()
			detail.Set(field, protoreflect.ValueOfEnum(value.Number()))
			err := mappedWithDetail(t, connect.CodeAborted, detail.Interface())
			unknown, retryable := sdkerrors.MutationOutcomeUnknown(err), sdkerrors.IsRetryable(err)
			wantUnknown := strings.HasSuffix(name, "_OUTCOME_UNKNOWN") || IsGenericOutcomeUnknownCode(pkg, name)
			wantRetryable := retryableUnderAborted[pkg][name]
			if unknown != wantUnknown || retryable != wantRetryable {
				t.Errorf("%s %s answered aborted: %T %+v unknown=%v retryable=%v, want unknown=%v retryable=%v",
					pkg, value.Name(), err, err, unknown, retryable, wantUnknown, wantRetryable)
			}
			// A timestamp skew is its own error type, which carries no code.
			if !wantUnknown && name != "TIMESTAMP_SKEW" && !strings.HasSuffix(typedCode(err), name) {
				t.Errorf("%s %s answered aborted: %T carries code %q", pkg, value.Name(), err, typedCode(err))
			}
			checked++
		}
	}
	if checked < 400 {
		t.Fatalf("only %d codes checked", checked)
	}
}
