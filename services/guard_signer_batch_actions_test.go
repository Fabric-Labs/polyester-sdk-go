package services

import (
	"context"
	stderrors "errors"
	"fmt"
	"reflect"
	"testing"

	sdkerrors "github.com/Fabric-Labs/polyester-sdk-go/errors"
)

// A guard signer batch's actions are refused before sending as the API's
// contract refuses them, in the API's order: a mistake the request cannot
// carry (a nil action, an unknown or non-string action label) first, then
// the list's bounds (repeated.min_items 1, max_items 20 on actions), then
// each action's required action, all before the sub-account. The contract's
// refusals carry code invalid_argument, as the API's answer decodes, and
// protovalidate's own text.

var guardAction = map[string]any{
	"action":                      "funding_add_external_whitelist",
	"external_polychain_chain_id": 137,
	"external_addresses":          []any{"0x" + "abababababababababababababababababababab"},
}

func guardActions(n int) []map[string]any {
	out := make([]map[string]any, n)
	for i := range out {
		out[i] = guardAction
	}
	return out
}

func withAction(action any) map[string]any {
	out := map[string]any{}
	for k, v := range guardAction {
		out[k] = v
	}
	if action == nil {
		delete(out, "action")
	} else {
		out["action"] = action
	}
	return out
}

type guardReading struct {
	Msg        string
	Code       string
	Violations []sdkerrors.FieldViolation
}

func batchSignRefusal(t *testing.T, actions []map[string]any, sub *string) guardReading {
	t.Helper()
	factory, captures := scopeCaptureFactory(t)
	guard := NewGuardSignerService(factory, nil)
	_, err := guard.BatchSignProtectedActions(context.Background(), actions, nil, sub)
	requireRefusedBeforeTransport(t, err, captures)
	var validation *sdkerrors.ValidationError
	stderrors.As(err, &validation)
	return guardReading{Msg: validation.Msg, Code: validation.Code, Violations: validation.Violations}
}

func requireGuardReading(t *testing.T, got, want guardReading) {
	t.Helper()
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("refusal = %+v\nwant      %+v", got, want)
	}
}

func contractRefusal(msg, path, rule, text string) guardReading {
	return guardReading{
		Msg: msg, Code: "invalid_argument",
		Violations: []sdkerrors.FieldViolation{{FieldPath: path, RuleID: rule, Message: text}},
	}
}

func TestBatchSignRefusesNoActionByTheContractMinItems(t *testing.T) {
	for name, actions := range map[string][]map[string]any{"nil": nil, "empty": {}} {
		t.Run(name, func(t *testing.T) {
			requireGuardReading(t, batchSignRefusal(t, actions, nil), contractRefusal(
				"BatchSignProtectedActions requires at least one action",
				"actions", "repeated.min_items", "must contain at least 1 item(s)",
			))
		})
	}
}

func TestBatchSignRefusesMoreThanTwentyActionsByTheContractMaxItems(t *testing.T) {
	requireGuardReading(t, batchSignRefusal(t, guardActions(21), nil), contractRefusal(
		"BatchSignProtectedActions accepts at most 20 actions; received 21",
		"actions", "repeated.max_items", "must contain no more than 20 item(s)",
	))
}

func TestBatchSignSendsOneToTwentyActions(t *testing.T) {
	for _, n := range []int{1, 20} {
		t.Run(fmt.Sprint(n), func(t *testing.T) {
			factory, captures := scopeCaptureFactory(t)
			guard := NewGuardSignerService(factory, nil)
			_, _ = guard.BatchSignProtectedActions(context.Background(), guardActions(n), nil, nil)
			if len(captures) != 1 {
				t.Fatal("a valid batch never reached transport")
			}
			if got := capturedField(<-captures, "actions").List().Len(); got != n {
				t.Fatalf("sent %d actions, want %d", got, n)
			}
		})
	}
}

