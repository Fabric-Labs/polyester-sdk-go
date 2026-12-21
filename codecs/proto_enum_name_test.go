package codecs_test

import (
	"testing"

	"github.com/Fabric-Labs/polyester-sdk-go/codecs"
	strategiesv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/strategies/v1"
	triggersv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/triggers/v1"
)

func TestProtoEnumNameLabelsValuesNewerThanTheSDK(t *testing.T) {
	unknown := triggersv1.TriggerFailureReason(9999)
	if got := codecs.ProtoEnumName(unknown, unknown.Number()); got != "unknown(9999)" {
		t.Fatalf("unknown enum label = %q", got)
	}
	known := triggersv1.TriggerFailureReason(triggersv1.TriggerFailureReason_value["TRIGGER_FAILURE_REASON_CHILD_ORDER_INCONSISTENT"])
	if got := codecs.ProtoEnumName(known, known.Number()); got == "" || got == "unknown(235)" {
		t.Fatalf("known enum label = %q", got)
	}
}

// The bot refusal code DRY_RUN_UNAVAILABLE (48) and the bot pause reason
// MARKET_CLOSED (9) read by name, by their numbers as sent.
func TestBotRefusalCodeAndPauseReasonReadByName(t *testing.T) {
	refusal := strategiesv1.BotRefusalCode(48)
	if got := codecs.ProtoEnumName(refusal, refusal.Number()); got != "dry_run_unavailable" {
		t.Fatalf("bot refusal code 48 = %q", got)
	}
	pause := strategiesv1.Bot_PauseReason(9)
	if got := codecs.ProtoEnumName(pause, pause.Number()); got != "market_closed" {
		t.Fatalf("bot pause reason 9 = %q", got)
	}
}
