package services

import (
	"context"
	"crypto/ed25519"
	"fmt"
	"time"

	"github.com/Fabric-Labs/polyester-sdk-go/codecs"
	"github.com/Fabric-Labs/polyester-sdk-go/codecs/decode"
	"github.com/Fabric-Labs/polyester-sdk-go/errors"
	chainwithdrawv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/chain/withdraw/v1"
	"github.com/Fabric-Labs/polyester-sdk-go/gen/chain/withdraw/v1/chainwithdrawv1connect"
	"github.com/Fabric-Labs/polyester-sdk-go/internal/localrefusal"
	"github.com/Fabric-Labs/polyester-sdk-go/models"
	"github.com/Fabric-Labs/polyester-sdk-go/transport"
	"google.golang.org/protobuf/proto"
)

// PrepareAPIKeyWithdrawParams contains fields signed into an API-key withdraw.
// Omitted deadline and nonce are generated once during preparation.
type PrepareAPIKeyWithdrawParams struct {
	AssetID            uint32
	Amount             models.AssetAmountInput
	IdempotencyKey     string
	DestinationAddress string
	AmountScale        int
	DeadlineTsSec      *uint64
	Nonce              string
}

// PreparedTradingWithdraw is a complete signed request suitable for durable
// persistence and exact replay after an outcome-unknown submission.
type PreparedTradingWithdraw struct {
	request *chainwithdrawv1.CreateTradingWithdrawRequest
}

// PreparedTradingWithdrawFromBytes restores and validates persisted request bytes.
func PreparedTradingWithdrawFromBytes(data []byte) (*PreparedTradingWithdraw, error) {
	req := &chainwithdrawv1.CreateTradingWithdrawRequest{}
	if err := proto.Unmarshal(data, req); err != nil {
		return nil, &errors.ValidationError{Msg: fmt.Sprintf("invalid prepared withdraw bytes: %v", err)}
	}
	if err := validatePreparedTradingWithdraw(req); err != nil {
		return nil, err
	}
	return &PreparedTradingWithdraw{request: req}, nil
}

// Payload returns a deep copy so callers cannot mutate the prepared request.
func (p *PreparedTradingWithdraw) Payload() *chainwithdrawv1.TradingWithdrawIntentPayload {
	if p == nil || p.request == nil || p.request.Payload == nil {
		return nil
	}
	return proto.Clone(p.request.Payload).(*chainwithdrawv1.TradingWithdrawIntentPayload)
}

// PayloadSignature returns a copy of the payload signature.
func (p *PreparedTradingWithdraw) PayloadSignature() []byte {
	if p == nil || p.request == nil {
		return nil
	}
	return append([]byte(nil), p.request.PayloadSignature...)
}

// DeterministicPayloadBytes returns the exact bytes covered by the signature.
func (p *PreparedTradingWithdraw) DeterministicPayloadBytes() []byte {
	if p == nil || p.request == nil || p.request.Payload == nil {
		return nil
	}
	data, _ := (proto.MarshalOptions{Deterministic: true}).Marshal(p.request.Payload)
	return data
}

// RequestBytes returns canonical bytes to persist before first submission.
func (p *PreparedTradingWithdraw) RequestBytes() []byte {
	if p == nil || p.request == nil {
		return nil
	}
	data, _ := (proto.MarshalOptions{Deterministic: true}).Marshal(p.request)
	return data
}

