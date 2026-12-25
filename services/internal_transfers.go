package services

import (
	"bytes"
	"context"
	stderrors "errors"
	"fmt"
	"strings"

	"github.com/Fabric-Labs/polyester-sdk-go/catalogs"
	"github.com/Fabric-Labs/polyester-sdk-go/codecs"
	"github.com/Fabric-Labs/polyester-sdk-go/codecs/decode"
	"github.com/Fabric-Labs/polyester-sdk-go/errors"
	typev1 "github.com/Fabric-Labs/polyester-sdk-go/gen/polyester/type/v1"
	transferv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/transfer/v1"
	"github.com/Fabric-Labs/polyester-sdk-go/gen/transfer/v1/transferv1connect"
	"github.com/Fabric-Labs/polyester-sdk-go/internal/localrefusal"
	"github.com/Fabric-Labs/polyester-sdk-go/internal/refusalfault"
	"github.com/Fabric-Labs/polyester-sdk-go/models"
	"github.com/Fabric-Labs/polyester-sdk-go/publicid"
	"github.com/Fabric-Labs/polyester-sdk-go/transport"
	"google.golang.org/protobuf/proto"
)

type InternalTransfersService struct {
	transport *transport.Factory
	catalogs  *catalogs.Manager
	scoped    ScopedSubAccount
}

func internalTransferAmountE18(quantity models.AssetAmountInput, quantityScale *int, assetID uint32) (*typev1.U128, error) {
	aid := assetID
	qtyBig, err := codecs.ResolveAssetAmountScaledToScale(quantity, quantityScale, codecs.LedgerScale, "quantity", models.QuantityDomainLedgerE18, &aid)
	if err != nil {
		return nil, err
	}
	return codecs.BigIntToU128Proto(qtyBig), nil
}

func NewInternalTransfersService(factory *transport.Factory, cats *catalogs.Manager, defaultSubAccountID *string) *InternalTransfersService {
	return &InternalTransfersService{transport: factory, catalogs: cats, scoped: ScopedSubAccount{DefaultSubAccountID: defaultSubAccountID}}
}

func (s *InternalTransfersService) client() transferv1connect.InternalTransferServiceClient {
	return transferv1connect.NewInternalTransferServiceClient(s.transport.HTTP, s.transport.Config.APIURL, s.transport.ConnectOptions(true)...)
}

// Create moves funds from a Trading account to another, once per
// idempotencyKey: a retry with the same key and values is answered by the
// transfer that key holds. While errors.MutationOutcomeUnknown reports the
// answer's outcome unknown, send the same request again with the same key,
// never a new one. When errors.IsIdempotencyKeyAbandoned is true nothing moved
// under the key and nothing ever will: send the transfer again under a new key.
// If a resend with the same key answers ERROR_CODE_INSUFFICIENT_FUNDS while an
// earlier attempt may still be running, treat the outcome as unknown: send the
// same key again or read the transfer, do not switch to a new key.
func (s *InternalTransfersService) Create(ctx context.Context, assetID uint32, quantity models.AssetAmountInput, idempotencyKey string, account AccountScope, subAccountID *string, destinationAccountID, destinationSubaccountID, destinationSmartAccountAddress *string, quantityScale *int) (models.InternalTransferResult, error) {
	leg := s.transferLeg("", assetID, quantity, quantityScale, account, subAccountID, destinationAccountID, destinationSubaccountID, destinationSmartAccountAddress)
	req := &transferv1.CreateInternalTransferRequest{
		SubaccountId:   leg.subaccountID,
		AssetId:        assetID,
		AmountE18:      leg.amountE18,
		IdempotencyKey: idempotencyKey,
	}
	keyErr, blankErr := transferKeyRefusals(req, idempotencyKey)
	// The API's schema checks the destination, the asset and the key in
	// that order; its handler then reads the sub-account, the key's blank
	// spelling, the amount and the destination's ID.
	if err := localrefusal.First(
		localrefusal.FirstUnsendable(leg.selectionErr, leg.destinationErr, leg.amountErr),
		localrefusal.FirstSchema(leg.destinationErr, leg.assetErr, keyErr),
		localrefusal.FirstHandler(leg.subaccountErr, blankErr, leg.amountErr, leg.destinationErr),
	); err != nil {
		return models.InternalTransferResult{}, err
	}
	switch dest := leg.destination; {
	case dest.accountID != 0:
		req.Destination = &transferv1.CreateInternalTransferRequest_DestinationAccountId{DestinationAccountId: dest.accountID}
	case dest.subaccountID != 0:
		req.Destination = &transferv1.CreateInternalTransferRequest_DestinationSubaccountId{DestinationSubaccountId: dest.subaccountID}
	default:
		req.Destination = &transferv1.CreateInternalTransferRequest_DestinationSmartAccountAddress{DestinationSmartAccountAddress: dest.address}
	}
	return UnaryAuthDecoded(ctx, s.transport, s.client().CreateInternalTransfer, req, decode.InternalTransferFromProto)
}

