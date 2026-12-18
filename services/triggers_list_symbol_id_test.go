package services

import (
	"context"
	"errors"
	"strings"
	"testing"

	sdkerrors "github.com/Fabric-Labs/polyester-sdk-go/errors"
	"github.com/Fabric-Labs/polyester-sdk-go/models"
)

// Triggers.List takes a market by its numeric ID, as the Rust SDK does: sent
// as given, refused when 0 or when given with a symbol.
func TestListTriggersBySymbolID(t *testing.T) {
	handler := &typedReadHandler{}
	svc := newTypedReadService(t, handler, "binary", true)
	ctx := context.Background()
	one, unlisted := uint32(1), uint32(99)
	for _, id := range []*uint32{&one, &unlisted} {
		if _, err := svc.List(ctx, nil, nil, nil, nil, 10, nil, models.ListTriggersOptions{SymbolID: id}); err != nil {
			t.Fatal(err)
		}
	}
	symbol := "BTC-USDT"
	if _, err := svc.List(ctx, nil, nil, &symbol, nil, 10, nil); err != nil {
		t.Fatal(err)
	}
	sent := handler.listRequests()
	if len(sent) != 3 || sent[0].GetSymbolId() != 1 || sent[1].GetSymbolId() != 99 || sent[2].GetSymbolId() != 1 {
		t.Fatalf("sent %+v", sent)
	}

	zero := uint32(0)
	blank := "  "
	for _, tc := range []struct {
		name     string
		symbol   *string
		id       *uint32
		contains string
	}{
		{"zero", nil, &zero, "symbol_id must be non-zero when explicitly supplied"},
		{"zero with a symbol", &symbol, &zero, "symbol_id must be non-zero when explicitly supplied"},
		{"both", &symbol, &one, "symbol or symbol_id, not both"},
		{"blank symbol with an ID", &blank, &one, "must not be blank"},
	} {
		_, err := svc.List(ctx, nil, nil, tc.symbol, nil, 10, nil, models.ListTriggersOptions{SymbolID: tc.id})
		var validation *sdkerrors.ValidationError
		if !errors.As(err, &validation) || !strings.Contains(validation.Msg, tc.contains) {
			t.Errorf("%s: want ValidationError naming %q, got %v", tc.name, tc.contains, err)
		}
	}
	if got := len(handler.listRequests()); got != 3 {
		t.Fatalf("refused lists sent %d more requests", got-3)
	}
}