// validatePreparedTradingWithdraw refuses a prepared request the withdraw
// API would refuse, for the first mistake the API meets: the request's
// schema (the payload, then payload_signature; ERROR_CODE_INVALID_REQUEST
// with the field's violation), then its handler (the destination chain,
// the amount, the nonce), then a signature that is not ed25519's length,
// which the API refuses when it verifies it, then an external destination
// address.
func validatePreparedTradingWithdraw(req *chainwithdrawv1.CreateTradingWithdrawRequest) error {
	const (
		payloadMsg  = "prepared withdraw request is missing payload"
		sigMsg      = "prepared withdraw request has invalid payload_signature length"
		assetMsg    = "prepared withdraw request has invalid asset_id or amount_e18"
		sealMsg     = "prepared withdraw request is missing deadline, nonce, or idempotency_key"
		actionMsg   = "prepared withdraw request has unknown action"
		externalMsg = "prepared external withdraw is missing destination chain or address"
	)
	if req == nil || req.Payload == nil {
		return withdrawSchemaRefusal(payloadMsg, "payload", "required")
	}
	p := req.Payload
	switch {
	case p.Action == chainwithdrawv1.TradingWithdrawAction_ACTION_UNSPECIFIED:
		return withdrawSchemaRefusal(actionMsg, "payload.action", "required")
	case chainwithdrawv1.TradingWithdrawAction_name[int32(p.Action)] == "":
		return withdrawSchemaRefusal(actionMsg, "payload.action", "enum.defined_only")
	case p.AssetId == 0:
		return withdrawSchemaRefusal(assetMsg, "payload.asset_id", "uint32.gt")
	case p.AmountE18 == nil:
		return withdrawSchemaRefusal(assetMsg, "payload.amount_e18", "required")
	case p.DeadlineTsSec == 0:
		return withdrawSchemaRefusal(sealMsg, "payload.deadline_ts_sec", "uint64.gt")
	case p.Nonce == nil:
		return withdrawSchemaRefusal(sealMsg, "payload.nonce", "required")
	case p.IdempotencyKey == "":
		return withdrawSchemaRefusal(sealMsg, "payload.idempotency_key", "string.min_len")
	case len(req.PayloadSignature) == 0:
		return withdrawSchemaRefusal(sigMsg, "payload_signature", "bytes.min_len")
	case p.Action == chainwithdrawv1.TradingWithdrawAction_TO_FUNDING && p.DestinationChainId != 0:
		return withdrawRefusal("destination_chain_id must be omitted for trading to funding withdrawals", chainwithdrawv1.ErrorCode_ERROR_CODE_INVALID_DESTINATION_CHAIN)
	case p.Action == chainwithdrawv1.TradingWithdrawAction_TO_EXTERNAL_CHAIN && p.DestinationChainId == 0:
		return withdrawRefusal(externalMsg, chainwithdrawv1.ErrorCode_ERROR_CODE_INVALID_DESTINATION_CHAIN)
	case p.AmountE18.Hi == 0 && p.AmountE18.Lo == 0:
		return withdrawRefusal(assetMsg, chainwithdrawv1.ErrorCode_ERROR_CODE_INVALID_AMOUNT)
	case p.Nonce.Hi == 0 && p.Nonce.Lo == 0:
		return withdrawRefusal(sealMsg, chainwithdrawv1.ErrorCode_ERROR_CODE_INVALID_REQUEST)
	case len(req.PayloadSignature) != ed25519.SignatureSize:
		return &errors.ValidationError{Msg: sigMsg}
	case p.Action == chainwithdrawv1.TradingWithdrawAction_TO_EXTERNAL_CHAIN && p.DestinationAddress == "":
		return withdrawRefusal(externalMsg, chainwithdrawv1.ErrorCode_ERROR_CODE_INVALID_DESTINATION_ADDRESS)
	}
	return nil
}

// withdrawSchemaRefusal is the refusal msg of a mistake the withdraw API's
// request schema refuses: ERROR_CODE_INVALID_REQUEST naming path and ruleID.
func withdrawSchemaRefusal(msg, path, ruleID string) error {
	return localrefusal.Field(chainwithdrawv1.ErrorCode_ERROR_CODE_INVALID_REQUEST, msg, path, ruleID)
}

// withdrawRefusal is the refusal msg of a mistake the withdraw API refuses
// in its handler with code, which names no field.
func withdrawRefusal(msg string, code chainwithdrawv1.ErrorCode) error {
	return localrefusal.Handler(localrefusal.Coded(&errors.ValidationError{Msg: msg}, code))
}

