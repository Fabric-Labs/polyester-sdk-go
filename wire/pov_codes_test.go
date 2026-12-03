package wire

import "testing"

// A POV refused over REST names its code as the ConnectRPC detail does, so a
// POV refusal reads alike on either transport.
func TestPovRefusalCodesReadAsTheirOrderCodes(t *testing.T) {
	for rest, want := range map[string]string{
		"POV_RATE_INVALID":         "ERROR_CODE_POV_RATE_INVALID",
		"POV_DURATION_INVALID":     "ERROR_CODE_POV_DURATION_INVALID",
		"POV_LIMIT_PRICE_REQUIRED": "ERROR_CODE_POV_LIMIT_PRICE_REQUIRED",
	} {
		if !IsRecognisedRESTCode(rest) {
			t.Fatalf("%s is not recognised", rest)
		}
		if got := ErrorCodeFromREST(rest); got != want {
			t.Fatalf("ErrorCodeFromREST(%s) = %q, want %q", rest, got, want)
		}
		if got := ErrorCodeFromREST(want); got != want {
			t.Fatalf("ErrorCodeFromREST(%s) = %q", want, got)
		}
	}
}
