package polyester

import (
	"context"
	stderrors "errors"
	"sync"
	"testing"

	sdkerrors "github.com/Fabric-Labs/polyester-sdk-go/errors"
	"github.com/Fabric-Labs/polyester-sdk-go/models"
	"github.com/Fabric-Labs/polyester-sdk-go/realtime"
)

// A snapshot refresh caught inside Client.Close, after calls are refused and
// before the realtime client closes, fails with ErrClientClosed. That failure
// is the close itself: like everything else the close interrupts, it is not
// reported to OnError, and Err() stays nil.
func TestARefreshCaughtInsideClientCloseReportsNothing(t *testing.T) {
	client, err := New(Config{APIURL: "http://127.0.0.1:1", SkipCatalogHydration: true})
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var reported []error
	stream := realtime.NewSnapshotThenStream[models.SpotConfig, string](realtime.SnapshotThenStreamConfig[models.SpotConfig, string]{
		Client:                client.Realtime,
		Channel:               "public:test:proto",
		Decode:                func(b []byte) (string, error) { return string(b), nil },
		FetchSnapshot:         client.MarketData.GetSpotConfig,
		ReadPublication:       func(p string) []string { return []string{p} },
		ApplySnapshot:         func(models.SpotConfig, []string) {},
		ApplyLivePublications: func([]string) {},
		OnError: func(err error) {
			mu.Lock()
			reported = append(reported, err)
			mu.Unlock()
		},
	})
	var refreshErr error
	testHookCloseAfterRefusingCalls = func() { refreshErr = stream.RefreshSnapshot(context.Background()) }
	t.Cleanup(func() { testHookCloseAfterRefusingCalls = nil })

	_ = client.Close()

	if !stderrors.Is(refreshErr, sdkerrors.ErrClientClosed) {
		t.Fatalf("refresh inside Close: err = %v, want ErrClientClosed (the hook missed the window)", refreshErr)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(reported) != 0 {
		t.Fatalf("OnError got %v for the client's own close", reported)
	}
	if err := stream.Err(); err != nil {
		t.Fatalf("Err() = %v after the client's own close", err)
	}
}
