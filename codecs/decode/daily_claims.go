package decode

import (
	"fmt"

	"github.com/Fabric-Labs/polyester-sdk-go/codecs"
	claimsv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/claims/v1"
	"github.com/Fabric-Labs/polyester-sdk-go/models"
)

// DailyClaimStatusFromProto decodes a GetDailyClaimStatus reply.
func DailyClaimStatusFromProto(msg *claimsv1.GetDailyClaimStatusResponse) (models.DailyClaimStatus, error) {
	campaign, err := dailyClaimCampaign("GetDailyClaimStatus", msg.GetCampaign())
	if err != nil {
		return models.DailyClaimStatus{}, err
	}
	return models.DailyClaimStatus{
		State:             models.DailyClaimState(enumLabel(msg.GetState(), "CLAIM_")),
		ResetAt:           timestampTime(msg.GetResetAt()),
		Rewards:           dailyClaimRewards(msg.GetRewards()),
		ClaimID:           msg.GetClaimId(),
		Campaign:          campaign,
		SubaccountID:      codecs.PublicID(msg, "subaccount_id"),
		PayoutDelayReason: claimsErrorCodeName(msg.GetPayoutDelayReason()),
	}, nil
}

// DailyClaimFromProto decodes a ClaimDailyReward reply. A reply without its
// claim ID returns a *errors.ResponseContractError.
func DailyClaimFromProto(msg *claimsv1.ClaimDailyRewardResponse) (models.DailyClaim, error) {
	const op = "ClaimDailyReward"
	if err := requireStringID(op, "claim_id", msg.GetClaimId()); err != nil {
		return models.DailyClaim{}, err
	}
	campaign, err := dailyClaimCampaign(op, msg.GetCampaign())
	if err != nil {
		return models.DailyClaim{}, err
	}
	transfers := make([]models.DailyClaimTransfer, 0, len(msg.GetTransfers()))
	for _, t := range msg.GetTransfers() {
		transferID, err := requirePublicID(op, "transfers.transfer_id", t, "transfer_id")
		if err != nil {
			return models.DailyClaim{}, err
		}
		transfers = append(transfers, models.DailyClaimTransfer{AssetID: t.GetAssetId(), TransferID: transferID})
	}
	return models.DailyClaim{
		ClaimID:      msg.GetClaimId(),
		State:        models.DailyClaimState(enumLabel(msg.GetState(), "CLAIM_")),
		ClaimedAt:    timestampTime(msg.GetClaimedAt()),
		Rewards:      dailyClaimRewards(msg.GetRewards()),
		Transfers:    transfers,
		ResetAt:      timestampTime(msg.GetResetAt()),
		Campaign:     campaign,
		SubaccountID: codecs.PublicID(msg, "subaccount_id"),
	}, nil
}

func dailyClaimRewards(in []*claimsv1.DailyClaimReward) []models.DailyClaimReward {
	out := make([]models.DailyClaimReward, 0, len(in))
	for _, r := range in {
		assetID := r.GetAssetId()
		out = append(out, models.DailyClaimReward{
			AssetID:   assetID,
			AssetCode: r.GetAssetCode(),
			Amount:    ledgerAmount(r.GetAmountE18(), &assetID),
		})
	}
	return out
}

// dailyClaimCampaign decodes a campaign; nil when none applies. A campaign
// without its ID returns a *errors.ResponseContractError.
func dailyClaimCampaign(op string, msg *claimsv1.ClaimCampaign) (*models.DailyClaimCampaign, error) {
	if msg == nil {
		return nil, nil
	}
	if err := requireStringID(op, "campaign.campaign_id", msg.GetCampaignId()); err != nil {
		return nil, err
	}
	return &models.DailyClaimCampaign{
		CampaignID:  msg.GetCampaignId(),
		Name:        msg.GetName(),
		Description: msg.GetDescription(),
		ClaimPolicy: enumLabel(msg.GetClaimPolicy(), ""),
	}, nil
}

// claimsErrorCodeName names a claims.v1 ErrorCode carried as data as
// errors.APIError.Code names it: the full name (ERROR_CODE_CLAIM_PAYOUT_UNAVAILABLE),
// "" when unspecified, and UNKNOWN_ERROR_CODE(n) for a code newer than this SDK.
func claimsErrorCodeName(code claimsv1.ErrorCode) string {
	raw := int32(code)
	if raw == 0 {
		return ""
	}
	if name, ok := claimsv1.ErrorCode_name[raw]; ok {
		return name
	}
	return fmt.Sprintf("UNKNOWN_ERROR_CODE(%d)", raw)
}
