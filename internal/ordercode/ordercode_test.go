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

func TestRefusalNamesTheTypedCodeFirstThenTheSentName(t *testing.T) {
	typed := &orderv1.ErrorDetail{Code: orderv1.ErrorCode_ERROR_CODE_MIN_QTY}
	unknown := &orderv1.ErrorDetail{Code: orderv1.ErrorCode(9999)}
	for _, tc := range []struct {
		detail *orderv1.ErrorDetail
		name   string
		want   string
	}{
		{typed, "INVALID_ARGUMENT", "ERROR_CODE_MIN_QTY"},
		{unknown, "SOME_TEXT", "UNKNOWN_ERROR_CODE(9999)"},
		{nil, "ORDER_UNKNOWN", "ERROR_CODE_ORDER_UNKNOWN"},
		{&orderv1.ErrorDetail{}, "SOME_FUTURE_CODE", "SOME_FUTURE_CODE"},
		{nil, "", ""},
	} {
		if got := Refusal(tc.detail, tc.name); got != tc.want {
			t.Errorf("Refusal(%v, %q) = %q, want %q", tc.detail, tc.name, got, tc.want)
		}
	}
}
