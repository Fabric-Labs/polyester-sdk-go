package polyester

import (
	"context"
	"io"
	"net/http"
	"testing"

	"github.com/Fabric-Labs/polyester-sdk-go/auth"
	"github.com/Fabric-Labs/polyester-sdk-go/internal/hardening"
	"github.com/Fabric-Labs/polyester-sdk-go/models"
	"github.com/Fabric-Labs/polyester-sdk-go/publicid"
)

// Over the JSON wire format the server names ERROR_CODE_CELL_BOOK_FULL and
// TRIGGER_FAILURE_REASON_CELL_BOOK_FULL, which the generated enums do not
// name yet: an order's reject reason and a trigger event's failure and fire
// refusal reasons still read "cell_book_full", as over binary.
func TestJSONAnswersKeepCellBookFull(t *testing.T) {
	answers := map[string]string{
		"/orders.v1.OrdersReadService/GetOrder": `{"order":{"orderId":"42","status":"ORDER_STATUS_REJECTED","rejectReason":"ERROR_CODE_CELL_BOOK_FULL"}}`,
		"/triggers.v1.TriggersService/ListTriggerEvents": `{"events":[` +
			`{"triggerId":"7","eventType":"EVENT_FAILED","failureReason":"TRIGGER_FAILURE_REASON_CELL_BOOK_FULL"},` +
			`{"triggerId":"7","eventType":"EVENT_FIRE_REFUSED","fireRefusalReason":"TRIGGER_FAILURE_REASON_CELL_BOOK_FULL"}]}`,
	}
	srv := hardening.NewTestServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		body, ok := answers[r.URL.Path]
		if !ok {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, body)
	}))
	t.Cleanup(srv.Close)
	keypair := auth.GenerateEd25519Keypair()
	client, err := New(Config{APIURL: srv.URL, APIKeyID: "ak_json", APIPrivateKey: keypair.SecretKeyHex, WireFormat: "json", SkipCatalogHydration: true})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = client.Close() })
	ctx := context.Background()

	read, err := client.Orders.Get(ctx, nil, models.OrderKeyByID(publicid.Format(publicid.Order, 42)), nil, false, false)
	if err != nil {
		t.Fatal(err)
	}
	if read.Order.RejectReason != "cell_book_full" {
		t.Fatalf("reject reason = %q", read.Order.RejectReason)
	}

	events, err := client.Triggers.ListEvents(ctx, nil, publicid.Format(publicid.Trigger, 7), nil, 0, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(events.Events) != 2 || events.Events[0].FailureReason != "cell_book_full" || events.Events[1].FireRefusalReason != "cell_book_full" {
		t.Fatalf("events = %+v", events.Events)
	}
}

// Reading the names keeps the JSON parse as strict as it is: an answer with
// trailing data or a repeated field is refused, named or not.
func TestJSONAnswersNamingCellBookFullStayStrict(t *testing.T) {
	for name, body := range map[string]string{
		"trailing data":  `{"order":{"orderId":"42","status":"ORDER_STATUS_REJECTED","rejectReason":"ERROR_CODE_CELL_BOOK_FULL"}}{}`,
		"repeated field": `{"order":{"orderId":"41","orderId":"42","status":"ORDER_STATUS_REJECTED","rejectReason":"ERROR_CODE_CELL_BOOK_FULL"}}`,
	} {
		t.Run(name, func(t *testing.T) {
			srv := hardening.NewTestServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				_, _ = io.Copy(io.Discard, r.Body)
				w.Header().Set("Content-Type", "application/json")
				_, _ = io.WriteString(w, body)
			}))
			t.Cleanup(srv.Close)
			keypair := auth.GenerateEd25519Keypair()
			client, err := New(Config{APIURL: srv.URL, APIKeyID: "ak_json", APIPrivateKey: keypair.SecretKeyHex, WireFormat: "json", SkipCatalogHydration: true})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = client.Close() })
			read, err := client.Orders.Get(context.Background(), nil, models.OrderKeyByID(publicid.Format(publicid.Order, 42)), nil, false, false)
			if err == nil {
				t.Fatalf("read %+v, want the answer refused", read.Order)
			}
		})
	}
}
