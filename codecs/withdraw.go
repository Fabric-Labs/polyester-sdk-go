package codecs

import (
	cryptorand "crypto/rand"
	"encoding/hex"
	stderrors "errors"
	"fmt"
	"math/big"
	"strings"
	"unicode/utf8"

	"github.com/Fabric-Labs/polyester-sdk-go/errors"
	chainwithdrawv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/chain/withdraw/v1"
	typev1 "github.com/Fabric-Labs/polyester-sdk-go/gen/polyester/type/v1"
	"github.com/Fabric-Labs/polyester-sdk-go/internal/localrefusal"
	"github.com/Fabric-Labs/polyester-sdk-go/internal/refusalfault"
	"github.com/Fabric-Labs/polyester-sdk-go/models"
)

// NewTradingWithdrawIdempotencyKey returns a cryptographically random key.
// Generate it once per logical withdrawal, persist it, and reuse it on retry.
func NewTradingWithdrawIdempotencyKey() (string, error) {
	var random [16]byte
	if _, err := cryptorand.Read(random[:]); err != nil {
		return "", fmt.Errorf("secure randomness unavailable: %w", err)
	}
	return "wd-" + hex.EncodeToString(random[:]), nil
}

// NewTradingWithdrawNonce returns a cryptographically random, non-zero uint128
// decimal nonce. Persist it with the idempotency key before signing.
func NewTradingWithdrawNonce() (string, error) {
	for range 2 {
		var random [16]byte
		if _, err := cryptorand.Read(random[:]); err != nil {
			return "", fmt.Errorf("secure randomness unavailable: %w", err)
		}
		nonce := new(big.Int).SetBytes(random[:])
		if nonce.Sign() != 0 {
			return nonce.String(), nil
		}
	}
	return "", fmt.Errorf("secure random source returned a zero withdrawal nonce twice")
}

// BigIntToU128Proto encodes a non-negative big.Int as U128.
func BigIntToU128Proto(n *big.Int) *typev1.U128 {
	if n == nil || n.Sign() <= 0 {
		return &typev1.U128{}
	}
	hi := new(big.Int).Rsh(new(big.Int).Set(n), 64)
	lo := new(big.Int).And(n, new(big.Int).Sub(new(big.Int).Lsh(big.NewInt(1), 64), big.NewInt(1)))
	return &typev1.U128{Hi: hi.Uint64(), Lo: lo.Uint64()}
}

// StrToU128Proto scales a decimal string to U128 at the given scale.
// Scale 0 is a real scale (whole units); an invalid scale yields zero.
func StrToU128Proto(value string, scale int) *typev1.U128 {
	if ValidateProtocolScale(scale) != nil {
		return &typev1.U128{}
	}
	scaled, err := decimalToScaledBig(strings.TrimSpace(value), scale, "amount")
	if err != nil {
		return &typev1.U128{}
	}
	return BigIntToU128Proto(scaled)
}