// CreateBatch moves Trading to Trading transfers together under one
// idempotency key and one MFA check: every leg is credited, or none moves.
// Each leg is checked and converted as InternalTransfers.Create would,
// exactly, before anything is sent. The API takes up to 500 legs, debiting at
// most 50 distinct source account and asset pairs from at most 10 source
// accounts, each source, destination and asset combination at most once; it
// refuses a batch over those limits with ERROR_CODE_INVALID_REQUEST, or
// ERROR_CODE_BATCH_TOO_MANY_SOURCES for more than 10 sources.
//
// The result's Status is "accepted" once every leg is credited, "refused"
// when nothing moved (the legs that caused it carry their ErrorCode; nothing
// will move under this key, so submit again under a new one), or
// "processing" when the outcome is not known within the request: the batch
// completes on its own, and GetBatch with the result's RequestID (or this
// call again with the same key and the same legs in the same order) reads
// it. Different legs under the key are refused with
// ERROR_CODE_IDEMPOTENCY_CONFLICT. A batch counts once against the
// internal-transfer rate limit, with a weight of max(ceil(legs/50), source
// accounts). Only a genuine HTTP 429 RATE_LIMIT_EXCEEDED refusal (an
// *errors.RateLimitError answered 429) is a definite throttle: without a
// Retry-After it means the batch outweighs the account's burst, so split it
// into smaller batches under new keys instead of retrying it. The same code
// on a 5xx answer is an unknown outcome: keep the original key and legs. A reply
// that breaks the contract returns a *errors.ResponseContractError; the batch
// may have run, so read it back or retry it with the same key and legs.
//
// "refused" is final for its key even once the cause is gone: the same legs
// under it answer the same refusal. Any HTTP 5xx answer, whatever it names
// (ERROR_CODE_SERVICE_UNAVAILABLE, ERROR_CODE_ACCOUNT_SHARD_UNAVAILABLE,
// ERROR_CODE_REQUEST_DEADLINE_EXCEEDED and RATE_LIMIT_EXCEEDED included), is an unknown outcome: no answer proves that
// nothing was recorded under the key. Check it with
// errors.MutationOutcomeUnknown(err), which reports it, and
// errors.IsRetryable(err), which does not; that is the stable interface, not
// the error's type. An error that is already an unknown outcome keeps its
// type and fields (a plain unavailable *errors.ServerError, a
// *errors.ResponseContractError for a malformed answer, a
// *errors.TransportError for a deadline); any other 5xx is an
// *errors.ServerError with OutcomeUnknown set. Each keeps the answer's
// status, Retry-After and code as mapped.
// The safe next step is the same key and the same legs. Read the batch with
// GetBatch when you already know its request ID (from an earlier answer);
// otherwise send it again with the original key and legs, after its
// Retry-After when present. Under one key the batch runs at most once. To
// give the batch up instead, AbandonBatch with the key answers the batch if
// one was submitted, or makes sure none ever will be. A key that was abandoned
// is refused with an *errors.APIError for which
// errors.IsIdempotencyKeyAbandoned is true (ERROR_CODE_IDEMPOTENCY_KEY_ABANDONED):
// nothing moved under it, and it is not retryable; submit the batch under a
// new key.
func (s *InternalTransfersService) CreateBatch(ctx context.Context, legs []models.InternalTransferBatchLeg, idempotencyKey string) (models.InternalTransferBatchResult, error) {
	req := &transferv1.BatchCreateInternalTransfersRequest{IdempotencyKey: idempotencyKey}
	wire, refused := s.batchLegs(legs)
	keyErr, blankErr := transferKeyRefusals(req, idempotencyKey)
	// The API's schema checks the legs (field 1) before the key (field 2);
	// its handler reads the key's blank spelling, then every leg's
	// sub-account, then each leg's other checks.
	if err := localrefusal.First(refused.unsendable, refused.schema, keyErr, blankErr, refused.subaccount, refused.handler); err != nil {
		return models.InternalTransferBatchResult{}, err
	}
	req.Legs = wire
	result, err := UnaryAuthDecoded(ctx, s.transport, s.client().BatchCreateInternalTransfers, req, func(msg *transferv1.BatchCreateInternalTransfersResponse) (models.InternalTransferBatchResult, error) {
		return decode.InternalTransferBatchFromProto(msg, len(legs))
	})
	return result, batchAnswerCertainty(err)
}

