package services

import (
	"context"
	"fmt"
	"math"
	"time"

	"github.com/Fabric-Labs/polyester-sdk-go/codecs"
	"github.com/Fabric-Labs/polyester-sdk-go/codecs/decode"
	"github.com/Fabric-Labs/polyester-sdk-go/errors"
	ledgerrdv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/ledger/read/v1"
	"github.com/Fabric-Labs/polyester-sdk-go/gen/ledger/read/v1/ledgerrdv1connect"
	ledgerv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/ledger/v1"
	"github.com/Fabric-Labs/polyester-sdk-go/internal/protorule"
	"github.com/Fabric-Labs/polyester-sdk-go/models"
	"github.com/Fabric-Labs/polyester-sdk-go/realtime"
	"github.com/Fabric-Labs/polyester-sdk-go/transport"
)

type TransfersService struct {
	transport        *transport.Factory
	scoped           ScopedSubAccount
	defaultAccountID *string
	realtime         RealtimeClient
}

func NewTransfersService(factory *transport.Factory, defaultSubAccountID *string, realtime RealtimeClient, defaultAccountID *string) *TransfersService {
	return &TransfersService{transport: factory, scoped: ScopedSubAccount{DefaultSubAccountID: defaultSubAccountID}, realtime: realtime, defaultAccountID: defaultAccountID}
}

func (s *TransfersService) client() ledgerrdv1connect.LedgerReadServiceClient {
	return ledgerrdv1connect.NewLedgerReadServiceClient(s.transport.HTTP, s.transport.Config.APIURL, s.transport.ConnectOptions(true)...)
}

// ListTransfersParams selects a page of ledger transfers for ListWith.
type ListTransfersParams struct {
	// Account and SubAccountID select the account as for List.
	Account      AccountScope
	SubAccountID *string
	// Limit is the page size; 0 uses the server's default.
	Limit int
	// Reversed lists newest first; false lists oldest first.
	Reversed bool
	// Since lists transfers at or after this time, in UTC epoch
	// microseconds. Nil (or 0) leads the pages through the whole transfer
	// history up to Until, so follow NextPageToken until it is empty. A set
	// Since limits the range to at most 31 days: without Until the window
	// ends at the server's clock, which refuses a Since alone more than 31
	// days back with ERROR_CODE_TIME_RANGE_TOO_LONG. A page token keeps its
	// first page's range: send the same bounds with it. The API refuses a
	// bound above 9223372036854775 (the largest nanosecond time in int64, in
	// whole microseconds). Such a bound is sent as given, except with a
	// sub-account of 0: the API checks the bound first, so it is refused
	// before sending with the API's refusal of the bound.
	Since *int64
	// Until lists transfers at or before this time, in UTC epoch
	// microseconds; nil ends the window at the server's clock (or at Since,
	// when that is later). Both bounds are inclusive and sent as given, but
	// bounds more than 31 days apart are refused before sending with
	// ERROR_CODE_TIME_RANGE_TOO_LONG. An Until of 0 is a bound at the epoch: the page is
	// empty, and the API refuses a page token with it. A negative Until, or
	// one before Since (other than 0), is refused before sending with an
	// *errors.ValidationError. A bound above 9223372036854775 is sent or
	// refused as for Since.
	Until *int64
	// TransferCode lists only transfers with this reason, a
	// ledger.v1.TransferCode value, the same number a row carries in
	// models.LedgerTransfer.TransferType (for example 1000 for DEPOSIT, or
	// int(ledgerv1.TransferCode_LENDING_SUPPLY) for funds supplied to a
	// lending pool). A number the generated enum does not name yet is sent
	// as given, for the API to refuse if it does not define it either. Its
	// request validation checks the code after the bounds' rule and the
	// limit and before the page token, so such a code with a later mistake
	// may be refused before sending for the later one. 0 lists every reason.
	TransferCode int
	// Ledger lists only transfers of this asset: its ledger ID (LedgerID in
	// the spot configuration), the number a row carries in
	// models.LedgerTransfer.AssetID. 0 lists every asset.
	Ledger uint32
	// PageToken continues from an earlier page's NextPageToken. A token is
	// bound to the filters it was returned for: send it with the same
	// account, TransferCode, Ledger, Since, Until and Reversed. "" reads the
	// first page. A token over 512 characters, which the API's request
	// validation refuses, is refused before sending with an
	// *errors.ValidationError.
	PageToken string
}

