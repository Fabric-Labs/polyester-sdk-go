package unpublished

import (
	"encoding/json"
	"reflect"
	"testing"
)

func TestNamesInEnumFieldsBecomeNumbers(t *testing.T) {
	body := []byte(`{"order":{"rejectReason":"ERROR_CODE_CELL_BOOK_FULL","clientOrderId":"ERROR_CODE_CELL_BOOK_FULL","qty":"123456789012345678901"},"events":[{"failureReason":"TRIGGER_FAILURE_REASON_CELL_BOOK_FULL","fireRefusalReason":"TRIGGER_FAILURE_REASON_CELL_BOOK_FULL","rejectReason":"ERROR_CODE_MIN_QTY","big":12345678901234567890}]}`)
	var got, want any
	if err := json.Unmarshal(JSONWithEnumNumbers(body), &got); err != nil {
		t.Fatal(err)
	}
	_ = json.Unmarshal([]byte(`{"order":{"rejectReason":338,"clientOrderId":"ERROR_CODE_CELL_BOOK_FULL","qty":"123456789012345678901"},"events":[{"failureReason":322,"fireRefusalReason":322,"rejectReason":"ERROR_CODE_MIN_QTY","big":12345678901234567890}]}`), &want)
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	// A big number keeps its digits.
	if out := string(JSONWithEnumNumbers(body)); !contains(out, "12345678901234567890") {
		t.Fatalf("lost a number's digits: %s", out)
	}
	// A name in another enum's field is left alone, and a body naming none
	// of them is read as sent.
	if out := string(JSONWithEnumNumbers([]byte(`{"rejectReason":"TRIGGER_FAILURE_REASON_CELL_BOOK_FULL"}`))); out != `{"rejectReason":"TRIGGER_FAILURE_REASON_CELL_BOOK_FULL"}` {
		t.Fatalf("got %s", out)
	}
	if out := JSONWithEnumNumbers([]byte(`{"rejectReason":"ERROR_CODE_MIN_QTY"}`)); out != nil {
		t.Fatalf("got %s", out)
	}
}

func contains(s, sub string) bool {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return true
		}
	}
	return false
}
