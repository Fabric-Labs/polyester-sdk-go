package codecs

import (
	"errors"
	"testing"

	sdkerrors "github.com/Fabric-Labs/polyester-sdk-go/errors"
	heatmapv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/marketdata/v1"
)

// A heatmap interval is an alias or an interval enum name in any case, as the
// Python and Rust SDKs take it; the aliases are lower case only.
func TestHeatmapIntervalTakesAnAliasOrAnEnumNameInAnyCase(t *testing.T) {
	for _, tc := range []struct {
		in    string
		want  heatmapv1.HeatmapInterval
		label string
	}{
		{"1s", heatmapv1.HeatmapInterval_INTERVAL_1S, "1s"},
		{"1m", heatmapv1.HeatmapInterval_INTERVAL_1M, "1m"},
		{"5m", heatmapv1.HeatmapInterval_INTERVAL_5M, "5m"},
		{"1h", heatmapv1.HeatmapInterval_INTERVAL_1H, "1h"},
		{"INTERVAL_1S", heatmapv1.HeatmapInterval_INTERVAL_1S, "1s"},
		{"interval_1m", heatmapv1.HeatmapInterval_INTERVAL_1M, "1m"},
		{"Interval_5M", heatmapv1.HeatmapInterval_INTERVAL_5M, "5m"},
		{"interval_1h", heatmapv1.HeatmapInterval_INTERVAL_1H, "1h"},
	} {
		got, err := ResolveHeatmapInterval(tc.in)
		if err != nil || got != tc.want {
			t.Errorf("ResolveHeatmapInterval(%q) = %v, %v; want %v", tc.in, got, err, tc.want)
		}
		label, err := HeatmapIntervalChannelLabel(tc.in)
		if err != nil || label != tc.label {
			t.Errorf("HeatmapIntervalChannelLabel(%q) = %q, %v; want %q", tc.in, label, err, tc.label)
		}
	}
}

func TestHeatmapIntervalRefusesEveryOtherValue(t *testing.T) {
	for _, in := range []string{"", "1M", "1H", " 1m", "INTERVAL_UNSPECIFIED", "interval_unspecified", "PEAK", "close", "15m"} {
		var validation *sdkerrors.ValidationError
		if _, err := ResolveHeatmapInterval(in); !errors.As(err, &validation) {
			t.Errorf("ResolveHeatmapInterval(%q) error = %v; want a ValidationError", in, err)
		}
		if _, err := HeatmapIntervalChannelLabel(in); !errors.As(err, &validation) {
			t.Errorf("HeatmapIntervalChannelLabel(%q) error = %v; want a ValidationError", in, err)
		}
	}
}