// signerWalletRefusal is the refusal of a wallet withdraw's signer_wallet
// that breaks the contract's pattern on it (a 0x-prefixed 20-byte hex
// address), which the API's request schema refuses after the payload and
// before payload_signature; nil otherwise.
func signerWalletRefusal(signerWallet string) error {
	rule, err := codecs.ContractStringViolation(&chainwithdrawv1.CreateWalletTradingWithdrawRequest{}, "signer_wallet", signerWallet, "signer_wallet")
	if err == nil {
		return nil
	}
	return withdrawSchemaRefusal(err.Error(), "signer_wallet", rule)
}

// payloadSignatureRefusal is the refusal of an empty payload_signature,
// which the API's request schema refuses after the payload; nil otherwise.
func payloadSignatureRefusal(signature []byte) error {
	if len(signature) > 0 {
		return nil
	}
	return withdrawSchemaRefusal("payload_signature is required for trading withdraw", "payload_signature", "bytes.min_len")
}

// WithdrawService moves Trading balances to Funding and to external chains.
//
// Every destinationChainID is the Polyester chain id of the destination
// network: models.ZipperChainConfig.ChainID from
// Zipper.GetDepositWithdrawConfig, never the network's native chain id
// (NativeChainID, such as 11155111 for Ethereum Sepolia). A native chain id
// is refused with ERROR_CODE_INVALID_DESTINATION_CHAIN, which is not
// retryable, and ValidateDestination answers it with code
// "unsupported_chain".
type WithdrawService struct {
	transport *transport.Factory
	scoped    ScopedSubAccount
}

func NewWithdrawService(factory *transport.Factory, defaultSubAccountID *string) *WithdrawService {
	return &WithdrawService{transport: factory, scoped: ScopedSubAccount{DefaultSubAccountID: defaultSubAccountID}}
}

func (s *WithdrawService) client() chainwithdrawv1connect.WithdrawServiceClient {
	return chainwithdrawv1connect.NewWithdrawServiceClient(s.transport.HTTP, s.transport.Config.APIURL, s.transport.ConnectOptions(true)...)
}

func defaultPreparedWithdrawDeadline() (uint64, error) {
	now := time.Now().Unix()
	if now < 0 {
		return 0, &errors.ValidationError{Msg: "system clock is before UNIX_EPOCH"}
	}
	deadline := uint64(now)
	if deadline > ^uint64(0)-300 {
		return 0, &errors.ValidationError{Msg: "withdraw deadline overflow"}
	}
	return deadline + 300, nil
}

func (s *WithdrawService) prepareAPIKey(action string, destinationChainID uint64, params PrepareAPIKeyWithdrawParams) (*PreparedTradingWithdraw, error) {
	deadline := params.DeadlineTsSec
	if deadline == nil {
		value, err := defaultPreparedWithdrawDeadline()
		if err != nil {
			return nil, err
		}
		deadline = &value
	}
	nonce := params.Nonce
	if nonce == "" {
		value, err := codecs.NewTradingWithdrawNonce()
		if err != nil {
			return nil, err
		}
		nonce = value
	}
	payload, err := codecs.TradingWithdrawPayloadToProto(action, params.AssetID, params.Amount, params.IdempotencyKey, destinationChainID, deadline, nonce, params.DestinationAddress, params.AmountScale)
	if err != nil {
		return nil, err
	}
	payloadBytes, err := (proto.MarshalOptions{Deterministic: true}).Marshal(payload)
	if err != nil {
		return nil, &errors.ValidationError{Msg: "cannot encode withdraw payload: " + err.Error()}
	}
	creds, err := s.transport.RequireCredentials()
	if err != nil {
		return nil, err
	}
	signature, err := creds.SignPayload(payloadBytes)
	if err != nil {
		return nil, err
	}
	prepared := &PreparedTradingWithdraw{request: &chainwithdrawv1.CreateTradingWithdrawRequest{
		Payload: payload, PayloadSignature: signature,
	}}
	if err := validatePreparedTradingWithdraw(prepared.request); err != nil {
		return nil, err
	}
	return prepared, nil
}