// batchAnswerCertainty decides a failed batch's outcome certainty from its
// HTTP status, whatever error class the answer maps to and whatever code it
// names: a 5xx never proves that nothing was recorded, so it is an unknown
// outcome, a rate refusal or a retryable code included. Read the batch back
// (GetBatch) or send it again with the same key and legs. Its status,
// Retry-After, code and message are kept as mapped. Any other status, a
// genuine 429 rate refusal included, is left as it maps.
func batchAnswerCertainty(err error) error {
	status := errors.AnswerStatus(err)
	if err == nil || status < 500 || status > 599 {
		return err
	}
	// Already an unknown outcome that is not retried, such as a reply that
	// breaks the contract: kept as it is.
	if errors.MutationOutcomeUnknown(err) && !errors.IsRetryable(err) {
		return err
	}
	return &errors.ServerError{
		Msg: err.Error(), Code: answerCode(err), Status: status, RetryAfter: errors.RetryAfter(err), OutcomeUnknown: true,
	}
}

// answerCode is the service code a mapped error carries, for diagnosis.
func answerCode(err error) string {
	var (
		rate       *errors.RateLimitError
		api        *errors.APIError
		server     *errors.ServerError
		auth       *errors.AuthError
		validation *errors.ValidationError
		notImpl    *errors.NotImplementedError
	)
	switch {
	case stderrors.As(err, &rate):
		return rate.Code
	case stderrors.As(err, &api):
		return api.Code
	case stderrors.As(err, &server):
		return server.Code
	case stderrors.As(err, &auth):
		return auth.Code
	case stderrors.As(err, &validation):
		return validation.Code
	case stderrors.As(err, &notImpl):
		return notImpl.Code
	}
	// An auth refusal whose error type stands for its code.
	return errors.AuthErrorCode(err)
}

// GetBatch reads a batch's current outcome and the state of every leg by the
// RequestID CreateBatch returned, as CreateBatch answered it: for example to
// follow a "processing" batch without resubmitting it. It needs that request
// ID: a CreateBatch call that failed without an answer returns none, so
// resolve that one by sending the original key and legs again. It neither submits nor
// retries the batch and needs no fresh MFA. An API key whose policy does not
// grant READ_INTERNAL_TRANSFERS is refused for every request ID, whether the
// batch exists or not, with an *errors.AuthError whose Code is
// ERROR_CODE_PERMISSION_DENIED (Connect permission_denied) and whose message
// names the action to grant: grant it on the key's policy rather than
// treating the batch as unknown. A caller allowed to read transfers must be
// allowed to read those of every source account of the batch; any other
// batch answers ERROR_CODE_NOT_FOUND, as an unknown one does, and so does a
// batch with a source sub-account whose owner the server cannot verify for
// now (read it by key, or again later). A batch that had a request ID keeps
// it when it is refused later: GetBatch reads its refusal and each leg's
// ErrorCode. A batch refused before it had one reads only by key, with
// GetBatchByKey. A requestID that is
// not a decimal batch ID (1 to 39 digits, no leading zero) is refused with an
// *errors.ValidationError before sending.
//
// GetBatch reads by request ID only, so its reply must echo that ID: one that
// names another batch, or none, is an *errors.ResponseContractError. An
// abandoned key has no request ID and never answers this read; AbandonBatch
// with the key reads it ("abandoned", with no request ID and no legs).
func (s *InternalTransfersService) GetBatch(ctx context.Context, requestID string) (models.InternalTransferBatchResult, error) {
	req := &transferv1.GetInternalTransferBatchRequest{RequestId: requestID}
	if rule, err := codecs.ContractStringViolation(req, "request_id", requestID, "request_id"); err != nil {
		return models.InternalTransferBatchResult{}, batchReadKeyRefusal(err, req, requestID, "request_id", rule)
	}
	return UnaryAuthDecoded(ctx, s.transport, s.client().GetInternalTransferBatch, req, func(msg *transferv1.GetInternalTransferBatchResponse) (models.InternalTransferBatchResult, error) {
		return decode.InternalTransferBatchFromGet(msg, requestID)
	})
}

