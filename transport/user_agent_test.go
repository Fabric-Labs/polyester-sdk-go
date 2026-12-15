package transport

import (
	"context"
	"net/http"
	"sync"
	"testing"

	"connectrpc.com/connect"
	aiv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/ai/v1"
	"github.com/Fabric-Labs/polyester-sdk-go/gen/ai/v1/aiv1connect"
	"github.com/Fabric-Labs/polyester-sdk-go/internal/hardening"
	"github.com/Fabric-Labs/polyester-sdk-go/useragent"
)

// A Connect client built with ConnectOptions names the SDK in the
// User-Agent of a unary and of a streaming call, where connect-go would send
// its own default.
func TestConnectCallsSendTheSDKUserAgent(t *testing.T) {
	hardening.CaptureUpdateWarnings(t)
	var mu sync.Mutex
	var agents []string
	_, handler := aiv1connect.NewAssistantServiceHandler(aiv1connect.UnimplementedAssistantServiceHandler{})
	srv := hardening.NewTestServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		agents = append(agents, r.Header.Get("User-Agent"))
		mu.Unlock()
		handler.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	factory := NewFactory(Config{APIURL: srv.URL}, nil, nil)
	client := aiv1connect.NewAssistantServiceClient(factory.HTTP, srv.URL, factory.ConnectOptions(false)...)

	if _, err := client.SendMessage(context.Background(), connect.NewRequest(&aiv1.SendMessageRequest{})); connect.CodeOf(err) != connect.CodeUnimplemented {
		t.Fatalf("unary call: %v", err)
	}
	stream, err := client.WatchRun(context.Background(), connect.NewRequest(&aiv1.WatchRunRequest{}))
	if err != nil {
		t.Fatal(err)
	}
	for stream.Receive() {
	}
	if connect.CodeOf(stream.Err()) != connect.CodeUnimplemented {
		t.Fatalf("streaming call: %v", stream.Err())
	}
	_ = stream.Close()

	mu.Lock()
	defer mu.Unlock()
	if len(agents) != 2 {
		t.Fatalf("%d requests, want 2", len(agents))
	}
	for i, agent := range agents {
		if agent != useragent.String() {
			t.Errorf("request %d: User-Agent %q, want %q", i, agent, useragent.String())
		}
	}
}
