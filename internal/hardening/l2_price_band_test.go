package hardening_test

import (
	"context"
	stderrors "errors"
	"net/http"
	"testing"
	"time"

	"connectrpc.com/connect"
	polyester "github.com/Fabric-Labs/polyester-sdk-go"
	"github.com/Fabric-Labs/polyester-sdk-go/catalogs"
	sdkerrors "github.com/Fabric-Labs/polyester-sdk-go/errors"
	marketdatav1 "github.com/Fabric-Labs/polyester-sdk-go/gen/marketdata/v1"
	"github.com/Fabric-Labs/polyester-sdk-go/gen/marketdata/v1/marketdatav1connect"
	"github.com/Fabric-Labs/polyester-sdk-go/internal/hardening"
	"github.com/Fabric-Labs/polyester-sdk-go/models"
	"github.com/Fabric-Labs/polyester-sdk-go/services"
	"google.golang.org/protobuf/proto"
)

var priceBandPairs = map[string]any{"pairs": []any{map[string]any{
	"symbol": "DOGE-USDT", "symbol_id": float64(7), "base_quantity_scale": float64(8),
}}}

func activePriceBand(updateID uint64) *marketdatav1.GetPriceBandResponse {
	return &marketdatav1.GetPriceBandResponse{Band: &marketdatav1.LivePriceBand{
		SymbolId: 7, State: marketdatav1.PriceBandState_ACTIVE,
		ReferencePriceTicks: proto.Int64(2_000_000_000), ReferenceSource: marketdatav1.PriceBandReferenceSource_LAST_TRADE,
		MaxBuyPriceTicks: proto.Int64(2_100_000_000), MinSellPriceTicks: proto.Int64(1_900_000_000),
		Epoch: 3, UpdateId: updateID, AsOfTsNs: 1_000, ValidUntilTsNs: 5_000,
	}}
}

func requireActivePriceBand(t *testing.T, band models.LivePriceBand, updateID uint64) {
	t.Helper()
	if band.SymbolID != 7 || band.State != "active" || band.ReferenceSource != "last_trade" || band.Epoch != 3 || band.UpdateID != updateID ||
		band.MaxBuyPrice == nil || band.MaxBuyPrice.Ticks() != 2_100_000_000 ||
		band.MinSellPrice == nil || band.MinSellPrice.Ticks() != 1_900_000_000 ||
		band.MinBuyPrice != nil || band.MaxSellPrice != nil ||
		!band.FreshAt(time.Unix(0, 5_000)) || band.FreshAt(time.Unix(0, 5_001)) {
		t.Fatalf("band = %+v, want the active band with update ID %d", band, updateID)
	}
}

// priceBandServer answers GetPriceBand with resp, or err, and keeps every
// requested pair.
type priceBandServer struct {
	marketdatav1connect.UnimplementedMarketDataServiceHandler
	resp      *marketdatav1.GetPriceBandResponse
	err       error
	requested []uint32
}

func (s *priceBandServer) GetPriceBand(_ context.Context, req *connect.Request[marketdatav1.GetPriceBandRequest]) (*connect.Response[marketdatav1.GetPriceBandResponse], error) {
	s.requested = append(s.requested, req.Msg.GetSymbolId())
	if s.err != nil {
		return nil, s.err
	}
	return connect.NewResponse(s.resp), nil
}

func newPriceBandClient(t *testing.T, server *priceBandServer, wire string, pairs map[string]any) *polyester.Client {
	t.Helper()
	mux := http.NewServeMux()
	mux.Handle(marketdatav1connect.NewMarketDataServiceHandler(server))
	srv := hardening.NewTestServer(mux)
	t.Cleanup(srv.Close)
	client, err := polyester.New(polyester.Config{
		APIURL: srv.URL, WSURL: "ws://127.0.0.1:1/unused", WireFormat: wire, Timeout: 5 * time.Second, SkipCatalogHydration: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = client.Close() })
	if pairs != nil {
		if err := client.Catalogs.HydrateSpotConfig(pairs); err != nil {
			t.Fatal(err)
		}
	}
	return client
}

