package services

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/Fabric-Labs/polyester-sdk-go/codecs"
	sdkerrors "github.com/Fabric-Labs/polyester-sdk-go/errors"
	orderv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/orders/v1"
	"github.com/Fabric-Labs/polyester-sdk-go/models"
)

func createTwap(service *TriggersService, opts codecs.CreateTriggerOptions) error {
	_, err := service.Create(context.Background(), nil, "BTC-USDT", "twap", nil, "buy", models.QtyFromDecimal("0.01"), "market", nil, "", "", nil, nil, false, opts)
	return err
}

// A TWAP sends its jitter flag and slice size variance as given, 0 to 2000
// basis points; left out, it sends neither (no jitter, even slices).
func TestTwapSendsJitterAndSliceSizeVariance(t *testing.T) {
	for _, tc := range []struct {
		jitter   *bool
		variance *int32
	}{
		{nil, nil},
		{optionPtr(true), optionPtr(int32(0))},
		{optionPtr(false), optionPtr(int32(2000))},
		{optionPtr(true), optionPtr(int32(1))},
	} {
		for _, wire := range []string{"binary", "json"} {
			t.Run(fmt.Sprintf("%s/%v/%v", wire, tc.jitter, tc.variance), func(t *testing.T) {
				h := &twapHandler{}
				service := newTwapService(t, h, wire)
				opts := baseTriggerOptions("twap")
				opts.TwapJitterEnabled, opts.TwapSliceSizeVarianceBps = tc.jitter, tc.variance
				if err := createTwap(service, opts); err != nil {
					t.Fatal(err)
				}
				h.mu.Lock()
				defer h.mu.Unlock()
				if len(h.creates) != 1 {
					t.Fatalf("creates=%d", len(h.creates))
				}
				twap := h.creates[0].GetTrigger().GetTwap()
				wantJitter, wantVariance := tc.jitter != nil && *tc.jitter, int32(0)
				if tc.variance != nil {
					wantVariance = *tc.variance
				}
				if twap.GetJitterEnabled() != wantJitter || twap.GetSliceSizeVarianceBps() != wantVariance {
					t.Fatalf("sent jitter=%v variance=%d, want %v %d", twap.GetJitterEnabled(), twap.GetSliceSizeVarianceBps(), wantJitter, wantVariance)
				}
			})
		}
	}
}

// A slice size variance outside 0..2000 is refused before sending with the
// code the API answers, ERROR_CODE_TWAP_SIZE_VARIANCE_INVALID, after the
// TWAP's duration and slice interval, as the API checks them.
func TestTwapRefusesASliceSizeVarianceOutOfRange(t *testing.T) {
	for _, tc := range []struct {
		name     string
		variance int32
		duration int64
		code     orderv1.ErrorCode
		msg      string
	}{
		{"above", 2001, 60000, orderv1.ErrorCode_ERROR_CODE_TWAP_SIZE_VARIANCE_INVALID, "twap_slice_size_variance_bps 2001 is outside 0..2000"},
		{"negative", -1, 60000, orderv1.ErrorCode_ERROR_CODE_TWAP_SIZE_VARIANCE_INVALID, "twap_slice_size_variance_bps -1 is outside 0..2000"},
		{"duration first", 2001, 999, orderv1.ErrorCode_ERROR_CODE_TWAP_DURATION_INVALID, "twap_duration_ms 999 is outside 1000..9223372036854775807"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := &twapHandler{}
			service := newTwapService(t, h, "binary")
			opts := baseTriggerOptions("twap")
			opts.TwapDurationMs = optionPtr(tc.duration)
			opts.TwapSliceIntervalMs = optionPtr(int64(100))
			opts.TwapSliceSizeVarianceBps = optionPtr(tc.variance)
			err := createTwap(service, opts)
			var validation *sdkerrors.ValidationError
			if !errors.As(err, &validation) || validation.Code != tc.code.String() || validation.Msg != tc.msg {
				t.Fatalf("want %s %q, got %#v", tc.code, tc.msg, err)
			}
			h.mu.Lock()
			defer h.mu.Unlock()
			if len(h.creates) != 0 {
				t.Fatalf("a refused variance sent %d requests", len(h.creates))
			}
		})
	}
}

// The jitter flag is a TWAP's only: another trigger type refuses it.
func TestJitterAppliesOnlyToTwap(t *testing.T) {
	h := &twapHandler{}
	service := newTwapService(t, h, "binary")
	_, err := service.Create(context.Background(), nil, "BTC-USDT", "stop_loss", optionPtr(models.PriceFromDecimal("100")), "sell", models.QtyFromDecimal("0.01"), "market", nil, "", "", nil, nil, false, codecs.CreateTriggerOptions{TwapJitterEnabled: optionPtr(false)})
	var validation *sdkerrors.ValidationError
	if !errors.As(err, &validation) || validation.Msg != "twap_jitter_enabled applies only to twap" {
		t.Fatalf("got %v", err)
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if len(h.creates) != 0 {
		t.Fatalf("sent %d requests", len(h.creates))
	}
}
