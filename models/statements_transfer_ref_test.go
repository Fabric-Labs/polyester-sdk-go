package models_test

import (
	"testing"

	"github.com/Fabric-Labs/polyester-sdk-go/codecs"
	"github.com/Fabric-Labs/polyester-sdk-go/models"
)

// Statement and ledger files written from devnet 0.94.2 on name transfers
// "xfr_" and base58, while Transfers.List keeps the decimal: the parsers keep
// the file's spelling, and codecs.ParseTransferRef / FormatTransferRef join a
// row to its transfer. A file written before keeps its decimal, as written.
func TestStatementFileRowsJoinTransfersThroughTransferRefs(t *testing.T) {
	transfer := models.LedgerTransfer{TransferID: "27419385013475392811"}

	ledger, err := models.ParseLedgerCSV("time,transfer_id,account,asset,type,side,amount,counterparty,balance,link_id,flow_id\r\n" +
		"2026-10-03T08:12:45.123456Z,xfr_26eXRnDcxktA,trading,USDT,trade_quote,debit,-100.5,trading_account,899.5,77,\r\n")
	if err != nil {
		t.Fatal(err)
	}
	statement, err := models.ParseStatementCSV("time,entry_id,type,account,asset,amount,fee,balance,link_id,flow_id\r\n" +
		"2026-10-03T08:12:45.123456Z,xfr_26eXRnDcxktA,trade,trading,USDT,-100.5,0.1,899.4,77,\r\n")
	if err != nil {
		t.Fatal(err)
	}
	for _, ref := range []string{ledger[0].TransferID, statement[0].EntryID} {
		if ref != "xfr_26eXRnDcxktA" {
			t.Fatalf("parsed ID = %q, want the file's xfr_26eXRnDcxktA as written", ref)
		}
		if id, err := codecs.ParseTransferRef(ref); err != nil || id != transfer.TransferID {
			t.Fatalf("ParseTransferRef(%q) = %q, %v; want %q", ref, id, err, transfer.TransferID)
		}
		if back, err := codecs.FormatTransferRef(transfer.TransferID); err != nil || back != ref {
			t.Fatalf("FormatTransferRef(%q) = %q, %v; want %q", transfer.TransferID, back, err, ref)
		}
	}

	older, err := models.ParseLedgerCSV("time,transfer_id,account,asset,type,side,amount,counterparty,balance,link_id,flow_id\r\n" +
		"2026-10-03T08:12:45.123456Z,27419385013475392811,trading,USDT,trade_quote,debit,-100.5,trading_account,899.5,77,\r\n")
	if err != nil || older[0].TransferID != transfer.TransferID {
		t.Fatalf("older ledger = %+v, %v; want its decimal kept", older, err)
	}
}
