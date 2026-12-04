package services

import (
	"context"
	"testing"

	"github.com/Fabric-Labs/polyester-sdk-go/codecs/decode"
	ledger "github.com/Fabric-Labs/polyester-sdk-go/gen/ledger/read/v1"
	ledgerv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/ledger/v1"
)

// lendingTransferCodes are the lending reasons of the 0.94.2 contract.
var lendingTransferCodes = []ledgerv1.TransferCode{
	ledgerv1.TransferCode_LENDING_BORROW,
	ledgerv1.TransferCode_LENDING_SUPPLY,
	ledgerv1.TransferCode_LENDING_WITHDRAW,
	ledgerv1.TransferCode_LENDING_REPAY,
	ledgerv1.TransferCode_LENDING_LIQUIDATION_PURCHASE,
	ledgerv1.TransferCode_LENDING_LIQUIDATION_PENALTY,
	ledgerv1.TransferCode_LENDING_BACKSTOP_RELEASE,
	ledgerv1.TransferCode_LENDING_TREASURY_RESERVE_CREDIT,
	ledgerv1.TransferCode_LENDING_REVENUE_SWEEP,
	ledgerv1.TransferCode_LENDING_EMERGENCY_FUND_CREDIT,
	ledgerv1.TransferCode_LENDING_CREDIT_LINE_DRAW,
	ledgerv1.TransferCode_LENDING_YIELD_RESERVE_CREDIT,
	ledgerv1.TransferCode_LENDING_CREDIT_LINE_RECOVERY,
	ledgerv1.TransferCode_LENDING_YIELD_RESERVE_RETURN,
	ledgerv1.TransferCode_LENDING_TAKEOVER_COLLATERAL,
}

// Each lending reason filters a transfer list as sent, and so does a reason
// this SDK's generated code does not name.
func TestTransfersListWithSendsLendingTransferCodes(t *testing.T) {
	h := &readPreservationHandler{}
	factory, _ := newReadPreservationServices(t, h, "binary")
	service := NewTransfersService(factory, nil, nil, nil)
	codes := append(append([]ledgerv1.TransferCode{}, lendingTransferCodes...), 1999)
	for _, code := range codes {
		if _, err := service.ListWith(context.Background(), ListTransfersParams{TransferCode: int(code)}); err != nil {
			t.Fatalf("%v: %v", code, err)
		}
	}
	if len(h.calls) != len(codes) {
		t.Fatalf("calls = %d, want %d", len(h.calls), len(codes))
	}
	for i, code := range codes {
		if got := h.calls[i].(*ledger.ListTransfersRequest).GetTransferCode(); got != code {
			t.Fatalf("call %d sent %v, want %v", i, got, code)
		}
	}
}

// A transfer row keeps its reason's number, a lending one or one newer than
// this SDK.
func TestTransferRowKeepsLendingAndUnknownTransferCodes(t *testing.T) {
	for _, code := range append(append([]ledgerv1.TransferCode{}, lendingTransferCodes...), 1999) {
		row := decode.TransferRowFromProto(&ledger.TransferRow{TransferId: "1", TransferCode: code})
		if row.TransferType != int(code) {
			t.Fatalf("%v read as %d", code, row.TransferType)
		}
	}
}
