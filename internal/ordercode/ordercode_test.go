package ordercode

import (
	"testing"

	orderv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/orders/v1"
)

func TestNameIsTheFullErrorCodeName(t *testing.T) {
	for code, want := range map[orderv1.ErrorCode]string{
		orderv1.ErrorCode_ERROR_CODE_MIN_QTY:     "ERROR_CODE_MIN_QTY",
		orderv1.ErrorCode_ERROR_CODE_UNSPECIFIED: "ERROR_CODE_UNSPECIFIED",
		orderv1.ErrorCode(9999):                  "UNKNOWN_ERROR_CODE(9999)",
	} {
		if got := Name(code); got != want {
			t.Errorf("Name(%d) = %q, want %q", code, got, want)
		}
	}
}

func TestFromNameNamesASentRefusalAsNameDoes(t *testing.T) {
	for name, want := range map[string]string{
		"MIN_QTY":            "ERROR_CODE_MIN_QTY",
		"ERROR_CODE_MIN_QTY": "ERROR_CODE_MIN_QTY",
		"SOME_FUTURE_CODE":   "SOME_FUTURE_CODE",
		"":                   "",
	} {
		if got := FromName(name); got != want {
			t.Errorf("FromName(%q) = %q, want %q", name, got, want)
		}
	}
}
