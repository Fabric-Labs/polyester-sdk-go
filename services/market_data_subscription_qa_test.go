package services

import (
	"context"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Fabric-Labs/polyester-sdk-go/catalogs"
	overviewpb "github.com/Fabric-Labs/polyester-sdk-go/gen/marketoverview/v1"
	ob "github.com/Fabric-Labs/polyester-sdk-go/gen/orderbook/v1"
	"github.com/Fabric-Labs/polyester-sdk-go/internal/hardening"
	"github.com/Fabric-Labs/polyester-sdk-go/internal/wsconn"
	"github.com/Fabric-Labs/polyester-sdk-go/models"
	"github.com/Fabric-Labs/polyester-sdk-go/orderbook"
	"github.com/Fabric-Labs/polyester-sdk-go/realtime"
	"github.com/Fabric-Labs/polyester-sdk-go/transport"
	"google.golang.org/protobuf/proto"
)

// idleRealtime serves a realtime socket that acknowledges the connect and
// the subscribe and then publishes nothing.
func idleRealtime(t *testing.T) string {
	t.Helper()
	upgrader := wsconn.Upgrader{Subprotocols: []string{"centrifuge-protobuf"}}
	ws := hardening.NewTestServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer func() { _ = conn.Close() }()
		for _, ack := range [][]byte{{2, 8, 1}, {2, 8, 2}} {
			if _, _, err = conn.ReadMessage(); err != nil {
				return
			}
			if err = conn.WriteMessage(wsconn.BinaryMessage, ack); err != nil {
				return
			}
		}
		for {
			if _, _, err := conn.ReadMessage(); err != nil {
				return
			}
		}
	}))
	t.Cleanup(ws.Close)
	return "ws" + strings.TrimPrefix(ws.URL, "http")
}

// A refresh sends the symbols the subscription was created with, whatever
// the caller does to its slice afterwards.
func TestOverviewRefreshSendsTheSymbolsItWasCreatedWith(t *testing.T) {
	var mu sync.Mutex
	var requested [][]uint32
	api := hardening.NewTestServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		req := &overviewpb.ListMarketOverviewRequest{}
		_ = proto.Unmarshal(body, req)
		mu.Lock()
		requested = append(requested, req.GetSymbolId())
		mu.Unlock()
		w.Header().Set("Content-Type", "application/proto")
		out, _ := proto.Marshal(&overviewpb.ListMarketOverviewResponse{Markets: []*overviewpb.MarketOverview{{SymbolId: 1, LastPriceTicks: 1}}})
		_, _ = w.Write(out)
	}))
	t.Cleanup(api.Close)
	rt := realtime.NewClient(idleRealtime(t), api.URL, nil, nil, 200)
	t.Cleanup(rt.Close)
	factory := transport.NewFactory(transport.Config{APIURL: api.URL, Timeout: 10 * time.Second}, nil, nil)
	service := NewMarketOverviewService(factory, marketDataCatalogs(t), rt)
	symbols := []string{"BTC-USDT"}
	sub, err := service.CreateSubscription(context.Background(), MarketOverviewCreateSubscriptionOptions{Symbols: symbols})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(sub.Close)
	symbols[0] = "BONK-USDT"
	if err := sub.RefreshSnapshot(context.Background()); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(requested) != 2 {
		t.Fatalf("snapshot requests %v, want 2", requested)
	}
	for _, ids := range requested {
		if len(ids) != 1 || ids[0] != 1 {
			t.Fatalf("snapshot requests %v, want symbol_id [1] each time", requested)
		}
	}
}

