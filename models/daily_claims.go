package models

import "time"

// DailyClaimState is the state of today's daily reward claim (claims.v1
// DailyClaimState), as a lowercase label without the CLAIM_ prefix. It is ""
// when the server names no state, and "unknown(n)" for a state newer than
// this SDK.
type DailyClaimState string

const (
	// DailyClaimStateAvailable: today's reward is available to claim.
	DailyClaimStateAvailable DailyClaimState = "available"
	// DailyClaimStateProcessing: today's claim is being processed. Claiming
	// again returns the same claim.
	DailyClaimStateProcessing DailyClaimState = "processing"
	// DailyClaimStateClaimed: today's reward was claimed and paid.
	DailyClaimStateClaimed DailyClaimState = "claimed"
	// DailyClaimStateUnavailable: no reward is active for the current UTC day.
	DailyClaimStateUnavailable DailyClaimState = "unavailable"
	// DailyClaimStatePayoutDelayed: today's claim is recorded but its payout
	// is delayed. It is retried and paid automatically; the status's
	// PayoutDelayReason gives the cause.
	DailyClaimStatePayoutDelayed DailyClaimState = "payout_delayed"
)

// DailyClaimReward is one asset and amount a daily reward offers or a claim
// granted.
type DailyClaimReward struct {
	AssetID   uint32 `json:"asset_id"`
	AssetCode string `json:"asset_code,omitempty"`
	// Amount is exact, in the asset's 18-decimal unified units
	// (QuantityDomainLedgerE18).
	Amount AssetAmountScaled `json:"amount"`
}

// DailyClaimTransfer is the transfer a claim created for one reward asset.
type DailyClaimTransfer struct {
	AssetID    uint32 `json:"asset_id"`
	TransferID string `json:"transfer_id"`
}

// DailyClaimCampaign is the campaign a reward or claim belongs to. A claim
// keeps the name and description that applied when it was created.
type DailyClaimCampaign struct {
	CampaignID  string `json:"campaign_id"`
	Name        string `json:"name,omitempty"`
	Description string `json:"description,omitempty"`
	// ClaimPolicy is how often each root account may claim: "utc_daily" (once
	// per UTC calendar day), "" when unspecified, or "unknown(n)" for a policy
	// newer than this SDK.
	ClaimPolicy string `json:"claim_policy,omitempty"`
}

// DailyClaimStatus is today's reward and claim status for the main account
// (DailyClaims.GetStatus).
type DailyClaimStatus struct {
	State DailyClaimState `json:"state"`
	// ResetAt is the start of the next UTC calendar day, when the next
	// reward can be claimed.
	ResetAt *time.Time `json:"reset_at,omitempty"`
	// Rewards are the assets and amounts available or already granted for
	// the current UTC day. Future rewards are never listed.
	Rewards []DailyClaimReward `json:"rewards"`
	// ClaimID is empty until today's claim has been created.
	ClaimID string `json:"claim_id,omitempty"`
	// Campaign is nil when no campaign applies.
	Campaign *DailyClaimCampaign `json:"campaign,omitempty"`
	// SubaccountID is the public ID of the sub-account that receives
	// today's claimed reward; empty when no claim has been created yet or
	// the reward is paid to the main account.
	SubaccountID string `json:"subaccount_id,omitempty"`
	// PayoutDelayReason is why the payout of today's claim is delayed, set
	// only while State is DailyClaimStatePayoutDelayed, named as
	// errors.APIError.Code names a claims error code:
	// errors.CodeClaimTemporarilyUnavailable or
	// errors.CodeClaimPayoutUnavailable, or UNKNOWN_ERROR_CODE(n) for a code
	// newer than this SDK. Empty otherwise.
	PayoutDelayReason string `json:"payout_delay_reason,omitempty"`
}

// DailyClaim is today's claim (DailyClaims.Claim). Claiming again on the same
// UTC day returns the same claim, with the same rewards and destination.
type DailyClaim struct {
	ClaimID string          `json:"claim_id"`
	State   DailyClaimState `json:"state"`
	// ClaimedAt is when the claim completed; nil while it is processing.
	ClaimedAt *time.Time `json:"claimed_at,omitempty"`
	// Rewards are the assets and amounts the claim granted. They do not
	// change after the claim is created.
	Rewards []DailyClaimReward `json:"rewards"`
	// Transfers are the transfers created for each reward asset; empty
	// while the claim is processing.
	Transfers []DailyClaimTransfer `json:"transfers"`
	// ResetAt is the start of the next UTC calendar day.
	ResetAt  *time.Time          `json:"reset_at,omitempty"`
	Campaign *DailyClaimCampaign `json:"campaign,omitempty"`
	// SubaccountID is the public ID of the sub-account that receives the
	// reward; empty when it is paid to the main account.
	SubaccountID string `json:"subaccount_id,omitempty"`
}