// List reads a page. Pass its opaque NextPageToken as the final argument to
// continue with the same account, filters and direction. An empty token ends
// paging. Use ListWith to list one transfer reason.
func (s *TransfersService) List(ctx context.Context, account AccountScope, subAccountID *string, limit int, reversed bool, since *int64, pageToken ...string) (models.TransfersList, error) {
	if len(pageToken) > 1 {
		return models.TransfersList{}, &errors.ValidationError{Msg: "at most one page token is allowed"}
	}
	params := ListTransfersParams{Account: account, SubAccountID: subAccountID, Limit: limit, Reversed: reversed, Since: since}
	if len(pageToken) == 1 {
		params.PageToken = pageToken[0]
	}
	return s.ListWith(ctx, params)
}

// ListWith reads a page of ledger transfers selected by params. An empty
// NextPageToken ends paging.
func (s *TransfersService) ListWith(ctx context.Context, params ListTransfersParams) (models.TransfersList, error) {
	parsedLimit, err := PaginationLimit(params.Limit, "limit")
	if err != nil {
		return models.TransfersList{}, err
	}
	req := &ledgerrdv1.ListTransfersRequest{Limit: parsedLimit, Reversed: params.Reversed, Ledger: params.Ledger, PageToken: params.PageToken}
	// A mistake that can't be put on the wire is refused first: a transfer
	// code outside int32, a sub-account ID that is no public ID, a negative
	// bound. Then the request's schema, as the API checks it: its message
	// rule on the bounds, then its fields in declaration order (the limit,
	// then the page token). Then the API's handler: a bound above its
	// maximum, which the SDK otherwise sends as given, comes before a
	// sub-account of 0, which comes last.
	if params.TransferCode < 0 || params.TransferCode > math.MaxInt32 {
		return models.TransfersList{}, &errors.ValidationError{Msg: "transfer_code must be a ledger.v1.TransferCode value, or 0 for every reason"}
	}
	req.TransferCode = ledgerv1.TransferCode(params.TransferCode)
	sub, err := s.scoped.resolveWriteSubAccountID(params.SubAccountID, params.Account)
	if err != nil {
		return models.TransfersList{}, err
	}
	if params.Since != nil {
		if *params.Since < 0 {
			return models.TransfersList{}, &errors.ValidationError{Msg: "since must be non-negative (UTC epoch microseconds)"}
		}
		req.TsMinUs = uint64(*params.Since)
	}
	if params.Until != nil {
		if *params.Until < 0 {
			return models.TransfersList{}, &errors.ValidationError{Msg: "until must be non-negative (UTC epoch microseconds)"}
		}
		until := uint64(*params.Until)
		req.TsMaxUs = &until
	}
	// The request's message rule: an upper bound other than 0 is at or
	// after the lower bound.
	if req.TsMaxUs != nil && *req.TsMaxUs != 0 && *req.TsMaxUs < req.TsMinUs {
		return models.TransfersList{}, timestampRangeRefusal()
	}
	if err := codecs.CheckPageLimit(req); err != nil {
		return models.TransfersList{}, err
	}
	if err := pageTokenRefusal(req); err != nil {
		return models.TransfersList{}, err
	}
	if err := zeroSubAccountRefusal(sub); err != nil {
		if bound := transferBoundRefusal(req); bound != nil {
			return models.TransfersList{}, bound
		}
		return models.TransfersList{}, err
	}
	if parsed, err := codecs.ParseOptionalSubaccountID(sub); err != nil {
		return models.TransfersList{}, err
	} else if parsed != nil {
		req.SubaccountId = parsed
	}
	// Last, as the handler checks it: one call reads at most 31 days. A bound
	// alone is the server's to resolve against its own clock, and a bound
	// above the maximum is sent for the server to refuse first.
	if req.TsMinUs != 0 && req.TsMaxUs != nil && *req.TsMaxUs != 0 && transferBoundRefusal(req) == nil &&
		*req.TsMaxUs-req.TsMinUs > uint64(codecs.HistoryListMaxRange.Microseconds()) {
		return models.TransfersList{}, &errors.ValidationError{
			Msg:  "since is more than 31 days before until; ask for at most 31 days per call",
			Code: ledgerrdv1.ErrorCode_ERROR_CODE_TIME_RANGE_TOO_LONG.String(),
		}
	}
	return UnaryAuthDecoded(ctx, s.transport, s.client().ListTransfers, req, decode.TransfersListFromProto)
}