// A subscription whose views go to OnEvent alone, never reading Updates(),
// is not failed by the queue nobody reads; Updates() read later starts from
// the newest views the queue kept.
func TestOverviewOnEventAloneOutlivesTheUpdatesQueue(t *testing.T) {
	svc, send, _, _ := overviewTicketService(t)
	events := make(chan []models.MarketOverviewEntry, 1)
	reported := make(chan error, 1)
	sub, err := svc.CreateSubscription(context.Background(), MarketOverviewCreateSubscriptionOptions{
		OnEvent: func(rows []models.MarketOverviewEntry) { events <- rows },
		OnError: func(err error) { reported <- err },
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(sub.Close)
	if rows, _ := overviewTicketNext(t, events); rows[0].LastPrice.Ticks() != 1 {
		t.Fatalf("snapshot %+v", rows)
	}
	const last = 120
	for price := int64(2); price <= last; price++ {
		send(overviewTicketFrame(price))
		if rows, _ := overviewTicketNext(t, events); rows[0].LastPrice.Ticks() != price {
			t.Fatalf("view %d: %+v", price, rows)
		}
	}
	select {
	case err := <-reported:
		t.Fatalf("OnEvent-only subscription failed: %v", err)
	default:
	}
	if err := sub.Err(); err != nil {
		t.Fatal(err)
	}
	updates := sub.Updates()
	for want := int64(last - 49); want <= last; want++ {
		rows, ok := overviewTicketNext(t, updates)
		if !ok || rows[0].LastPrice.Ticks() != want {
			t.Fatalf("kept view %+v (open %v), want price %d", rows, ok, want)
		}
	}
}

func TestOverviewListWithSendsTheRangeFilters(t *testing.T) {
	var got atomic.Pointer[overviewpb.ListMarketOverviewRequest]
	api := hardening.NewTestServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		req := &overviewpb.ListMarketOverviewRequest{}
		_ = proto.Unmarshal(body, req)
		got.Store(req)
		w.Header().Set("Content-Type", "application/proto")
		out, _ := proto.Marshal(&overviewpb.ListMarketOverviewResponse{})
		_, _ = w.Write(out)
	}))
	t.Cleanup(api.Close)
	factory := transport.NewFactory(transport.Config{APIURL: api.URL, Timeout: 10 * time.Second}, nil, nil)
	service := NewMarketOverviewService(factory, catalogs.NewManager(), nil)
	ticks, bps, usd := int64(1_000_000_000), int32(-250), int64(5_000_000)
	params := ListMarketOverviewParams{
		LastPrice: &overviewpb.PriceTicksRange{MaxTicks: &ticks},
		Change24h: &overviewpb.BpsRange{MinBps: &bps},
		Volume24h: &overviewpb.UsdVolumeRange{MinUsdScaled: &usd, MaxUsdScaled: &usd},
	}
	if _, err := service.ListWith(context.Background(), params); err != nil {
		t.Fatal(err)
	}
	req := got.Load()
	if req == nil {
		t.Fatal("nothing sent")
	}
	if !proto.Equal(req.GetLastPrice(), params.LastPrice) || !proto.Equal(req.GetChange_24H(), params.Change24h) || !proto.Equal(req.GetVolume_24H(), params.Volume24h) {
		t.Fatalf("ranges sent %v / %v / %v", req.GetLastPrice(), req.GetChange_24H(), req.GetVolume_24H())
	}
	if req.LastPrice.MinTicks != nil || req.Change_24H.MaxBps != nil {
		t.Fatalf("an unset bound was sent: %v", req)
	}
}