// PrepareAPIKeyToFunding builds and signs one complete request. Persist
// RequestBytes before submitting so an ambiguous result can reuse exact bytes.
func (s *WithdrawService) PrepareAPIKeyToFunding(params PrepareAPIKeyWithdrawParams) (*PreparedTradingWithdraw, error) {
	return s.prepareAPIKey("to_funding", 0, params)
}

// PrepareAPIKeyToExternalChain builds and signs one complete external request.
func (s *WithdrawService) PrepareAPIKeyToExternalChain(destinationChainID uint64, params PrepareAPIKeyWithdrawParams) (*PreparedTradingWithdraw, error) {
	return s.prepareAPIKey("to_external_chain", destinationChainID, params)
}

// SubmitPrepared submits the exact request that was prepared or restored.
// While errors.MutationOutcomeUnknown reports the answer's outcome unknown,
// ERROR_CODE_CONFLICT and ERROR_CODE_SUPPLY_UNAVAILABLE among others, submit
// the same prepared request again: its idempotency key returns the withdrawal
// an earlier attempt made. Never prepare a new one for it.
func (s *WithdrawService) SubmitPrepared(ctx context.Context, prepared *PreparedTradingWithdraw) (models.WithdrawIntentResult, error) {
	if prepared == nil || prepared.request == nil {
		return models.WithdrawIntentResult{}, &errors.ValidationError{Msg: "prepared withdraw is required"}
	}
	if err := validatePreparedTradingWithdraw(prepared.request); err != nil {
		return models.WithdrawIntentResult{}, err
	}
	req := proto.Clone(prepared.request).(*chainwithdrawv1.CreateTradingWithdrawRequest)
	return s.createTradingWithdraw(ctx, req)
}

// CreateAPIKeyToFunding prepares, signs, and submits once.
func (s *WithdrawService) CreateAPIKeyToFunding(ctx context.Context, params PrepareAPIKeyWithdrawParams) (models.WithdrawIntentResult, error) {
	prepared, err := s.PrepareAPIKeyToFunding(params)
	if err != nil {
		return models.WithdrawIntentResult{}, err
	}
	return s.SubmitPrepared(ctx, prepared)
}

// CreateAPIKeyToExternalChain prepares, signs, and submits once.
func (s *WithdrawService) CreateAPIKeyToExternalChain(ctx context.Context, destinationChainID uint64, params PrepareAPIKeyWithdrawParams) (models.WithdrawIntentResult, error) {
	prepared, err := s.PrepareAPIKeyToExternalChain(destinationChainID, params)
	if err != nil {
		return models.WithdrawIntentResult{}, err
	}
	return s.SubmitPrepared(ctx, prepared)
}

// CreateToFunding uses the authenticated API key's scope. Per-call account
// selectors are rejected; the SDK default subaccount only routes wallet calls.
func (s *WithdrawService) CreateToFunding(ctx context.Context, assetID uint32, quantity models.AssetAmountInput, payloadSignature []byte, idempotencyKey string, nonce string, deadlineTsSec *uint64, account AccountScope, subAccountID *string, destinationAddress string, amountScale int) (models.WithdrawIntentResult, error) {
	if err := validateAPIKeyWithdrawScope(account, subAccountID); err != nil {
		return models.WithdrawIntentResult{}, err
	}
	payload, err := codecs.TradingWithdrawPayloadToProto("to_funding", assetID, quantity, idempotencyKey, 0, deadlineTsSec, nonce, destinationAddress, amountScale)
	if err := localrefusal.First(
		localrefusal.FirstUnsendable(err),
		localrefusal.FirstSchema(err, payloadSignatureRefusal(payloadSignature)),
		localrefusal.FirstHandler(err),
	); err != nil {
		return models.WithdrawIntentResult{}, err
	}
	req := &chainwithdrawv1.CreateTradingWithdrawRequest{Payload: payload, PayloadSignature: payloadSignature}
	return s.createTradingWithdraw(ctx, req)
}

