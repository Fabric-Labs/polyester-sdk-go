package services

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"sync"
	"testing"
	"time"

	"connectrpc.com/connect"
	"github.com/Fabric-Labs/polyester-sdk-go/auth"
	"github.com/Fabric-Labs/polyester-sdk-go/catalogs"
	sdkerrors "github.com/Fabric-Labs/polyester-sdk-go/errors"
	market "github.com/Fabric-Labs/polyester-sdk-go/gen/marketdata/v1"
	"github.com/Fabric-Labs/polyester-sdk-go/gen/marketdata/v1/marketdatav1connect"
	"github.com/Fabric-Labs/polyester-sdk-go/internal/hardening"
	"github.com/Fabric-Labs/polyester-sdk-go/transport"
	"google.golang.org/protobuf/proto"
)

// tradeTsNs is a trade's TsNs: 2026-11-30T13:39:53.193339465Z.
const tradeTsNs = "1796045993193339465"

// tradesHandler answers GetTrades with no trades and keeps every request.
type tradesHandler struct {
	marketdatav1connect.UnimplementedMarketDataServiceHandler
	mu       sync.Mutex
	requests []*market.GetTradesRequest
}

func (h *tradesHandler) GetTrades(_ context.Context, r *connect.Request[market.GetTradesRequest]) (*connect.Response[market.GetTradesResponse], error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.requests = append(h.requests, proto.Clone(r.Msg).(*market.GetTradesRequest))
	return connect.NewResponse(&market.GetTradesResponse{}), nil
}

func newTradesService(t *testing.T, h *tradesHandler, wire string) *MarketDataService {
	t.Helper()
	mux := http.NewServeMux()
	path, handler := marketdatav1connect.NewMarketDataServiceHandler(h)
	mux.Handle(path, handler)
	srv := hardening.NewTestServer(mux)
	t.Cleanup(srv.Close)
	creds, err := auth.LoadCredentials("ak_test", auth.GenerateEd25519Keypair().SecretKeyHex.Reveal(), false)
	if err != nil {
		t.Fatal(err)
	}
	cfg := transport.DefaultConfig()
	cfg.APIURL = srv.URL
	cfg.WireFormat = transport.WireFormatFromString(wire)
	cats := catalogs.NewManager()
	if err := cats.HydrateSpotConfig(map[string]any{"pairs": []any{map[string]any{
		"symbol": "BTC-USDT", "symbol_id": float64(1), "base_quantity_scale": float64(8),
	}}}); err != nil {
		t.Fatal(err)
	}
	return NewMarketDataService(transport.NewFactory(cfg, creds, nil), cats, nil)
}

// tsNsTime is a trade's TsNs as the time.Time a caller bounds with.
func tsNsTime(t *testing.T, tsNs string) time.Time {
	t.Helper()
	ns, err := strconv.ParseInt(tsNs, 10, 64)
	if err != nil {
		t.Fatal(err)
	}
	return time.Unix(0, ns).UTC()
}

type wantBound struct{ seconds, nanos int64 }

func boundOf(t *testing.T, req *market.GetTradesRequest, end bool) *wantBound {
	t.Helper()
	ts := req.GetStartTime()
	if end {
		ts = req.GetEndTime()
	}
	if ts == nil {
		return nil
	}
	return &wantBound{ts.GetSeconds(), int64(ts.GetNanos())}
}

func split(ns int64) *wantBound { return &wantBound{ns / 1_000_000_000, ns % 1_000_000_000} }

func TestGetTradesWithBoundsATradeToTheNanosecond(t *testing.T) {
	trade := tsNsTime(t, tradeTsNs)
	symbol := "BTC-USDT"
	for _, wire := range []string{"binary", "json"} {
		for _, tc := range []struct {
			name       string
			start, end *time.Time
		}{
			{"the trade's own time as both bounds", &trade, &trade},
			{"one nanosecond either side", ptrTime(trade.Add(-time.Nanosecond)), ptrTime(trade.Add(time.Nanosecond))},
			{"across a second boundary", ptrTime(time.Unix(1796045993, 0).Add(-time.Nanosecond)), ptrTime(time.Unix(1796045993, 0))},
			{"an end alone", nil, &trade},
		} {
			t.Run(wire+"/"+tc.name, func(t *testing.T) {
				h := &tradesHandler{}
				_, err := newTradesService(t, h, wire).GetTradesWith(context.Background(), GetTradesParams{
					Symbol: &symbol, Limit: 10, Start: tc.start, End: tc.end,
				})
				if err != nil {
					t.Fatal(err)
				}
				if len(h.requests) != 1 {
					t.Fatalf("requests = %d", len(h.requests))
				}
				req := h.requests[0]
				for _, bound := range []struct {
					end  bool
					want *time.Time
				}{{false, tc.start}, {true, tc.end}} {
					got := boundOf(t, req, bound.end)
					if bound.want == nil {
						if got != nil {
							t.Fatalf("end=%v: bound %+v sent, want none", bound.end, got)
						}
						continue
					}
					if want := split(bound.want.UnixNano()); got == nil || *got != *want {
						t.Fatalf("end=%v: bound %+v, want %+v", bound.end, got, want)
					}
				}
				if req.GetSymbolId() != 1 || req.GetLimit() != 10 {
					t.Fatalf("request %+v", req)
				}
			})
		}
	}
	if got := split(trade.UnixNano()); got.nanos != 193_339_465 {
		t.Fatalf("trade nanos %d", got.nanos)
	}
}

func TestGetTradesWithRefusesAStartAfterItsEndBeforeSending(t *testing.T) {
	trade := tsNsTime(t, tradeTsNs)
	symbol := "BTC-USDT"
	h := &tradesHandler{}
	_, err := newTradesService(t, h, "binary").GetTradesWith(context.Background(), GetTradesParams{
		Symbol: &symbol, Start: ptrTime(trade.Add(time.Nanosecond)), End: &trade,
	})
	var validation *sdkerrors.ValidationError
	if !errors.As(err, &validation) {
		t.Fatalf("error %T %v, want *errors.ValidationError", err, err)
	}
	if len(h.requests) != 0 {
		t.Fatalf("requests sent: %d", len(h.requests))
	}
}

func TestGetTradesWithRefusesABoundOutsideTheTimestampRange(t *testing.T) {
	symbol := "BTC-USDT"
	h := &tradesHandler{}
	_, err := newTradesService(t, h, "binary").GetTradesWith(context.Background(), GetTradesParams{
		Symbol: &symbol, End: ptrTime(time.Date(10000, 1, 1, 0, 0, 0, 0, time.UTC)),
	})
	var validation *sdkerrors.ValidationError
	if !errors.As(err, &validation) || len(h.requests) != 0 {
		t.Fatalf("error %T %v, requests %d; want *errors.ValidationError and none sent", err, err, len(h.requests))
	}
}

func TestGetTradesKeepsItsRequest(t *testing.T) {
	symbol := "BTC-USDT"
	token := "next"
	h := &tradesHandler{}
	if _, err := newTradesService(t, h, "binary").GetTrades(context.Background(), &symbol, nil, 20, &token); err != nil {
		t.Fatal(err)
	}
	req := h.requests[0]
	if req.GetStartTime() != nil || req.GetEndTime() != nil || req.GetLimit() != 20 || req.GetPageToken() != "next" {
		t.Fatalf("request %+v", req)
	}
}

func ptrTime(v time.Time) *time.Time { return &v }