// A refresh reads the pair the subscription was created for, whatever the
// caller does to the SymbolID it passed afterwards.
func TestOrderbookRefreshReadsTheSymbolIDItWasCreatedFor(t *testing.T) {
	var mu sync.Mutex
	var requested []uint32
	api := hardening.NewTestServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		req := &ob.GetOrderBookRequest{}
		_ = proto.Unmarshal(body, req)
		mu.Lock()
		requested = append(requested, req.GetSymbolId())
		mu.Unlock()
		w.Header().Set("Content-Type", "application/proto")
		data, _ := proto.Marshal(&ob.GetOrderBookResponse{
			SymbolId: 1, BookSeq: 1, Available: true, Depth: req.GetDepth(),
			Bids: []*ob.PriceLevel{{PriceTicks: nestedRaw, QtyScaled: 1}},
		})
		_, _ = w.Write(data)
	}))
	t.Cleanup(api.Close)
	cats := catalogs.NewManager()
	if err := cats.HydrateSpotConfig(map[string]any{"pairs": []any{
		map[string]any{"symbol": "DOGE-USDT", "symbol_id": 1, "base_quantity_scale": 8},
		map[string]any{"symbol": "PEPE-USDT", "symbol_id": 2, "base_quantity_scale": 8},
	}}); err != nil {
		t.Fatal(err)
	}
	rt := realtime.NewClient(idleRealtime(t), api.URL, nil, nil, 200)
	t.Cleanup(rt.Close)
	svc := NewOrderbookService(transport.NewFactory(transport.Config{APIURL: api.URL, Timeout: 10 * time.Second}, nil, nil), cats, rt)
	id := uint32(1)
	sub, err := svc.CreateSubscription(context.Background(), CreateSubscriptionOptions{SymbolID: &id, Depth: 20})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(sub.Close)
	id = 2
	if err := sub.RefreshSnapshot(context.Background()); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(requested) != 2 || requested[0] != 1 || requested[1] != 1 {
		t.Fatalf("snapshot requests %v, want [1 1]", requested)
	}
}

// An order book whose views go to OnEvent alone, never reading Updates(), is
// not failed by the queue nobody reads.
func TestOrderbookOnEventAloneOutlivesTheUpdatesQueue(t *testing.T) {
	viewed := make(chan string, 1)
	failed := make(chan error, 1)
	sub, _, publish := nestedBucketStream(t, func(_ *orderbook.Subscription, view models.OrderbookData) {
		viewed <- view.BookSeq
	}, func(opts *CreateSubscriptionOptions) {
		opts.OnError = func(err error) {
			select {
			case failed <- err:
			default:
			}
		}
	})
	// More views than the 200 the Updates() queue holds. Each delta waits for
	// the view of the one before: a burst could overflow the realtime client's
	// own queue, which fails the subscription whoever reads the views.
	const deltas = 230
	for seq := uint64(1); seq <= deltas; seq++ {
		publish(bookTicketFrame(&ob.OrderBookDelta{
			SymbolId: 1, BookSeqStart: seq, BookSeqEnd: seq + 1,
			Bids: []*ob.PriceLevel{{PriceTicks: nestedRaw, QtyScaled: int64(seq + 1)}},
		}))
		select {
		case got := <-viewed:
			if want := strconv.FormatUint(seq+1, 10); got != want {
				t.Fatalf("OnEvent saw the view of sequence %s, want %s", got, want)
			}
		case err := <-failed:
			t.Fatalf("OnEvent-only order book failed at delta %d: %v", seq, err)
		case <-time.After(10 * time.Second):
			t.Fatalf("OnEvent did not see delta %d: %v", seq, sub.Err())
		}
	}
	select {
	case err := <-failed:
		t.Fatalf("OnEvent-only order book failed: %v", err)
	default:
	}
	if err := sub.Err(); err != nil {
		t.Fatalf("OnEvent-only order book failed: %v", err)
	}
}

// A SetBucket that OnEvent makes for the snapshot view of a refresh is shown
// right after that view, not at the next publication.
func TestOrderbookSetBucketDuringARefreshSnapshotShowsAtOnce(t *testing.T) {
	var refreshing atomic.Bool
	var once sync.Once
	sub, seen := nestedBucketSubscription(t, func(s *orderbook.Subscription, view models.OrderbookData) {
		if refreshing.Load() && view.Bids[0].Price.Ticks() == nestedRaw {
			once.Do(func() {
				if err := s.SetBucket("0.01"); err != nil {
					t.Error(err)
				}
			})
		}
	})
	refreshing.Store(true)
	if err := sub.RefreshSnapshot(context.Background()); err != nil {
		t.Fatal(err)
	}
	got := seen()
	want := []int64{nestedRaw, nestedRaw, nestedCent}
	if len(got) != len(want) || got[0] != want[0] || got[1] != want[1] || got[2] != want[2] {
		t.Fatalf("OnEvent saw %v, want %v", got, want)
	}
}
