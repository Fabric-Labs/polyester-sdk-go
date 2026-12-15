package polyester

import (
	"context"
	stderrors "errors"
	"strings"
	"testing"

	sdkerrors "github.com/Fabric-Labs/polyester-sdk-go/errors"
	ledgerrdv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/ledger/read/v1"
	orderv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/orders/v1"
	transferv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/transfer/v1"
	triggersv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/triggers/v1"
	"github.com/Fabric-Labs/polyester-sdk-go/models"
	"google.golang.org/protobuf/proto"
)

// Public IDs as REST, the app and AI tools write them: the kind prefix and
// the base58 of the value the ConnectRPC wire carries.
const (
	restOrderID   = "ord_RAi47sggXAD"
	restOrderWire = uint64(10411407366224533270)

	restTriggerID   = "trg_LcyS6x5DzfH"
	restTriggerWire = uint64(8452474945647567088)

	restExportID   = "exp_BhF699ubTFx"
	restExportWire = uint64(4606952652040319771)

	restAccountID   = "acc_GirjJWxGoSZ"
	restAccountWire = uint64(6772965604983359082)
)

// lastRequest decodes the last request body the echo server read into msg.
func lastRequest(t *testing.T, bodies func() [][]byte, msg proto.Message) {
	t.Helper()
	all := bodies()
	if len(all) == 0 {
		t.Fatal("no request was sent")
	}
	if err := proto.Unmarshal(all[len(all)-1], msg); err != nil {
		t.Fatalf("decode request: %v", err)
	}
}

// An order ID copied from REST reads the order, which comes back named the
// same way.
func TestOrdersGetTakesAndReturnsAPrefixedOrderID(t *testing.T) {
	client, bodies := echoClient(t, &orderv1.GetOrderResponse{Order: &orderv1.Order{OrderId: restOrderWire, ClientOrderId: "cid-1"}})
	got, err := client.Orders.Get(context.Background(), nil, models.OrderKeyByID(restOrderID), nil, false, false)
	if err != nil {
		t.Fatalf("Orders.Get(%s): %v", restOrderID, err)
	}
	var req orderv1.GetOrderRequest
	lastRequest(t, bodies, &req)
	if req.GetOrderId() != restOrderWire {
		t.Errorf("GetOrderRequest.order_id = %d; want %d", req.GetOrderId(), restOrderWire)
	}
	if got.Order == nil || got.Order.OrderID != restOrderID {
		t.Errorf("Orders.Get(...).Order.OrderID = %+v; want %q", got.Order, restOrderID)
	}
}

// A trigger ID and a sub-account ID copied from REST read the trigger, which
// comes back with both IDs prefixed.
func TestTriggersGetTakesAndReturnsPrefixedIDs(t *testing.T) {
	sub := restAccountWire
	client, bodies := echoClient(t, &triggersv1.GetTriggerResponse{Trigger: &triggersv1.Trigger{TriggerId: restTriggerWire, SubaccountId: sub}})
	account := restAccountID
	got, err := client.Triggers.Get(context.Background(), nil, restTriggerID, &account)
	if err != nil {
		t.Fatalf("Triggers.Get(%s, %s): %v", restTriggerID, restAccountID, err)
	}
	var req triggersv1.GetTriggerRequest
	lastRequest(t, bodies, &req)
	if req.GetTriggerId() != restTriggerWire || req.GetSubaccountId() != restAccountWire {
		t.Errorf("GetTriggerRequest = trigger %d, sub-account %d; want %d, %d", req.GetTriggerId(), req.GetSubaccountId(), restTriggerWire, restAccountWire)
	}
	if got.TriggerID != restTriggerID || got.SubaccountID != restAccountID {
		t.Errorf("Triggers.Get(...) = trigger %q, sub-account %q; want %q, %q", got.TriggerID, got.SubaccountID, restTriggerID, restAccountID)
	}
}

// A statement export ID copied from REST reads the export, which comes back
// with its export and sub-account IDs prefixed.
func TestStatementsGetExportTakesAndReturnsPrefixedIDs(t *testing.T) {
	sub := restAccountWire
	client, bodies := echoClient(t, &ledgerrdv1.GetStatementExportResponse{Export: &ledgerrdv1.StatementExport{
		ExportId: restExportWire, SubaccountId: &sub, Status: ledgerrdv1.StatementExportStatus_STATEMENT_EXPORT_STATUS_QUEUED,
	}})
	got, err := client.Statements.GetExport(context.Background(), restExportID)
	if err != nil {
		t.Fatalf("Statements.GetExport(%s): %v", restExportID, err)
	}
	var req ledgerrdv1.GetStatementExportRequest
	lastRequest(t, bodies, &req)
	if req.GetExportId() != restExportWire {
		t.Errorf("GetStatementExportRequest.export_id = %d; want %d", req.GetExportId(), restExportWire)
	}
	if got.ExportID != restExportID || got.SubaccountID != restAccountID {
		t.Errorf("Statements.GetExport(...) = export %q, sub-account %q; want %q, %q", got.ExportID, got.SubaccountID, restExportID, restAccountID)
	}
}

