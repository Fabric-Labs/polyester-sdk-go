package codecs

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
)

// publicIDVector is one entry of the contract's prefixed public ID vectors
// (descriptor/prefixed-public-ids.json), kept in testdata as published.
// With Mode "wire_decimal", Value is the decimal the API carries and Text the
// public ID it is written as; otherwise Text is the public ID read and Value
// the decimal it names. Error is set for an input the contract refuses.
type publicIDVector struct {
	Mode  string `json:"mode"`
	Kind  string `json:"kind"`
	Text  string `json:"text"`
	Value string `json:"value"`
	Error string `json:"error"`
}

func loadPublicIDVectors(t *testing.T) []publicIDVector {
	t.Helper()
	data, err := os.ReadFile("../testdata/prefixed_public_ids.json")
	if err != nil {
		t.Fatal(err)
	}
	var vectors []publicIDVector
	if err := json.Unmarshal(data, &vectors); err != nil {
		t.Fatal(err)
	}
	return vectors
}

// A transfer's public ID is "xfr_" and the base58 of its unsigned 128-bit
// value, which ConnectRPC carries as a decimal string: the contract's xfr
// vectors convert both ways, and what they refuse is refused.
func TestTransferRefsFollowTheContractVectors(t *testing.T) {
	encoded, decoded, refused := 0, 0, 0
	for _, v := range loadPublicIDVectors(t) {
		switch {
		case v.Kind == "xfr" && v.Mode == "wire_decimal":
			got, err := FormatTransferRef(v.Value)
			if v.Error != "" {
				if err == nil {
					t.Errorf("FormatTransferRef(%q) = %q, want a refusal (%s)", v.Value, got, v.Error)
				} else {
					refusedNaming(t, "transfer_id", err)
				}
				refused++
				continue
			}
			if err != nil || got != v.Text {
				t.Errorf("FormatTransferRef(%q) = %q, %v; want %q", v.Value, got, err, v.Text)
			}
			encoded++
		case v.Kind == "xfr" && v.Mode == "":
			got, err := ParseTransferRef(v.Text)
			if v.Error != "" {
				if err == nil {
					t.Errorf("ParseTransferRef(%q) = %q, want a refusal (%s)", v.Text, got, v.Error)
				} else {
					refusedNaming(t, "transfer reference", err)
				}
				refused++
				continue
			}
			if err != nil || got != v.Value {
				t.Errorf("ParseTransferRef(%q) = %q, %v; want %q", v.Text, got, err, v.Value)
			}
			if back, err := FormatTransferRef(v.Value); err != nil || back != v.Text {
				t.Errorf("FormatTransferRef(%q) = %q, %v; want %q back", v.Value, back, err, v.Text)
			}
			decoded++
		case !strings.HasPrefix(v.Text, transferRefPrefix):
			// Every other kind's public ID, valid or not, is not a transfer
			// reference.
			if got, err := ParseTransferRef(v.Text); err == nil {
				t.Errorf("ParseTransferRef(%q) = %q, want a refusal: not an xfr_ ID", v.Text, got)
			} else {
				refusedNaming(t, "transfer reference", err)
			}
		}
	}
	if encoded < 3 || decoded < 3 || refused < 5 {
		t.Fatalf("xfr vectors run: %d encoded, %d decoded, %d refused; the vectors file lost its xfr cases", encoded, decoded, refused)
	}
}

func TestTransferRefsConvertBothWays(t *testing.T) {
	for decimal, ref := range map[string]string{
		"0":                    "xfr_1",
		"1":                    "xfr_2",
		"57":                   "xfr_z",
		"58":                   "xfr_21",
		"77001":                "xfr_Ptc",
		"18446744073709551615": "xfr_jpXCZedGfVQ",
		"18446744073709551616": "xfr_jpXCZedGfVR",
		"27419385013475392777": "xfr_26eXRnDcxksa",
		// The largest unsigned 128-bit value.
		"340282366920938463463374607431768211455": "xfr_YcVfxkQb6JRzqk5kF2tNLv",
	} {
		if got, err := FormatTransferRef(decimal); err != nil || got != ref {
			t.Errorf("FormatTransferRef(%q) = %q, %v; want %q", decimal, got, err, ref)
		}
		if got, err := ParseTransferRef(ref); err != nil || got != decimal {
			t.Errorf("ParseTransferRef(%q) = %q, %v; want %q", ref, got, err, decimal)
		}
	}
}

// Only a canonical decimal, as ConnectRPC writes a transfer ID, is formatted:
// no sign, no leading zero, no spaces, nothing above the largest 128-bit
// value, and not a reference already.
func TestFormatTransferRefRefusesWhatIsNotADecimalTransferID(t *testing.T) {
	for _, decimal := range []string{
		"", "01", "00", "-1", "+1", " 1", "1 ", "1.0", "1e3", "1_000", "٣",
		"xfr_1", "xfr_Ptc",
		"340282366920938463463374607431768211456",
		"999999999999999999999999999999999999999999",
	} {
		if got, err := FormatTransferRef(decimal); err == nil {
			t.Errorf("FormatTransferRef(%q) = %q, want a refusal", decimal, got)
		} else {
			refusedNaming(t, "transfer_id", err)
		}
	}
}

// Only "xfr_" and a canonical base58 value that fits in 128 bits is read: a
// leading "1" is a base58 zero and would give one transfer two spellings.
func TestParseTransferRefRefusesWhatIsNotACanonicalReference(t *testing.T) {
	for name, refs := range map[string][]string{
		"wrong prefix": {"", "1", "77001", "Ptc", "XFR_Ptc", "Xfr_Ptc", "xfr-Ptc", "xfrPtc", "ord_Ptc", "acc_Ptc", "cnv_Ptc", " xfr_Ptc", "_Ptc"},
		"non-canonical": {
			"xfr_", "xfr_11", "xfr_12", "xfr_1Ptc", "xfr_0", "xfr_O", "xfr_I", "xfr_l",
			"xfr_Ptc ", "xfr_Ptc_2", "xfr_Pt c", "xfr_é", "xfr_\U0001F600",
		},
		"overflow": {
			"xfr_YcVfxkQb6JRzqk5kF2tNLw",
			"xfr_22222222222222222222222",
			"xfr_" + strings.Repeat("z", 40),
		},
	} {
		for _, ref := range refs {
			if got, err := ParseTransferRef(ref); err == nil {
				t.Errorf("%s: ParseTransferRef(%q) = %q, want a refusal", name, ref, got)
			} else {
				refusedNaming(t, "transfer reference", err)
			}
		}
	}
}