// CreateToExternalChain uses the API key's scope, with the same selector rules as CreateToFunding.
func (s *WithdrawService) CreateToExternalChain(ctx context.Context, assetID uint32, quantity models.AssetAmountInput, payloadSignature []byte, destinationChainID uint64, destinationAddress string, idempotencyKey string, nonce string, deadlineTsSec *uint64, account AccountScope, subAccountID *string, amountScale int) (models.WithdrawIntentResult, error) {
	if err := validateAPIKeyWithdrawScope(account, subAccountID); err != nil {
		return models.WithdrawIntentResult{}, err
	}
	var addressErr error
	if destinationAddress == "" {
		addressErr = withdrawRefusal("destination_address is required for external-chain withdraw", chainwithdrawv1.ErrorCode_ERROR_CODE_INVALID_DESTINATION_ADDRESS)
	}
	payload, err := codecs.TradingWithdrawPayloadToProto("to_external_chain", assetID, quantity, idempotencyKey, destinationChainID, deadlineTsSec, nonce, destinationAddress, amountScale)
	if err := localrefusal.First(
		localrefusal.FirstUnsendable(err),
		localrefusal.FirstSchema(err, payloadSignatureRefusal(payloadSignature)),
		// The API checks the address against the whitelist, after the
		// payload's own checks.
		localrefusal.FirstHandler(err, addressErr),
	); err != nil {
		return models.WithdrawIntentResult{}, err
	}
	req := &chainwithdrawv1.CreateTradingWithdrawRequest{Payload: payload, PayloadSignature: payloadSignature}
	return s.createTradingWithdraw(ctx, req)
}

func validateAPIKeyWithdrawScope(account AccountScope, subAccountID *string) error {
	if account != nil || subAccountID != nil {
		return &errors.ValidationError{Msg: "API-key withdrawals use the authenticated key's scope; account and subAccountID selectors are unsupported. Omit them and use a key bound to the intended account, or use CreateWalletTradingWithdraw for wallet scope selection"}
	}
	return nil
}

// ValidateDestination checks one external-chain destination without creating a
// withdraw. Use it for form feedback before Trading → external submission; the
// create RPCs remain authoritative. It moves no value: an API key needs
// READ_WITHDRAW_VALIDATION on its policy (EXTERNAL_WITHDRAW alone no longer
// opens it), and a sub-account target's policy must still allow external
// withdrawals.
func (s *WithdrawService) ValidateDestination(ctx context.Context, destinationChainID uint64, destinationAddress string) (models.WithdrawDestinationValidation, error) {
	if destinationChainID == 0 {
		return models.WithdrawDestinationValidation{}, withdrawSchemaRefusal("destination_chain_id must be non-zero", "destination_chain_id", "uint64.gt")
	}
	if destinationAddress == "" {
		return models.WithdrawDestinationValidation{}, withdrawSchemaRefusal("destination_address is required", "destination_address", "string.min_len")
	}
	if err := localrefusal.NUL(chainwithdrawv1.ErrorCode_ERROR_CODE_INVALID_REQUEST, "destination_address", destinationAddress); err != nil {
		return models.WithdrawDestinationValidation{}, err
	}
	req := &chainwithdrawv1.ValidateWithdrawDestinationRequest{
		DestinationChainId: destinationChainID,
		DestinationAddress: destinationAddress,
	}
	return UnaryAuth(ctx, s.transport, s.client().ValidateWithdrawDestination, req, decode.WithdrawDestinationValidationFromProto)
}

