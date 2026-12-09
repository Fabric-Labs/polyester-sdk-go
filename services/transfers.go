package services

import (
	"context"
	"math"

	"github.com/Fabric-Labs/polyester-sdk-go/codecs"
	"github.com/Fabric-Labs/polyester-sdk-go/codecs/decode"
	"github.com/Fabric-Labs/polyester-sdk-go/errors"
	ledgerrdv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/ledger/read/v1"
	"github.com/Fabric-Labs/polyester-sdk-go/gen/ledger/read/v1/ledgerrdv1connect"
	ledgerv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/ledger/v1"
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
	// Since lists transfers at or after this time, in UTC epoch microseconds;
	// nil sets no lower bound. The API refuses a bound above
	// 9223372036854775 (the largest nanosecond time in int64, in whole
	// microseconds).
	Since *int64
	// Until lists transfers at or before this time, in UTC epoch
	// microseconds; nil sets no upper bound. Both bounds are inclusive and
	// sent as given. An Until of 0 is a bound at the epoch: the page is
	// empty, and the API refuses a page token with it. A negative Until, or
	// one before Since (other than 0), is refused before sending with an
	// *errors.ValidationError. The API refuses a bound above
	// 9223372036854775, as for Since.
	Until *int64
	// TransferCode lists only transfers with this reason, a
	// ledger.v1.TransferCode value, the same number a row carries in
	// models.LedgerTransfer.TransferType (for example 1000 for DEPOSIT, or
	// int(ledgerv1.TransferCode_LENDING_SUPPLY) for funds supplied to a
	// lending pool). A number the generated enum does not name yet is sent
	// as given. 0 lists every reason.
	TransferCode int
	// PageToken continues from an earlier page's NextPageToken. A token is
	// bound to the filters it was returned for: send it with the same
	// account, TransferCode, Since, Until and Reversed. "" reads the first
	// page.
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
	req := &ledgerrdv1.ListTransfersRequest{Limit: parsedLimit, Reversed: params.Reversed, PageToken: params.PageToken}
	// A mistake that can't be put on the wire is refused first: a transfer
	// code outside int32, a sub-account ID that is no public ID, a negative
	// bound. Then the request's schema, as the API checks it: its message
	// rule on the bounds, then its fields (the limit). A sub-account of 0,
	// which the API refuses in its handler, comes last.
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
	if err := zeroSubAccountRefusal(sub); err != nil {
		return models.TransfersList{}, err
	}
	if parsed, err := codecs.ParseOptionalSubaccountID(sub); err != nil {
		return models.TransfersList{}, err
	} else if parsed != nil {
		req.SubaccountId = parsed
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

func (s *TransfersService) Subscribe(ctx context.Context, accountID any) (*realtime.Subscription[realtime.Event[models.LedgerTransfer]], error) {
	return SubscribeAccountProtoBatch(ctx, s.realtime, "private:ledger:transfers:{account_id}:proto", accountID, s.defaultAccountID, decode.LedgerTransferBatchFromBytes)
}
