package services

import (
	"context"
	"fmt"
	"iter"

	"github.com/Fabric-Labs/polyester-sdk-go/codecs"
	"github.com/Fabric-Labs/polyester-sdk-go/codecs/decode"
	"github.com/Fabric-Labs/polyester-sdk-go/errors"
	transferv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/transfer/v1"
	"github.com/Fabric-Labs/polyester-sdk-go/gen/transfer/v1/transferv1connect"
	"github.com/Fabric-Labs/polyester-sdk-go/internal/localrefusal"
	"github.com/Fabric-Labs/polyester-sdk-go/models"
	"github.com/Fabric-Labs/polyester-sdk-go/transport"
)

// DustConversionsService converts dust, Trading balances too small to trade,
// into one target asset at index prices less a disclosed fee. A conversion
// moves every source and credits the payout atomically, or moves nothing.
//
// A balance is dust when no open market accepts an order for it at the
// current index price and it is worth at most 10 USD; one conversion takes at
// most 20 balances worth at most 200 USD together; an account converts once
// every 6 hours (refused conversions excepted), and each target has a daily
// limit. No step-up is needed: the value stays in the account.
//
// Every call is signed. Quote, Convert, Get and List need CONVERT_DUST on an
// API key's policy (and, for a sub-account, on the sub-account's policy);
// ListBalances needs READ_BALANCES.
//
// Refusals: ERROR_CODE_DUST_QUOTE_EXPIRED, DUST_PRICE_MOVED,
// DUST_BALANCE_CHANGED, DUST_NOT_ELIGIBLE, DUST_CONVERSION_FAILED and
// DUST_TARGET_UNAVAILABLE (the target has no current price) mean quote
// again; DUST_WINDOW_ACTIVE and
// DUST_DAILY_LIMIT mean try much later and are not retryable;
// ERROR_CODE_DUST_BUSY is retryable shortly (errors.IsRetryable). With
// DUST_NOT_ELIGIBLE, errors.APIError.DustNotEligible names each balance that
// does not convert and why, and DustPayoutRoundsToZero whether the payout
// rounds down to zero instead.
type DustConversionsService struct {
	transport *transport.Factory
	scoped    ScopedSubAccount
}

func NewDustConversionsService(factory *transport.Factory, defaultSubAccountID *string) *DustConversionsService {
	return &DustConversionsService{transport: factory, scoped: ScopedSubAccount{DefaultSubAccountID: defaultSubAccountID}}
}

func (s *DustConversionsService) client() transferv1connect.DustConversionServiceClient {
	return transferv1connect.NewDustConversionServiceClient(s.transport.HTTP, s.transport.Config.APIURL, s.transport.ConnectOptions(true)...)
}

// ListBalances previews the account's available Trading balances with their
// eligibility and the payout the eligible ones would bring now into
// targetAssetID; 0 judges them for the first target. It reserves nothing.
// Account and subAccountID select the account as for InternalTransfers.Create.
func (s *DustConversionsService) ListBalances(ctx context.Context, targetAssetID uint32, account AccountScope, subAccountID *string) (models.DustBalances, error) {
	req := &transferv1.ListDustBalancesRequest{TargetAssetId: targetAssetID}
	if err := s.scoped.ApplyOptionalSubaccountID(&req.SubaccountId, account, subAccountID); err != nil {
		return models.DustBalances{}, err
	}
	return UnaryAuthDecoded(ctx, s.transport, s.client().ListDustBalances, req, decode.DustBalancesFromProto)
}

// Quote prices every eligible balance of the account into targetAssetID
// (required, one of ListBalances' Targets) for 30 seconds, the highest-valued
// 20 first. It reserves nothing. A quote with no QuoteID converts nothing;
// its Balances say why. QuoteWith selects the balances to convert.
func (s *DustConversionsService) Quote(ctx context.Context, targetAssetID uint32, account AccountScope, subAccountID *string) (models.DustQuote, error) {
	return s.QuoteWith(ctx, QuoteDustParams{TargetAssetID: targetAssetID, Account: account, SubAccountID: subAccountID})
}