// GetBatchByKey reads the batch stored under the idempotency key CreateBatch
// sent, without changing anything: for a CreateBatch whose answer was lost,
// it reads the batch's outcome ("accepted", "processing" or "refused", as
// CreateBatch answered it) and the stored request's fingerprint in
// RequestHash. Unlike AbandonBatch, it never abandons the key: a key no batch
// was submitted under answers an *errors.APIError with Code
// ERROR_CODE_NOT_FOUND (Connect not_found), and the key stays free. A key
// that was abandoned reads Status "abandoned", with no request ID, legs or
// fingerprint.
//
// With legs, it sends their fingerprint (codecs.InternalTransferBatchRequestHash
// of the legs, converted exactly as CreateBatch converts them) as
// expected_request_hash: a batch from another request under the key is then
// refused with an *errors.APIError for which errors.IsBatchRequestHashMismatch
// is true (ERROR_CODE_BATCH_REQUEST_HASH_MISMATCH). Pass the legs in the
// order CreateBatch was given them, with the same catalogs and default
// sub-account. With nil legs it reads the batch unchecked; a non-nil slice is
// refused before sending as CreateBatch refuses it. A checked read whose reply
// names another fingerprint than the one sent is an
// *errors.ResponseContractError: it never answers another request's batch.
//
// It reads a refused batch with each leg's ErrorCode, also one refused before
// it had a request ID, the only read that can: RequestID is then empty. A
// batch refused after it had one keeps it.
//
// The key is scoped to the caller as CreateBatch scopes it: the API key. It
// needs the read permission on every source account of the batch, not the
// move permission, and no MFA; a key whose policy may not read one of them is
// refused with ERROR_CODE_PERMISSION_DENIED. A batch with a source
// sub-account whose owner the server cannot verify for now answers an
// *errors.ServerError with Code ERROR_CODE_SERVICE_UNAVAILABLE: the read
// changes nothing, so read again with the key or the request ID. An idempotencyKey outside the
// contract's limits (an empty one included) is refused with an
// *errors.ValidationError before sending.
func (s *InternalTransfersService) GetBatchByKey(ctx context.Context, idempotencyKey string, legs []models.InternalTransferBatchLeg) (models.InternalTransferBatchResult, error) {
	req := &transferv1.GetInternalTransferBatchRequest{IdempotencyKey: idempotencyKey}
	if idempotencyKey == "" {
		return models.InternalTransferBatchResult{}, batchReadKeyRefusal(&errors.ValidationError{Msg: "idempotency_key is required"}, req, "", "idempotency_key", "")
	}
	if rule, err := codecs.ContractStringViolation(req, "idempotency_key", idempotencyKey, "idempotency_key"); err != nil {
		return models.InternalTransferBatchResult{}, batchReadKeyRefusal(err, req, idempotencyKey, "idempotency_key", rule)
	}
	if err := localrefusal.NUL(transferv1.ErrorCode_ERROR_CODE_INVALID_REQUEST, "idempotency_key", idempotencyKey); err != nil {
		return models.InternalTransferBatchResult{}, err
	}
	if strings.TrimSpace(idempotencyKey) == "" {
		return models.InternalTransferBatchResult{}, transferRefusal(&errors.ValidationError{Msg: "idempotency_key is required"}, transferv1.ErrorCode_ERROR_CODE_INVALID_REQUEST)
	}
	if legs != nil {
		// The legs only make the fingerprint the API compares: it never
		// reads them, so their refusals carry no code.
		wire, refused := s.batchLegs(legs)
		if err := refused.first(); err != nil {
			return models.InternalTransferBatchResult{}, localrefusal.Uncoded(err)
		}
		hash := codecs.InternalTransferBatchRequestHash(wire)
		req.ExpectedRequestHash = hash[:]
	}
	return UnaryAuthDecoded(ctx, s.transport, s.client().GetInternalTransferBatch, req, func(msg *transferv1.GetInternalTransferBatchResponse) (models.InternalTransferBatchResult, error) {
		out, err := decode.InternalTransferBatchFromGetByKey(msg)
		if err != nil {
			return out, err
		}
		// A checked read answers only the batch of the request it named: a
		// stored batch with another fingerprint is the server's
		// BATCH_REQUEST_HASH_MISMATCH, never an answer.
		if req.ExpectedRequestHash != nil && out.Status != "abandoned" && !bytes.Equal(out.RequestHash, req.ExpectedRequestHash) {
			return models.InternalTransferBatchResult{}, &errors.ResponseContractError{Operation: "GetInternalTransferBatch", Msg: fmt.Sprintf("checked read answered request_hash %x, not the expected %x", out.RequestHash, req.ExpectedRequestHash)}
		}
		return out, nil
	})
}