func TestBatchSignRefusesAnActionWithoutAnActionByTheContractRequired(t *testing.T) {
	missing := map[string]map[string]any{
		"missing":               withAction(nil),
		"empty":                 withAction(""),
		"blank":                 withAction("  "),
		"unspecified":           withAction("unspecified"),
		"enum-name-unspecified": withAction("PROTECTED_ACTION_UNSPECIFIED"),
	}
	for name, action := range missing {
		for _, index := range []int{0, 1} {
			t.Run(fmt.Sprintf("%s/%d", name, index), func(t *testing.T) {
				actions := append(guardActions(index), action)
				requireGuardReading(t, batchSignRefusal(t, actions, nil), contractRefusal(
					fmt.Sprintf("actions[%d]: action is required", index),
					fmt.Sprintf("actions[%d].action", index), "required", "value is required",
				))
			})
		}
	}
}

func TestBatchSignRefusesAnUnknownActionLabelWithNoCode(t *testing.T) {
	for label, want := range map[any]string{
		"no_such_action": "Unknown protected action: no_such_action",
		"withdraw":       "Unknown protected action: withdraw",
		5:                "Unknown protected action: 5",
		true:             "Unknown protected action: true",
	} {
		t.Run(fmt.Sprint(label), func(t *testing.T) {
			actions := []map[string]any{guardAction, withAction(label)}
			requireGuardReading(t, batchSignRefusal(t, actions, nil), guardReading{Msg: want})
		})
	}
}

func TestBatchSignRefusesANilActionWithNoCode(t *testing.T) {
	for _, index := range []int{0, 1, 3} {
		t.Run(fmt.Sprint(index), func(t *testing.T) {
			actions := append(guardActions(index), nil)
			requireGuardReading(t, batchSignRefusal(t, actions, nil), guardReading{
				Msg: fmt.Sprintf("actions[%d]: each batch sign protected actions item must be a map, not nil", index),
			})
		})
	}
}

func TestBatchSignRefusesInTheAPIsOrder(t *testing.T) {
	t.Run("a nil action before any action's own fields", func(t *testing.T) {
		actions := []map[string]any{withAction("no_such_action"), guardAction, nil}
		requireGuardReading(t, batchSignRefusal(t, actions, nil), guardReading{
			Msg: "actions[2]: each batch sign protected actions item must be a map, not nil",
		})
	})
	t.Run("an unknown label before the list's bounds and a missing action", func(t *testing.T) {
		actions := append([]map[string]any{withAction(nil)}, guardActions(19)...)
		actions = append(actions, withAction("no_such_action"))
		requireGuardReading(t, batchSignRefusal(t, actions, nil), guardReading{Msg: "Unknown protected action: no_such_action"})
	})
	t.Run("the list's bounds before each action's", func(t *testing.T) {
		actions := append([]map[string]any{withAction(nil)}, guardActions(20)...)
		got := batchSignRefusal(t, actions, nil)
		if len(got.Violations) != 1 || got.Violations[0].RuleID != "repeated.max_items" {
			t.Fatalf("refusal = %+v, want repeated.max_items", got)
		}
	})
	t.Run("a missing action before the sub-account", func(t *testing.T) {
		actions := []map[string]any{guardAction, withAction(nil), withAction(nil)}
		got := batchSignRefusal(t, actions, new("not a public ID"))
		if len(got.Violations) != 1 || got.Violations[0].FieldPath != "actions[1].action" {
			t.Fatalf("refusal = %+v, want actions[1].action required", got)
		}
	})
}

func TestSignProtectedActionRefusesAnUnknownLabelBeforeSending(t *testing.T) {
	factory, captures := scopeCaptureFactory(t)
	guard := NewGuardSignerService(factory, nil)
	_, err := guard.SignProtectedAction(context.Background(), "withdraw", nil, nil, nil, nil, nil, nil)
	requireRefusedBeforeTransport(t, err, captures)
	var validation *sdkerrors.ValidationError
	stderrors.As(err, &validation)
	if validation.Msg != "Unknown protected action: withdraw" || validation.Code != "" {
		t.Fatalf("refusal = %+v", validation)
	}
	_, _ = guard.SignProtectedAction(context.Background(), "funding_add_external_whitelist", nil, nil, new(137), []string{"0x" + "abababababababababababababababababababab"}, nil, nil)
	if len(captures) != 1 {
		t.Fatal("a known label never reached transport")
	}
	sent := <-captures
	if got := capturedField(sent, "action").Enum(); got != 2 {
		t.Fatalf("sent action %d, want PROTECTED_ACTION_FUNDING_ADD_EXTERNAL_WHITELIST", got)
	}
}