// QuoteDustParams selects what DustConversions.QuoteWith prices.
type QuoteDustParams struct {
	// TargetAssetID is the asset to convert into: required, one of
	// ListBalances' Targets.
	TargetAssetID uint32
	// SourceAssetIDs selects the balances to convert, by asset ID: at most
	// codecs.DustQuoteSourceAssetIDsMax distinct positive IDs. Empty quotes
	// every eligible balance, the highest-valued 20 first, as Quote does.
	// A selected balance is judged as without a selection, except the
	// 20-balance limit, which applies to the selection itself: a balance
	// ListBalances shows "source_limit" can be selected. With a selection,
	// the quote's Balances, Prices, GrossUSD and Payout cover only the
	// selected balances, every one a source. When any of them does not
	// convert, the whole quote is refused with FAILED_PRECONDITION and
	// ERROR_CODE_DUST_NOT_ELIGIBLE, whose message names the refused asset
	// IDs. The *errors.APIError's DustNotEligible lists each refused balance
	// with its AssetID and Eligibility (such as "target_asset" or
	// "tradable"); it is nil over REST, whose refusal names the IDs only in
	// its message. An asset the account holds no available Trading balance of is
	// refused as "no_balance". A repeated ID, an ID 0 or more than 20 IDs is
	// refused before sending (the API refuses them and deduplicates
	// nothing).
	SourceAssetIDs []uint32
	// Account and SubAccountID select the account as for
	// InternalTransfers.Create.
	Account      AccountScope
	SubAccountID *string
}

// QuoteWith prices the dust params selects for 30 seconds. It reserves
// nothing. Convert converts exactly the sources the quote holds. A quote
// with no QuoteID converts nothing: no balance is eligible, or the payout
// rounds to zero; its Balances say why.
func (s *DustConversionsService) QuoteWith(ctx context.Context, params QuoteDustParams) (models.DustQuote, error) {
	if params.TargetAssetID == 0 {
		return models.DustQuote{}, &errors.ValidationError{Msg: "target_asset_id is required"}
	}
	if err := checkDustSources(params.SourceAssetIDs); err != nil {
		return models.DustQuote{}, err
	}
	req := &transferv1.QuoteDustConversionRequest{TargetAssetId: params.TargetAssetID}
	if len(params.SourceAssetIDs) > 0 {
		req.SourceAssetIds = append([]uint32(nil), params.SourceAssetIDs...)
	}
	if err := s.scoped.ApplyOptionalSubaccountID(&req.SubaccountId, params.Account, params.SubAccountID); err != nil {
		return models.DustQuote{}, err
	}
	return UnaryAuthDecoded(ctx, s.transport, s.client().QuoteDustConversion, req, decode.DustQuoteFromProto)
}

// checkDustSources refuses a selection the contract refuses: more than
// codecs.DustQuoteSourceAssetIDsMax IDs, an ID 0 or a repeated one.
func checkDustSources(ids []uint32) error {
	if len(ids) > codecs.DustQuoteSourceAssetIDsMax {
		return &errors.ValidationError{Msg: fmt.Sprintf("source_asset_ids holds at most %d IDs, not %d", codecs.DustQuoteSourceAssetIDsMax, len(ids))}
	}
	seen := make(map[uint32]struct{}, len(ids))
	for i, id := range ids {
		if id == 0 {
			return &errors.ValidationError{Msg: fmt.Sprintf("source_asset_ids[%d] must be a positive asset ID", i)}
		}
		if _, dup := seen[id]; dup {
			return &errors.ValidationError{Msg: fmt.Sprintf("source_asset_ids[%d] repeats asset %d", i, id)}
		}
		seen[id] = struct{}{}
	}
	return nil
}