// AbandonBatch makes the absence of a batch under an idempotency key final,
// for example after a CreateBatch call whose answer was lost and that may never
// have reached the server. If a batch was submitted under the key, it answers
// that batch's outcome ("accepted", "processing" or "refused", as GetBatch
// reads it) and changes nothing. If there is none, or the batch still waits
// for an MFA proof it needs, it records the key as abandoned
// and answers Status "abandoned", with no RequestID and no legs: no funds
// moved under the key and none ever will. Every later CreateBatch under the
// key, a retry included, is then refused with an *errors.APIError for which
// errors.IsIdempotencyKeyAbandoned is true, and every later AbandonBatch
// under it answers "abandoned" again. A CreateBatch and an AbandonBatch that
// race on one key end in exactly one of the two outcomes.
//
// The key is scoped to the caller as CreateBatch scopes it: the API key. The
// key's policy must grant INTERNAL_TRANSFER, and to answer an existing batch
// also the read permission on every source account of the batch, refused as
// GetBatch refuses it. It needs no MFA, as it never moves funds, and counts
// as one CreateBatch against the rate limit. Calling it again with the same
// key is always safe: an error whose outcome is unknown
// (errors.MutationOutcomeUnknown, such as an unavailable answer or a timeout)
// is resolved by calling it again with the same key. An idempotencyKey outside the contract's limits (an empty one
// included), or of spaces only, is refused with an *errors.ValidationError
// (ERROR_CODE_INVALID_REQUEST) before sending.
func (s *InternalTransfersService) AbandonBatch(ctx context.Context, idempotencyKey string) (models.InternalTransferBatchResult, error) {
	req := &transferv1.AbandonInternalTransferBatchRequest{IdempotencyKey: idempotencyKey}
	if err := localrefusal.First(transferKeyRefusals(req, idempotencyKey)); err != nil {
		return models.InternalTransferBatchResult{}, err
	}
	return UnaryAuthDecoded(ctx, s.transport, s.client().AbandonInternalTransferBatch, req, decode.InternalTransferBatchFromAbandon)
}

// AbandonBatchMatching is AbandonBatch that acts only on the batch the given
// legs created: pass the idempotency key and the legs, in the order
// CreateBatch was given them. It sends the request's fingerprint
// (codecs.InternalTransferBatchRequestHash of the legs, converted exactly as
// CreateBatch converts them) as expected_request_hash. If a batch from
// another request is stored under the key, the call is refused with an
// *errors.APIError for which errors.IsBatchRequestHashMismatch is true
// (ERROR_CODE_BATCH_REQUEST_HASH_MISMATCH): the key and the funds are
// unchanged, and it is not retryable. Otherwise it answers as AbandonBatch
// does; a key that is free or already abandoned answers "abandoned", which
// carries no fingerprint. The legs are refused before sending as CreateBatch
// refuses them, so convert them with the same catalogs and default
// sub-account the create used.
func (s *InternalTransfersService) AbandonBatchMatching(ctx context.Context, idempotencyKey string, legs []models.InternalTransferBatchLeg) (models.InternalTransferBatchResult, error) {
	req := &transferv1.AbandonInternalTransferBatchRequest{IdempotencyKey: idempotencyKey}
	if err := localrefusal.First(transferKeyRefusals(req, idempotencyKey)); err != nil {
		return models.InternalTransferBatchResult{}, err
	}
	wire, refused := s.batchLegs(legs)
	if err := refused.first(); err != nil {
		return models.InternalTransferBatchResult{}, localrefusal.Uncoded(err)
	}
	hash := codecs.InternalTransferBatchRequestHash(wire)
	req.ExpectedRequestHash = hash[:]
	return UnaryAuthDecoded(ctx, s.transport, s.client().AbandonInternalTransferBatch, req, decode.InternalTransferBatchFromAbandon)
}