// GetPriceBand reads one pair's band without credentials, by symbol or by ID
// alone, the ID without catalogs too, in both wire formats.
func TestL2GetPriceBandReadsThePairsBand(t *testing.T) {
	symbol, id := "DOGE-USDT", uint32(7)
	for _, wire := range []string{"binary", "json"} {
		for _, tc := range []struct {
			name     string
			pairs    map[string]any
			symbol   *string
			symbolID *uint32
		}{
			{"symbol", priceBandPairs, &symbol, nil},
			{"symbol ID", priceBandPairs, nil, &id},
			{"symbol ID without catalogs", nil, nil, &id},
		} {
			server := &priceBandServer{resp: activePriceBand(41)}
			band, err := newPriceBandClient(t, server, wire, tc.pairs).MarketData.GetPriceBand(context.Background(), tc.symbol, tc.symbolID)
			if err != nil {
				t.Fatalf("%s/%s: %v", wire, tc.name, err)
			}
			requireActivePriceBand(t, band, 41)
			if len(server.requested) != 1 || server.requested[0] != 7 {
				t.Fatalf("%s/%s: requested pairs %v, want 7 once", wire, tc.name, server.requested)
			}
		}
	}
}

func TestL2GetPriceBandWithoutACurrentBandNamesTheCode(t *testing.T) {
	id := uint32(7)
	for _, code := range []string{"PRICE_BAND_STALE", "PRICE_BAND_UNKNOWN"} {
		server := &priceBandServer{err: connect.NewError(connect.CodeUnavailable, stderrors.New(code))}
		_, err := newPriceBandClient(t, server, "binary", nil).MarketData.GetPriceBand(context.Background(), nil, &id)
		var unavailable *sdkerrors.ServerError
		if !stderrors.As(err, &unavailable) || unavailable.Error() != code || unavailable.Code != code {
			t.Fatalf("%s: err = %T %+v, want a *errors.ServerError with it as the message and code", code, err, err)
		}
		if !sdkerrors.IsRetryable(err) || sdkerrors.MutationOutcomeUnknown(err) {
			t.Fatalf("%s: retryable %t, outcome unknown %t; want a refusal to retry", code, sdkerrors.IsRetryable(err), sdkerrors.MutationOutcomeUnknown(err))
		}
	}
}

func TestL2GetPriceBandRefusesAReplyWithoutABand(t *testing.T) {
	id := uint32(7)
	server := &priceBandServer{resp: &marketdatav1.GetPriceBandResponse{}}
	_, err := newPriceBandClient(t, server, "binary", nil).MarketData.GetPriceBand(context.Background(), nil, &id)
	var contract *sdkerrors.ResponseContractError
	if !stderrors.As(err, &contract) {
		t.Fatalf("err = %T %v, want a *errors.ResponseContractError", err, err)
	}
}

// A price band call that names no pair, one the catalogs do not list or the
// ID 0 is refused before anything is sent.
func TestL2PriceBandCallsRefuseAMissingPair(t *testing.T) {
	unknown, zero := "NOPE-USDT", uint32(0)
	server := &priceBandServer{resp: activePriceBand(41)}
	client := newPriceBandClient(t, server, "binary", priceBandPairs)
	for name, pair := range map[string]struct {
		symbol   *string
		symbolID *uint32
	}{
		"none": {}, "unknown symbol": {symbol: &unknown}, "ID 0": {symbolID: &zero},
	} {
		_, readErr := client.MarketData.GetPriceBand(context.Background(), pair.symbol, pair.symbolID)
		_, subErr := client.MarketData.SubscribePriceBand(context.Background(), pair.symbol, pair.symbolID)
		for call, err := range map[string]error{"read": readErr, "subscribe": subErr} {
			var validation *sdkerrors.ValidationError
			if !stderrors.As(err, &validation) {
				t.Errorf("%s/%s: err = %T %v, want a *errors.ValidationError", name, call, err, err)
			}
		}
	}
	if len(server.requested) != 0 {
		t.Fatalf("requested pairs %v, want nothing sent", server.requested)
	}
}

