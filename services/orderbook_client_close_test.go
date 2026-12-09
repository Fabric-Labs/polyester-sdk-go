package services

import (
	"context"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Fabric-Labs/polyester-sdk-go/catalogs"
	ob "github.com/Fabric-Labs/polyester-sdk-go/gen/orderbook/v1"
	"github.com/Fabric-Labs/polyester-sdk-go/internal/hardening"
	"github.com/Fabric-Labs/polyester-sdk-go/internal/wsconn"
	"github.com/Fabric-Labs/polyester-sdk-go/realtime"
	"github.com/Fabric-Labs/polyester-sdk-go/transport"
	"google.golang.org/protobuf/proto"
)

// Closing the realtime client stops a managed order book on it: Updates()
// closes, and the book reports nothing for the client's own close, rather
// than resubscribing to a closed client and reporting each attempt.
func TestRealtimeClientCloseStopsAManagedOrderbook(t *testing.T) {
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
			if _, _, err = conn.ReadMessage(); err != nil {
				return
			}
		}
	}))
	httpSrv := hardening.NewTestServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/proto")
		data, _ := proto.Marshal(&ob.GetOrderBookResponse{
			SymbolId: 1, BookSeq: 1, Available: true, Depth: requestedTier(r),
			Bids: []*ob.PriceLevel{{PriceTicks: 71_600_000, QtyScaled: 1}},
			Asks: []*ob.PriceLevel{{PriceTicks: 71_700_000, QtyScaled: 4}},
		})
		_, _ = w.Write(data)
	}))
	t.Cleanup(func() { ws.Close(); httpSrv.Close() })
	cats := catalogs.NewManager()
	if err := cats.HydrateSpotConfig(map[string]any{"pairs": []any{
		map[string]any{"symbol": "DOGE-USDT", "symbol_id": 1, "base_quantity_scale": 8},
	}}); err != nil {
		t.Fatal(err)
	}
	rt := realtime.NewClient("ws"+strings.TrimPrefix(ws.URL, "http"), httpSrv.URL, nil, nil, 200)
	svc := NewOrderbookService(transport.NewFactory(transport.Config{APIURL: httpSrv.URL, Timeout: 10 * time.Second}, nil, nil), cats, rt)
	var mu sync.Mutex
	var reported []error
	sub, err := svc.CreateSubscription(context.Background(), CreateSubscriptionOptions{
		Symbol: "DOGE-USDT", Depth: 20,
		OnError: func(err error) {
			mu.Lock()
			reported = append(reported, err)
			mu.Unlock()
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	rt.Close()
	deadline := time.After(5 * time.Second)
	for open := true; open; {
		select {
		case _, open = <-sub.Updates():
		case <-deadline:
			mu.Lock()
			defer mu.Unlock()
			t.Fatalf("Updates() still open after the client closed; reported %v", reported)
		}
	}
	mu.Lock()
	got := append([]error(nil), reported...)
	mu.Unlock()
	if len(got) != 0 {
		t.Fatalf("reported %v for the client's own close", got)
	}
	if err := sub.Err(); err != nil {
		t.Fatalf("Err() = %v after the client's close", err)
	}
	sub.Close()
}