// GetWalletBalances reads the zTokens the account's smart account wallet
// holds on Polyester Chain, live from the chain: every nonzero balance,
// ordered by zipped asset ID. A withdrawal that Zipper rejected is refunded
// there, net of its network fee, and its flow ends refunded (see
// Lifecycle.GetFlow). account or subAccountID selects a sub-account, as for
// Balances.List; neither reads the key's own account. An API key needs
// READ_BALANCES on its policy. A zToken whose balance could not be read is
// listed in UnavailableAssets instead of failing the read, so check
// models.WalletBalances.Complete before reading a missing asset as zero.
// When no balance can be read at all, the read fails answered unavailable:
// read again later, since a read writes nothing; an account with no smart account wallet is refused
// with failed_precondition (SOURCE_SMART_ACCOUNT_UNAVAILABLE).
func (s *WithdrawService) GetWalletBalances(ctx context.Context, account AccountScope, subAccountID *string) (models.WalletBalances, error) {
	req := &chainwithdrawv1.GetWalletBalancesRequest{}
	if err := s.scoped.ApplyOptionalSubaccountID(&req.SubaccountId, account, subAccountID); err != nil {
		return models.WalletBalances{}, err
	}
	return UnaryAuthDecoded(ctx, s.transport, s.client().GetWalletBalances, req, decode.WalletBalancesFromProto)
}

// CreateWalletTradingWithdraw submits a trading withdraw signed by the
// account's wallet. account or subAccountID selects the source, as for
// Balances.List. signerWallet is the wallet that signed, a 0x-prefixed
// 20-byte hex address; any other is refused before sending with
// ERROR_CODE_INVALID_REQUEST naming signer_wallet, as the API's request
// schema refuses it. The payload is sent exactly as built from the arguments,
// never rewritten: for the action "to_funding", destinationChainID must be
// 0, and any other value is refused before sending with
// ERROR_CODE_INVALID_DESTINATION_CHAIN, as the withdraw API refuses it.
func (s *WithdrawService) CreateWalletTradingWithdraw(ctx context.Context, action string, assetID uint32, amount models.AssetAmountInput, idempotencyKey string, payloadSignature []byte, signerWallet string, account AccountScope, subAccountID *string, destinationChainID uint64, deadlineTsSec *uint64, nonce string, destinationAddress string, amountScale int) (models.WithdrawIntentResult, error) {
	sub, subErr := s.scoped.resolveHeldSubAccountID(subAccountID, account)
	subID, heldSub := heldSubAccount(sub, chainwithdrawv1.ErrorCode_ERROR_CODE_INVALID_SUBACCOUNT_ID)
	payload, err := codecs.TradingWithdrawPayloadToProto(action, assetID, amount, idempotencyKey, destinationChainID, deadlineTsSec, nonce, destinationAddress, amountScale)
	if err := localrefusal.First(
		localrefusal.FirstUnsendable(subErr, err),
		// The request's fields in the order it declares them.
		localrefusal.FirstSchema(err, signerWalletRefusal(signerWallet), payloadSignatureRefusal(payloadSignature)),
		// The API decodes the sub-account before it reads the payload.
		localrefusal.FirstHandler(heldSub, err),
	); err != nil {
		return models.WithdrawIntentResult{}, err
	}
	req := &chainwithdrawv1.CreateWalletTradingWithdrawRequest{
		Payload:          payload,
		SubaccountId:     subID,
		SignerWallet:     signerWallet,
		PayloadSignature: payloadSignature,
	}
	return UnaryAuthDecoded(ctx, s.transport, s.client().CreateWalletTradingWithdraw, req, decode.WithdrawIntentFromWalletProto)
}

func (s *WithdrawService) createTradingWithdraw(ctx context.Context, req *chainwithdrawv1.CreateTradingWithdrawRequest) (models.WithdrawIntentResult, error) {
	return UnaryAuthDecoded(ctx, s.transport, s.client().CreateTradingWithdraw, req, decode.WithdrawIntentFromProto)
}