// batchLegRefusals are the refusals of a batch's legs, one per place the
// API refuses them, each the first in the order the API meets them.
type batchLegRefusals struct {
	// unsendable is a mistake that can't be put on the wire.
	unsendable error
	// schema is a mistake of the request's schema: no legs, else a leg's
	// destination or asset, leg by leg.
	schema error
	// subaccount is a leg's sub-account, which the handler reads for every
	// leg before any leg's other checks.
	subaccount error
	// handler is a leg's amount or destination ID, leg by leg.
	handler error
}

// first is the refusal of the batch's legs, nil when they are all valid.
func (r batchLegRefusals) first() error {
	return localrefusal.First(r.unsendable, r.schema, r.subaccount, r.handler)
}

// batchLegs converts a batch's legs as the create sends them.
func (s *InternalTransfersService) batchLegs(legs []models.InternalTransferBatchLeg) ([]*transferv1.InternalTransferBatchLeg, batchLegRefusals) {
	var refused batchLegRefusals
	if len(legs) < codecs.BatchInternalTransferLegsMin || len(legs) > codecs.BatchInternalTransferLegsMax {
		refused.schema = transferSchemaRefusal(fmt.Sprintf("a batch takes at least %d leg, not %d", codecs.BatchInternalTransferLegsMin, len(legs)), "legs", "repeated.min_items")
		return nil, refused
	}
	out := make([]*transferv1.InternalTransferBatchLeg, 0, len(legs))
	var unsendable, schema, subaccounts, handler []error
	for i, leg := range legs {
		parts := s.transferLeg(fmt.Sprintf("legs[%d]", i), leg.AssetID, leg.Quantity, leg.QuantityScale, leg.Account, leg.SubAccountID, leg.DestinationAccountID, leg.DestinationSubaccountID, leg.DestinationSmartAccountAddress)
		unsendable = append(unsendable, parts.selectionErr, parts.destinationErr, parts.amountErr)
		schema = append(schema, parts.destinationErr, parts.assetErr)
		subaccounts = append(subaccounts, parts.subaccountErr)
		handler = append(handler, parts.amountErr, parts.destinationErr)
		wire := &transferv1.InternalTransferBatchLeg{SubaccountId: parts.subaccountID, AssetId: leg.AssetID, AmountE18: parts.amountE18}
		switch dest := parts.destination; {
		case dest.accountID != 0:
			wire.Destination = &transferv1.InternalTransferBatchLeg_DestinationAccountId{DestinationAccountId: dest.accountID}
		case dest.subaccountID != 0:
			wire.Destination = &transferv1.InternalTransferBatchLeg_DestinationSubaccountId{DestinationSubaccountId: dest.subaccountID}
		default:
			wire.Destination = &transferv1.InternalTransferBatchLeg_DestinationSmartAccountAddress{DestinationSmartAccountAddress: dest.address}
		}
		out = append(out, wire)
	}
	refused.unsendable = localrefusal.FirstUnsendable(unsendable...)
	refused.schema = localrefusal.FirstSchema(schema...)
	refused.subaccount = localrefusal.FirstHandler(subaccounts...)
	refused.handler = localrefusal.FirstHandler(handler...)
	return out, refused
}

// transferLegParts is a transfer, or a batch's leg, read for the wire, with
// the refusal of each of its mistakes (nil for none), each made as the API
// makes it.
type transferLegParts struct {
	subaccountID uint64
	destination  transferDestination
	amountE18    *typev1.U128

	// selectionErr refuses a source selection that names no sub-account ID.
	selectionErr error
	// subaccountErr refuses the source sub-account ID, in the handler.
	subaccountErr error
	// destinationErr refuses the destination: none (the schema), several
	// (unsendable), an ID of 0 (the schema) or one that is no public ID (the
	// handler).
	destinationErr error
	// assetErr refuses an asset_id of 0, in the schema.
	assetErr error
	// amountErr refuses the amount: 0 in the handler, unsendable otherwise.
	amountErr error
}