// SubscribePriceBand reads the pair's protobuf channel, whose publications
// are the read's reply, and delivers the "unknown" band the server sends when
// none is current.
func TestL2SubscribePriceBandStreamsThePairsBand(t *testing.T) {
	const channel = "public:spot:market:price_band:7:proto"
	ws := hardening.SpawnCentrifugoHistory()
	t.Cleanup(ws.Close)
	ws.KeepHistory(channel, "e1", hardening.Recovery{})
	tokens := hardening.NewTestServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"token":"t"}`))
	}))
	t.Cleanup(tokens.Close)
	rt := newRT(ws.WSURL(), tokens.URL, testCreds(t), 5*time.Second)
	t.Cleanup(rt.Close)
	cats := catalogs.NewManager()
	if err := cats.HydrateSpotConfig(priceBandPairs); err != nil {
		t.Fatal(err)
	}
	symbol := "DOGE-USDT"
	sub, err := services.NewMarketDataService(nil, cats, rt).SubscribePriceBand(context.Background(), &symbol, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer sub.Close()
	ws.AwaitSubscribed(t, channel)
	for _, msg := range []*marketdatav1.GetPriceBandResponse{
		activePriceBand(41),
		{Band: &marketdatav1.LivePriceBand{SymbolId: 7, State: marketdatav1.PriceBandState_UNKNOWN, Epoch: 3, UpdateId: 41}},
	} {
		payload, err := proto.Marshal(msg)
		if err != nil {
			t.Fatal(err)
		}
		ws.Publish(channel, payload)
	}
	got := receiveN(t, sub, 2)
	requireActivePriceBand(t, got[0], 41)
	if got[1].State != "unknown" || got[1].MaxBuyPrice != nil || got[1].FreshAt(time.Unix(0, 0)) {
		t.Fatalf("band = %+v, want an unknown one without prices", got[1])
	}
}

// A REST problem with a price band code is a refusal to retry only as the
// answer to the price band read. As the answer to another market data read it
// names no code of that call: an unknown outcome, not retryable, with the
// code kept.
func TestL2PriceBandProblemCodesReadOnlyForThePriceBandRead(t *testing.T) {
	id := uint32(7)
	for _, code := range []string{"PRICE_BAND_STALE", "PRICE_BAND_UNKNOWN"} {
		srv := hardening.NewTestServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/problem+json")
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte(`{"code":"` + code + `","status":503,"detail":"try again"}`))
		}))
		t.Cleanup(srv.Close)
		for _, wire := range []string{"binary", "json"} {
			client, err := polyester.New(polyester.Config{
				APIURL: srv.URL, WSURL: "ws://127.0.0.1:1/unused", WireFormat: wire, Timeout: 5 * time.Second, SkipCatalogHydration: true,
			})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = client.Close() })
			if err := client.Catalogs.HydrateSpotConfig(priceBandPairs); err != nil {
				t.Fatal(err)
			}
			_, bandErr := client.MarketData.GetPriceBand(context.Background(), nil, &id)
			_, tradesErr := client.MarketData.GetTrades(context.Background(), nil, &id, 10, nil)
			_, configErr := client.MarketData.GetSpotConfig(context.Background())
			for call, got := range map[string]struct {
				err     error
				refusal bool
			}{"GetPriceBand": {bandErr, true}, "GetTrades": {tradesErr, false}, "GetSpotConfig": {configErr, false}} {
				var server *sdkerrors.ServerError
				if !stderrors.As(got.err, &server) || server.Code != code || server.Status != http.StatusServiceUnavailable {
					t.Fatalf("%s/%s/%s: err = %T %+v, want a *errors.ServerError with the code at 503", code, wire, call, got.err, got.err)
				}
				if sdkerrors.IsRetryable(got.err) != got.refusal || sdkerrors.MutationOutcomeUnknown(got.err) == got.refusal {
					t.Errorf("%s/%s/%s: retryable %t, outcome unknown %t; want %t, %t", code, wire, call,
						sdkerrors.IsRetryable(got.err), sdkerrors.MutationOutcomeUnknown(got.err), got.refusal, !got.refusal)
				}
			}
		}
	}
}