// timestampRangeRefusal is the refusal of an Until before Since: the
// request's message rule list_transfers.timestamp_range_valid, which names no
// field. The API answers it with no ledger ErrorCode, so it carries none.
func timestampRangeRefusal() error {
	const msg = "until must not be before since"
	// The violation's message is the rule's own, as the API's request
	// validation answers it.
	violations := []errors.FieldViolation{{FieldPath: "", RuleID: "list_transfers.timestamp_range_valid", Message: "ts_max_us must be >= ts_min_us when both are set"}}
	return &errors.ValidationError{Msg: msg, Metadata: errors.ViolationMetadata(violations), Violations: violations}
}

// pageTokenRefusal is the refusal of a page token the request's schema
// refuses (its max_len, in characters), nil for none. The violation reads as
// the API's request validation names it; the API answers it with no ledger
// ErrorCode, so it carries none.
func pageTokenRefusal(req *ledgerrdv1.ListTransfersRequest) error {
	err := codecs.CheckContractString(req, "page_token", req.GetPageToken(), "page_token")
	validation, ok := err.(*errors.ValidationError)
	if !ok {
		return err
	}
	ruleID, message, ok := protorule.StringViolation(req, "page_token", req.GetPageToken())
	if !ok {
		return err
	}
	violations := []errors.FieldViolation{{FieldPath: "page_token", RuleID: ruleID, Message: message}}
	return &errors.ValidationError{Msg: validation.Msg, Metadata: errors.ViolationMetadata(violations), Violations: violations}
}

// maxTransferBoundUs is the largest ts_min_us or ts_max_us the API accepts:
// the largest nanosecond time in int64, in whole microseconds.
const maxTransferBoundUs = math.MaxInt64 / 1_000

// transferBoundRefusal is the API handler's refusal of a bound above
// maxTransferBoundUs, ts_min_us first, with its message and no code; nil
// for none. The SDK sends such a bound as given, and refuses it only where
// the handler would meet it before a mistake the SDK refuses itself.
func transferBoundRefusal(req *ledgerrdv1.ListTransfersRequest) error {
	for _, bound := range []struct {
		field string
		value uint64
	}{{"ts_min_us", req.GetTsMinUs()}, {"ts_max_us", req.GetTsMaxUs()}} {
		if bound.value > maxTransferBoundUs {
			through := time.UnixMicro(maxTransferBoundUs).UTC().Format(time.RFC3339Nano)
			return &errors.ValidationError{Msg: fmt.Sprintf("%s=%d is outside the supported range 0 to %d Unix microseconds (through %s)", bound.field, bound.value, maxTransferBoundUs, through)}
		}
	}
	return nil
}

// Subscribe streams the account's ledger transfer legs. TransferID, AccountCode
// and IsDebit identify a leg, and a later leg with the same identity replaces
// the earlier one: do not drop it as a duplicate, it can carry details the first
// one lacked. A deposit or withdrawal leg whose details take longer than a few
// minutes arrives without its flow ID, external chain or address, and usually
// again once they are known.
func (s *TransfersService) Subscribe(ctx context.Context, accountID any) (*realtime.Subscription[realtime.Event[models.LedgerTransfer]], error) {
	return SubscribeAccountProtoBatch(ctx, s.realtime, "private:ledger:transfers:{account_id}:proto", accountID, s.defaultAccountID, decode.LedgerTransferBatchFromBytes)
}