// Convert converts a quote at current index prices, or returns the conversion
// already made under idempotencyKey. Every source must still be the whole
// balance the quote showed. The answer is "completed", or "processing" when
// the outcome is not known yet: poll Get with its ConversionID. Retrying with
// the same idempotency key returns the same conversion. A reply without its
// conversion returns a *errors.ResponseContractError; retry with the same key.
func (s *DustConversionsService) Convert(ctx context.Context, quoteID, idempotencyKey string, account AccountScope, subAccountID *string) (models.DustConversion, error) {
	req := &transferv1.CreateDustConversionRequest{QuoteId: quoteID, IdempotencyKey: idempotencyKey}
	if err := codecs.CheckContractString(req, "quote_id", quoteID, "quote_id"); err != nil {
		return models.DustConversion{}, err
	}
	if err := codecs.CheckContractString(req, "idempotency_key", idempotencyKey, "idempotency_key"); err != nil {
		return models.DustConversion{}, err
	}
	// After the fields' own rules: a string that holds NUL is refused.
	if err := localrefusal.First(
		localrefusal.NUL(transferv1.ErrorCode_ERROR_CODE_INVALID_REQUEST, "quote_id", quoteID),
		localrefusal.NUL(transferv1.ErrorCode_ERROR_CODE_INVALID_REQUEST, "idempotency_key", idempotencyKey),
	); err != nil {
		return models.DustConversion{}, err
	}
	if err := s.scoped.ApplyOptionalSubaccountID(&req.SubaccountId, account, subAccountID); err != nil {
		return models.DustConversion{}, err
	}
	return UnaryAuthDecoded(ctx, s.transport, s.client().CreateDustConversion, req, decode.DustConversionFromCreate)
}

// Get reads one of the account's conversions.
func (s *DustConversionsService) Get(ctx context.Context, conversionID string, account AccountScope, subAccountID *string) (models.DustConversion, error) {
	req := &transferv1.GetDustConversionRequest{}
	id, err := codecs.ParseFieldDecimalID(req, "conversion_id", conversionID, "conversion_id")
	if err != nil {
		return models.DustConversion{}, err
	}
	req.ConversionId = id
	if err := s.scoped.ApplyOptionalSubaccountID(&req.SubaccountId, account, subAccountID); err != nil {
		return models.DustConversion{}, err
	}
	return UnaryAuthDecoded(ctx, s.transport, s.client().GetDustConversion, req, echoed("GetDustConversion", "conversion_id", codecs.PublicID(req, "conversion_id"), func(msg *transferv1.GetDustConversionResponse) (string, bool) {
		return codecs.PublicID(msg.GetConversion(), "conversion_id"), msg.GetConversion() != nil
	}, decode.DustConversionFromGet))
}

// ListDustConversionsOptions selects a page of conversions.
type ListDustConversionsOptions struct {
	// Account and SubAccountID select the account as for
	// InternalTransfers.Create.
	Account      AccountScope
	SubAccountID *string
	// Limit is the page size; 0 uses the server's default of 20. At most
	// codecs.ListDustConversionsLimitMax.
	Limit int
	// PageToken continues from an earlier page's NextPageToken.
	PageToken string
}

// List reads one page of the account's conversions, newest first.
func (s *DustConversionsService) List(ctx context.Context, opts ListDustConversionsOptions) (models.DustConversionsList, error) {
	limit, err := PaginationLimit(opts.Limit, "limit")
	if err != nil {
		return models.DustConversionsList{}, err
	}
	req := &transferv1.ListDustConversionsRequest{Limit: limit, PageToken: opts.PageToken}
	if err := codecs.CheckPageLimit(req); err != nil {
		return models.DustConversionsList{}, err
	}
	if err := s.scoped.ApplyOptionalSubaccountID(&req.SubaccountId, opts.Account, opts.SubAccountID); err != nil {
		return models.DustConversionsList{}, err
	}
	return UnaryAuthDecoded(ctx, s.transport, s.client().ListDustConversions, req, decode.DustConversionsListFromProto)
}

// All iterates the account's conversions from opts.PageToken (or the
// newest), following each page's NextPageToken. It stops at the first error.
func (s *DustConversionsService) All(ctx context.Context, opts ListDustConversionsOptions) iter.Seq2[models.DustConversion, error] {
	return paginate(opts.PageToken, func(token string) ([]models.DustConversion, string, error) {
		page := opts
		page.PageToken = token
		list, err := s.List(ctx, page)
		return list.Conversions, list.NextPageToken, err
	})
}