// transferLeg reads a transfer, or the batch leg at item ("legs[0]"; "" for
// a transfer), whose refusals name item in their message and path.
func (s *InternalTransfersService) transferLeg(item string, assetID uint32, quantity models.AssetAmountInput, quantityScale *int, account AccountScope, subAccountID, destinationAccountID, destinationSubaccountID, destinationSmartAccountAddress *string) transferLegParts {
	var parts transferLegParts
	sub, err := s.scoped.resolveHeldSubAccountID(subAccountID, account)
	parts.selectionErr = atItem(item, err)
	if err == nil {
		var subErr error
		parts.subaccountID, subErr = heldSubAccount(sub, transferv1.ErrorCode_ERROR_CODE_INVALID_SUBACCOUNT_ID)
		parts.subaccountErr = atItem(item, subErr)
	}
	parts.destination, parts.destinationErr = internalTransferDestination(item, destinationAccountID, destinationSubaccountID, destinationSmartAccountAddress)
	if assetID == 0 {
		parts.assetErr = transferSchemaRefusal(itemMsg(item, "asset_id is required"), itemPath(item, "asset_id"), "uint32.gt")
	}
	parts.amountE18, err = internalTransferAmountE18(quantity, quantityScale, assetID)
	if stderrors.Is(err, refusalfault.ErrNotPositive) {
		err = transferRefusal(err, transferv1.ErrorCode_ERROR_CODE_INVALID_AMOUNT)
	}
	parts.amountErr = atItem(item, err)
	return parts
}

type transferDestination struct {
	accountID    uint64
	subaccountID uint64
	address      string
}

// internalTransferDestination parses the one destination of a transfer, or
// of the batch leg at item, refused as the API refuses it: none is its
// schema's oneof rule, an ID of 0 its schema's fixed64.gt, an empty address
// alone its schema's string.min_len, and an ID that is no public ID or a
// blank address alone ERROR_CODE_INVALID_DESTINATION from its handler.
// Several can't be put on the wire.
func internalTransferDestination(item string, destinationAccountID, destinationSubaccountID, destinationSmartAccountAddress *string) (transferDestination, error) {
	// A supplied destination ID counts as given whatever it holds, and is
	// then read strictly: a blank one is refused, not dropped in favour of
	// another destination.
	// A blank address is dropped beside a destination ID; alone it is sent
	// as given.
	hasAccount := destinationAccountID != nil
	hasSubaccount := destinationSubaccountID != nil
	hasAddress := destinationSmartAccountAddress != nil && strings.TrimSpace(*destinationSmartAccountAddress) != ""
	destinations := 0
	for _, has := range []bool{hasAccount, hasSubaccount, hasAddress} {
		if has {
			destinations++
		}
	}
	const oneDestination = "create requires exactly one destination"
	switch {
	case destinations == 0 && destinationSmartAccountAddress != nil && *destinationSmartAccountAddress == "":
		// The oneof is set to an empty address, which its field's schema refuses.
		return transferDestination{}, transferSchemaRefusal(itemMsg(item, "destination_smart_account_address is required"), itemPath(item, "destination_smart_account_address"), "string.min_len")
	case destinations == 0 && destinationSmartAccountAddress != nil:
		// A blank address passes the schema; the handler trims it to none.
		return transferDestination{address: *destinationSmartAccountAddress}, atItem(item, transferRefusal(&errors.ValidationError{Msg: "destination_smart_account_address is not a valid smart account address"}, transferv1.ErrorCode_ERROR_CODE_INVALID_DESTINATION))
	case destinations == 0:
		return transferDestination{}, transferSchemaRefusal(itemMsg(item, oneDestination), itemPath(item, "destination"), "required")
	case destinations > 1:
		return transferDestination{}, &errors.ValidationError{Msg: itemMsg(item, oneDestination)}
	case hasAccount:
		id, err := codecs.ParseAccountID(*destinationAccountID, "destination_account_id")
		return transferDestination{accountID: id}, destinationIDRefusal(item, "destination_account_id", err)
	case hasSubaccount:
		id, err := codecs.ParseAccountID(*destinationSubaccountID, "destination_subaccount_id")
		return transferDestination{subaccountID: id}, destinationIDRefusal(item, "destination_subaccount_id", err)
	default:
		return transferDestination{address: *destinationSmartAccountAddress}, nil
	}
}