// TradingWithdrawPayloadToProto builds the signed payload of a trading
// withdraw. A payload the withdraw API would refuse is refused with an
// *errors.ValidationError, for the first mistake the API meets: one that
// can't be put on the wire at once (an unknown action, a nonce that is no
// uint128 in decimal digits, an amount that is no decimal), then one of the
// payload's schema (asset_id, then deadline_ts_sec, then idempotency_key;
// ERROR_CODE_INVALID_REQUEST with the field's violation), then one of the
// API's handler: a to_funding destination_chain_id other than 0 or an
// external-chain destination_chain_id of 0
// (ERROR_CODE_INVALID_DESTINATION_CHAIN), an amount of 0
// (ERROR_CODE_INVALID_AMOUNT), then a nonce of 0 (ERROR_CODE_INVALID_REQUEST).
// The handler refusals are marked, for a service to place them after its own
// schema checks.
func TradingWithdrawPayloadToProto(action string, assetID uint32, amount models.AssetAmountInput, idempotencyKey string, destinationChainID uint64, deadlineTsSec *uint64, nonce string, destinationAddress string, amountScale int) (*chainwithdrawv1.TradingWithdrawIntentPayload, error) {
	payload := &chainwithdrawv1.TradingWithdrawIntentPayload{
		AssetId:            assetID,
		DestinationAddress: destinationAddress,
		IdempotencyKey:     idempotencyKey,
	}
	var actionErr, chainErr error
	switch strings.ToLower(strings.ReplaceAll(action, "-", "_")) {
	case "to_funding":
		payload.Action = chainwithdrawv1.TradingWithdrawAction_TO_FUNDING
		// The caller signs this payload: a chain is refused, never dropped.
		if destinationChainID != 0 {
			chainErr = localrefusal.Handler(localrefusal.Coded(&errors.ValidationError{Msg: "destination_chain_id must be omitted for trading to funding withdrawals"}, chainwithdrawv1.ErrorCode_ERROR_CODE_INVALID_DESTINATION_CHAIN))
		}
	case "to_external_chain":
		payload.Action = chainwithdrawv1.TradingWithdrawAction_TO_EXTERNAL_CHAIN
		payload.DestinationChainId = destinationChainID
		if destinationChainID == 0 {
			chainErr = localrefusal.Handler(localrefusal.Coded(&errors.ValidationError{Msg: "destination_chain_id is required for external-chain withdraw"}, chainwithdrawv1.ErrorCode_ERROR_CODE_INVALID_DESTINATION_CHAIN))
		}
	default:
		actionErr = &errors.ValidationError{Msg: fmt.Sprintf("unknown trading withdraw action: %s", action)}
	}
	// The nonce is ASCII decimal digits only: no sign, no surrounding
	// whitespace, so the signed nonce is the string given.
	nonceValue, ok := new(big.Int), isDecimalDigits(nonce)
	if ok {
		_, ok = nonceValue.SetString(nonce, 10)
	}
	var nonceErr error
	switch {
	case !ok:
		nonceErr = &errors.ValidationError{Msg: "nonce must be a positive integer written in decimal digits only"}
	case nonceValue.BitLen() > 128:
		nonceErr = &errors.ValidationError{Msg: "nonce exceeds uint128 range"}
	case nonceValue.Sign() == 0:
		nonceErr = localrefusal.Handler(localrefusal.Coded(&errors.ValidationError{Msg: "nonce must be a positive integer written in decimal digits only"}, chainwithdrawv1.ErrorCode_ERROR_CODE_INVALID_REQUEST))
	default:
		payload.Nonce = BigIntToU128Proto(nonceValue)
	}
	var inputScale *int
	if amountScale > 0 {
		inputScale = &amountScale
	}
	aid := assetID
	scaled, amountErr := ResolveAssetAmountScaledToScale(amount, inputScale, LedgerScale, "amount", models.QuantityDomainLedgerE18, &aid)
	if stderrors.Is(amountErr, refusalfault.ErrNotPositive) {
		amountErr = localrefusal.Handler(localrefusal.Coded(amountErr, chainwithdrawv1.ErrorCode_ERROR_CODE_INVALID_AMOUNT))
	}
	payload.AmountE18 = BigIntToU128Proto(scaled)
	var assetErr, deadlineErr, keyErr error
	if assetID == 0 {
		assetErr = withdrawSchemaError("asset_id is required", "payload.asset_id", "uint32.gt")
	}
	if deadlineTsSec == nil || *deadlineTsSec == 0 {
		deadlineErr = withdrawSchemaError("deadline_ts_sec must be explicitly non-zero when payload_signature is precomputed", "payload.deadline_ts_sec", "uint64.gt")
	} else {
		payload.DeadlineTsSec = *deadlineTsSec
	}
	// The key is signed exactly as given, never trimmed; the contract only
	// sets a minimum length.
	if int32(utf8.RuneCountInString(idempotencyKey)) < withdrawIdempotencyKeyMinLen {
		keyErr = withdrawSchemaError("idempotency_key is required", "payload.idempotency_key", "string.min_len")
	}
	if err := localrefusal.First(
		localrefusal.FirstUnsendable(actionErr, nonceErr, amountErr),
		localrefusal.FirstSchema(
			assetErr, deadlineErr, keyErr,
			// After the fields' own rules, in field order.
			localrefusal.NUL(chainwithdrawv1.ErrorCode_ERROR_CODE_INVALID_REQUEST, "payload.destination_address", destinationAddress),
			localrefusal.NUL(chainwithdrawv1.ErrorCode_ERROR_CODE_INVALID_REQUEST, "payload.idempotency_key", idempotencyKey),
		),
		localrefusal.FirstHandler(chainErr, amountErr, nonceErr),
	); err != nil {
		return nil, err
	}
	return payload, nil
}

// withdrawSchemaError is the refusal msg of a mistake the withdraw API's
// request schema refuses: ERROR_CODE_INVALID_REQUEST naming path and ruleID.
func withdrawSchemaError(msg, path, ruleID string) error {
	return localrefusal.Field(chainwithdrawv1.ErrorCode_ERROR_CODE_INVALID_REQUEST, msg, path, ruleID)
}

// isDecimalDigits reports whether s is one or more ASCII digits 0-9.
func isDecimalDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}
