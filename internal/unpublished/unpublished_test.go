package unpublished

import "testing"

func TestNamesInEnumFieldsAreSplicedAsNumbers(t *testing.T) {
	body := `{ "order" : {"rejectReason":"ERROR_CODE_CELL_BOOK_FULL", "clientOrderId":"ERROR_CODE_CELL_BOOK_FULL","big":12345678901234567890},` +
		`"events":[{"failureReason" :"TRIGGER_FAILURE_REASON_CELL_BOOK_FULL","fireRefusalReason":"TRIGGER_FAILURE_REASON_CELL_BOOK_FULL","rejectReason":"ERROR_CODE_MIN_QTY","nested":{"reject_reason":"ERROR_CODE_CELL_BOOK_FULL"}}]}`
	want := `{ "order" : {"rejectReason":338, "clientOrderId":"ERROR_CODE_CELL_BOOK_FULL","big":12345678901234567890},` +
		`"events":[{"failureReason" :322,"fireRefusalReason":322,"rejectReason":"ERROR_CODE_MIN_QTY","nested":{"reject_reason":338}}]}`
	if got := string(JSONWithEnumNumbers([]byte(body))); got != want {
		t.Fatalf("got  %s\nwant %s", got, want)
	}
	// Every other byte is the body's own: trailing data and a repeated field
	// stay for the parse to refuse.
	for body, want := range map[string]string{
		`{"order":{"rejectReason":"ERROR_CODE_CELL_BOOK_FULL"}}{}`:                             `{"order":{"rejectReason":338}}{}`,
		`{"order":{"orderId":"41","orderId":"42","rejectReason":"ERROR_CODE_CELL_BOOK_FULL"}}`: `{"order":{"orderId":"41","orderId":"42","rejectReason":338}}`,
	} {
		if got := string(JSONWithEnumNumbers([]byte(body))); got != want {
			t.Fatalf("got %s, want %s", got, want)
		}
	}
	for _, body := range []string{
		// A name in another enum's field, or a key, is left alone.
		`{"rejectReason":"TRIGGER_FAILURE_REASON_CELL_BOOK_FULL"}`,
		`{"ERROR_CODE_CELL_BOOK_FULL":"x"}`,
		`{"rejectReason":"ERROR_CODE_MIN_QTY"}`,
		// A body the walk can't read is parsed as sent.
		`{"rejectReason":"ERROR_CODE_CELL_BOOK_FULL"`,
		`{"rejectReason" "ERROR_CODE_CELL_BOOK_FULL"}`,
	} {
		if got := JSONWithEnumNumbers([]byte(body)); got != nil {
			t.Fatalf("%s: got %s, want nil", body, got)
		}
	}
}