// destinationIDRefusal is the refusal of err, the parse error of the
// destination ID field of the transfer or leg at item, as the API makes it.
func destinationIDRefusal(item, field string, err error) error {
	switch {
	case err == nil:
		return nil
	case stderrors.Is(err, refusalfault.ErrZeroID):
		return transferSchemaRefusal(itemMsg(item, field+` must be a non-zero "`+publicid.Prefix(publicid.Account)+`_" public ID`), itemPath(item, field), "fixed64.gt")
	case stderrors.Is(err, refusalfault.ErrMalformedID):
		return atItem(item, transferRefusal(err, transferv1.ErrorCode_ERROR_CODE_INVALID_DESTINATION))
	default:
		return atItem(item, err)
	}
}

// transferKeyRefusals are the refusals of the idempotency_key of msg, a
// write request: keyErr when it breaks the contract's length rules (its
// schema) or holds NUL (refused after them, see localrefusal.NUL), blankErr
// when it is only spaces, which the handler refuses.
func transferKeyRefusals(msg proto.Message, key string) (keyErr, blankErr error) {
	if rule, err := codecs.ContractStringViolation(msg, "idempotency_key", key, "idempotency_key"); err != nil {
		return localrefusal.Contract(transferv1.ErrorCode_ERROR_CODE_INVALID_REQUEST, err.Error(), msg, "idempotency_key", rule), nil
	}
	if err := localrefusal.NUL(transferv1.ErrorCode_ERROR_CODE_INVALID_REQUEST, "idempotency_key", key); err != nil {
		return err, nil
	}
	if strings.TrimSpace(key) == "" {
		return nil, transferRefusal(&errors.ValidationError{Msg: "idempotency_key is required"}, transferv1.ErrorCode_ERROR_CODE_INVALID_REQUEST)
	}
	return nil, nil
}

// batchReadKeyRefusal is the refusal err of value, the request_id or
// idempotency_key (field) a batch read req names, which breaks the contract's
// rule ruleID: an empty one breaks the request's rule that it names exactly
// one of the two, which names no field. The violation is req's own: a
// request_id's rules differ between the internal transfer reads.
func batchReadKeyRefusal(err error, req proto.Message, value, field, ruleID string) error {
	if value == "" {
		field, ruleID = "", "message.oneof"
	}
	return localrefusal.Contract(transferv1.ErrorCode_ERROR_CODE_INVALID_REQUEST, err.Error(), req, field, ruleID)
}

// transferSchemaRefusal is the refusal msg of a mistake the internal
// transfer API's request schema refuses: ERROR_CODE_INVALID_REQUEST naming
// path and ruleID.
func transferSchemaRefusal(msg, path, ruleID string) error {
	return localrefusal.Field(transferv1.ErrorCode_ERROR_CODE_INVALID_REQUEST, msg, path, ruleID)
}

// transferRefusal is err, a refusal of a mistake the internal transfer API
// refuses in its handler, with code, which names no field.
func transferRefusal(err error, code transferv1.ErrorCode) error {
	return localrefusal.Handler(localrefusal.Coded(err, code))
}

// itemPath names field of the batch leg at item ("legs[0]"), or of a
// transfer when item is empty.
func itemPath(item, field string) string {
	if item == "" {
		return field
	}
	return item + "." + field
}

// itemMsg is msg about the batch leg at item, or about a transfer when item
// is empty.
func itemMsg(item, msg string) string {
	if item == "" {
		return msg
	}
	return item + ": " + msg
}

// atItem is err, a refusal of the batch leg at item that names no field,
// with item in its message. Any other error is returned as it is.
func atItem(item string, err error) error {
	validation, ok := err.(*errors.ValidationError)
	if !ok || item == "" || len(validation.Violations) > 0 {
		return err
	}
	copied := *validation
	copied.Msg = itemMsg(item, validation.Msg)
	return &copied
}
