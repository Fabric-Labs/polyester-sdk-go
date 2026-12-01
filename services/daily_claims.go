package services

import (
	"context"

	"github.com/Fabric-Labs/polyester-sdk-go/codecs"
	"github.com/Fabric-Labs/polyester-sdk-go/codecs/decode"
	claimsv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/claims/v1"
	"github.com/Fabric-Labs/polyester-sdk-go/gen/claims/v1/claimsv1connect"
	"github.com/Fabric-Labs/polyester-sdk-go/models"
	"github.com/Fabric-Labs/polyester-sdk-go/transport"
)

// DailyClaimsService reads and claims the main account's daily campaign
// reward (claims.v1.ClaimsService). An API key must be scoped to the main
// account: a sub-account key is refused. GetStatus needs READ_DAILY_CLAIMS on
// the key's policy and Claim needs CLAIM_DAILY_REWARD; without it the call is
// refused with permission_denied and AUTH_API_KEY_ACCESS_DENIED, naming the
// permission.
//
// Neither call is retried for you. A claim is made once per UTC day: calling
// Claim again on the same UTC day returns the same claim and its destination
// and pays nothing more. The contract does not declare ClaimDailyReward
// idempotent, and after the UTC reset a new call claims the next day's
// reward, so the SDK leaves retrying to you.
type DailyClaimsService struct {
	transport *transport.Factory
}

func NewDailyClaimsService(factory *transport.Factory) *DailyClaimsService {
	return &DailyClaimsService{transport: factory}
}

func (s *DailyClaimsService) client() claimsv1connect.ClaimsServiceClient {
	return claimsv1connect.NewClaimsServiceClient(s.transport.HTTP, s.transport.Config.APIURL, s.transport.ConnectOptions(true)...)
}

// GetStatus reads today's reward and claim status for the main account
// (GetDailyClaimStatus): the claim state, the rewards available or granted
// for the current UTC day, today's claim and its destination once created,
// and ResetAt, the start of the next UTC day. Future rewards are never
// listed. An API key needs READ_DAILY_CLAIMS.
func (s *DailyClaimsService) GetStatus(ctx context.Context) (models.DailyClaimStatus, error) {
	return UnaryAuthDecoded(ctx, s.transport, s.client().GetDailyClaimStatus, &claimsv1.GetDailyClaimStatusRequest{}, decode.DailyClaimStatusFromProto)
}

// ClaimDailyRewardParams selects where today's reward is paid.
type ClaimDailyRewardParams struct {
	// SubAccountID, when set, is the base58 public ID of a sub-account the
	// main account owns that receives the reward; nil pays the main
	// account. The client's DefaultSubAccountID is not applied. A
	// sub-account shared with the main account but owned by another cannot
	// be chosen. The destination is fixed when today's claim is created: a
	// later claim on the same UTC day returns the existing claim and its
	// destination, whatever it names.
	SubAccountID *string
}

// Claim claims today's reward for the main account (ClaimDailyReward). Every
// reward asset is transferred together. An API key needs CLAIM_DAILY_REWARD.
//
// Claiming again on the same UTC day returns the same claim (same ClaimID,
// rewards, transfers and destination) and pays nothing more. The call is
// never retried automatically. When its outcome is unknown, such as
// errors.CodeClaimOutcomeUnknown (errors.MutationOutcomeUnknown reports it;
// APIError.ClaimID names the claim) or a transport error, read GetStatus or
// call Claim again the same UTC day. A day without a reward is refused with
// errors.CodeClaimUnavailable.
func (s *DailyClaimsService) Claim(ctx context.Context, params ClaimDailyRewardParams) (models.DailyClaim, error) {
	req := &claimsv1.ClaimDailyRewardRequest{}
	if params.SubAccountID != nil {
		id, err := codecs.ParseAccountID(*params.SubAccountID, "sub_account_id")
		if err != nil {
			return models.DailyClaim{}, err
		}
		req.SubaccountId = id
	}
	return UnaryAuthDecoded(ctx, s.transport, s.client().ClaimDailyReward, req, decode.DailyClaimFromProto)
}