// A dust conversion's ID is an unsigned 128-bit value the wire carries as
// decimal text; the SDK takes and returns it as "cnv_" and its base58.
func TestDustConversionsGetTakesAndReturnsAPrefixedConversionID(t *testing.T) {
	client, bodies := echoClient(t, &transferv1.GetDustConversionResponse{Conversion: &transferv1.DustConversion{ConversionId: "77001"}})
	got, err := client.DustConversions.Get(context.Background(), "cnv_Ptc", nil, nil)
	if err != nil {
		t.Fatalf("DustConversions.Get(cnv_Ptc): %v", err)
	}
	var req transferv1.GetDustConversionRequest
	lastRequest(t, bodies, &req)
	if req.GetConversionId() != "77001" {
		t.Errorf("GetDustConversionRequest.conversion_id = %q; want 77001", req.GetConversionId())
	}
	if got.ConversionID != "cnv_Ptc" {
		t.Errorf("DustConversions.Get(...).ConversionID = %q; want cnv_Ptc", got.ConversionID)
	}
}

// Every other spelling of a public ID is refused before sending, with a
// validation error naming the parameter and the prefix it takes: a bare
// base58 ID, another kind's prefix, a leading 1, zero and a value beyond
// the kind's range.
func TestPublicIDParametersRefuseEveryOtherSpelling(t *testing.T) {
	ctx := context.Background()
	bareOrder := strings.TrimPrefix(restOrderID, "ord_")
	cases := []struct {
		name, field, prefix string
		call                func(*Client) error
	}{
		{"bare order ID", "order_id", "ord_", func(c *Client) error {
			_, err := c.Orders.Get(ctx, nil, models.OrderKeyByID(bareOrder), nil, false, false)
			return err
		}},
		{"trigger ID as order ID", "order_id", "ord_", func(c *Client) error {
			_, err := c.Orders.Get(ctx, nil, models.OrderKeyByID(restTriggerID), nil, false, false)
			return err
		}},
		{"order ID with a leading 1", "order_id", "ord_", func(c *Client) error {
			_, err := c.Orders.Get(ctx, nil, models.OrderKeyByID("ord_1"+bareOrder), nil, false, false)
			return err
		}},
		{"zero order ID", "order_id", "ord_", func(c *Client) error {
			_, err := c.Orders.Get(ctx, nil, models.OrderKeyByID("ord_1"), nil, false, false)
			return err
		}},
		{"order ID beyond uint64", "order_id", "ord_", func(c *Client) error {
			_, err := c.Orders.Get(ctx, nil, models.OrderKeyByID("ord_jpXCZedGfVR"), nil, false, false)
			return err
		}},
		{"bare trigger ID", "trigger_id", "trg_", func(c *Client) error {
			_, err := c.Triggers.Get(ctx, nil, strings.TrimPrefix(restTriggerID, "trg_"), nil)
			return err
		}},
		{"order ID as trigger ID", "trigger_id", "trg_", func(c *Client) error {
			_, err := c.Triggers.Get(ctx, nil, restOrderID, nil)
			return err
		}},
		{"bare export ID", "export_id", "exp_", func(c *Client) error {
			_, err := c.Statements.GetExport(ctx, strings.TrimPrefix(restExportID, "exp_"))
			return err
		}},
		{"account ID as export ID", "export_id", "exp_", func(c *Client) error {
			_, err := c.Statements.GetExport(ctx, restAccountID)
			return err
		}},
		{"bare sub-account ID", "sub_account_id", "acc_", func(c *Client) error {
			bare := strings.TrimPrefix(restAccountID, "acc_")
			_, err := c.Triggers.Get(ctx, nil, restTriggerID, &bare)
			return err
		}},
		{"order ID as sub-account ID", "sub_account_id", "acc_", func(c *Client) error {
			id := restOrderID
			_, err := c.Triggers.Get(ctx, nil, restTriggerID, &id)
			return err
		}},
		{"decimal dust conversion ID", "conversion_id", "cnv_", func(c *Client) error {
			_, err := c.DustConversions.Get(ctx, "77001", nil, nil)
			return err
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			client, bodies := echoClient(t)
			err := tc.call(client)
			var validation *sdkerrors.ValidationError
			if !stderrors.As(err, &validation) {
				t.Fatalf("got %v; want a *errors.ValidationError", err)
			}
			if !strings.Contains(err.Error(), tc.field) || !strings.Contains(err.Error(), tc.prefix) {
				t.Errorf("error %q does not name %s and %s", err, tc.field, tc.prefix)
			}
			if n := len(bodies()); n != 0 {
				t.Errorf("%d requests sent; want the refusal before sending", n)
			}
		})
	}
}
