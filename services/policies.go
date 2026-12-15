package services

import (
	"context"

	"github.com/Fabric-Labs/polyester-sdk-go/catalogs"
	"github.com/Fabric-Labs/polyester-sdk-go/codecs"
	"github.com/Fabric-Labs/polyester-sdk-go/codecs/decode"
	authv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/auth/v1"
	"github.com/Fabric-Labs/polyester-sdk-go/gen/auth/v1/authv1connect"
	"github.com/Fabric-Labs/polyester-sdk-go/models"
	"github.com/Fabric-Labs/polyester-sdk-go/realtime"
	"github.com/Fabric-Labs/polyester-sdk-go/transport"
)

// PoliciesService reads sub-account and API-key policies
// (auth.v1.PolicyService) and streams their updates. The reads take an API
// key or a session: sub-account policies need READ_SUBACCOUNT_POLICIES on an
// API key's policy, API-key policies READ_API_POLICIES. Policy writes take an
// interactive session and are not wrapped.
type PoliciesService struct {
	transport        *transport.Factory
	catalogs         *catalogs.Manager
	scoped           ScopedSubAccount
	defaultAccountID *string
	realtime         RealtimeClient
}

// NewPoliciesService builds the policies service. defaultSubAccountID is the
// sub-account the sub-account policy reads send when a call names none, as
// for the other account reads; cats names the markets of the policies' spot
// market rules.
func NewPoliciesService(factory *transport.Factory, cats *catalogs.Manager, realtime RealtimeClient, defaultAccountID, defaultSubAccountID *string) *PoliciesService {
	return &PoliciesService{
		transport:        factory,
		catalogs:         cats,
		scoped:           ScopedSubAccount{DefaultSubAccountID: defaultSubAccountID},
		defaultAccountID: defaultAccountID,
		realtime:         realtime,
	}
}

func (s *PoliciesService) client() authv1connect.PolicyServiceClient {
	return authv1connect.NewPolicyServiceClient(s.transport.HTTP, s.transport.Config.APIURL, s.transport.ConnectOptions(true)...)
}

// ListSubaccountPolicies reads the sub-account policies the caller may read,
// to load them at start-up or again after a gap in Subscribe. account and
// subAccountID select the sub-account as for Balances.List: without one
// ("main", or no default sub-account) it lists the policies the main account
// owns; with one, a current member reads the policy attached to that
// sub-account, and the owner still sees every policy their main account owns.
// A key scoped to a sub-account sees only the policy attached to it. The
// list is not paged.
func (s *PoliciesService) ListSubaccountPolicies(ctx context.Context, account AccountScope, subAccountID *string) (models.SubaccountPoliciesList, error) {
	req := &authv1.ListSubaccountPoliciesRequest{}
	if err := s.scoped.ApplyOptionalSubaccountIDPtr(&req.SubaccountId, account, subAccountID); err != nil {
		return models.SubaccountPoliciesList{}, err
	}
	return UnaryAuthDecoded(ctx, s.transport, s.client().ListSubaccountPolicies, req, func(msg *authv1.ListSubaccountPoliciesResponse) (models.SubaccountPoliciesList, error) {
		return decode.SubaccountPoliciesListFromProto(msg, s.catalogs)
	})
}

// GetSubaccountPolicy reads one sub-account policy by its public ID, with
// the sub-account selected as for ListSubaccountPolicies: without one the
// policy must be owned by the main account. A policyID that is no public ID,
// or names 0, is refused before sending; a reply naming another policy, or
// none, returns a *errors.ResponseContractError.
func (s *PoliciesService) GetSubaccountPolicy(ctx context.Context, policyID string, account AccountScope, subAccountID *string) (models.SubaccountPolicy, error) {
	id, err := codecs.ParseFieldID((*authv1.GetSubaccountPolicyRequest)(nil), "policy_id", policyID, "policy_id")
	if err != nil {
		return models.SubaccountPolicy{}, err
	}
	req := &authv1.GetSubaccountPolicyRequest{PolicyId: id}
	if err := s.scoped.ApplyOptionalSubaccountIDPtr(&req.SubaccountId, account, subAccountID); err != nil {
		return models.SubaccountPolicy{}, err
	}
	return UnaryAuthDecoded(ctx, s.transport, s.client().GetSubaccountPolicy, req, echoed("GetSubaccountPolicy", "policy_id", codecs.PublicID(req, "policy_id"), func(msg *authv1.GetSubaccountPolicyResponse) (string, bool) {
		return codecs.PublicID(msg.GetPolicy(), "id"), msg.GetPolicy() != nil
	}, func(msg *authv1.GetSubaccountPolicyResponse) (models.SubaccountPolicy, error) {
		return decode.SubaccountPolicyFromGet(msg, s.catalogs)
	}))
}

// ListAPIPolicies reads the API-key policies the caller may read, to load
// them at start-up or again after a gap in SubscribeAPIPolicies. It takes no
// sub-account: without keyID it lists the policies the main account owns;
// keyID names an API key (ak_...) for delegated administration and is sent as
// given, for the server to check. A key scoped to a sub-account sees only
// the policies of that sub-account's keys. The list is not paged.
func (s *PoliciesService) ListAPIPolicies(ctx context.Context, keyID *string) (models.ApiPoliciesList, error) {
	req := &authv1.ListApiPoliciesRequest{KeyId: keyID}
	return UnaryAuthDecoded(ctx, s.transport, s.client().ListApiPolicies, req, func(msg *authv1.ListApiPoliciesResponse) (models.ApiPoliciesList, error) {
		return decode.ApiPoliciesListFromProto(msg, s.catalogs)
	})
}

// GetAPIPolicy reads one API-key policy by its public ID, with keyID as for
// ListAPIPolicies: without it the policy must be owned by the main account.
// A policyID that is no public ID, or names 0, is refused before sending; a
// reply naming another policy, or none, returns a
// *errors.ResponseContractError.
func (s *PoliciesService) GetAPIPolicy(ctx context.Context, policyID string, keyID *string) (models.ApiPolicy, error) {
	id, err := codecs.ParseFieldID((*authv1.GetApiPolicyRequest)(nil), "policy_id", policyID, "policy_id")
	if err != nil {
		return models.ApiPolicy{}, err
	}
	req := &authv1.GetApiPolicyRequest{PolicyId: id, KeyId: keyID}
	return UnaryAuthDecoded(ctx, s.transport, s.client().GetApiPolicy, req, echoed("GetApiPolicy", "policy_id", codecs.PublicID(req, "policy_id"), func(msg *authv1.GetApiPolicyResponse) (string, bool) {
		return codecs.PublicID(msg.GetPolicy(), "id"), msg.GetPolicy() != nil
	}, func(msg *authv1.GetApiPolicyResponse) (models.ApiPolicy, error) {
		return decode.ApiPolicyFromGet(msg, s.catalogs)
	}))
}

// Subscribe streams the account's own sub-account policies, from
// private:auth:subaccount-policies:{account_id}:proto.
//
// It carries the account's own records only. Records the account reaches
// through a delegated sub-account role are published on a separate
// private:auth:subaccount-policies:delegated:{account_id}:proto stream, which only the account's signed-in session may
// subscribe to: an API key is refused there with
// AUTH_SESSION_KIND_NOT_ALLOWED, so this SDK does not expose it. The
// subscription token is issued exactly when the sub-account policy read would answer the
// caller: an API key needs READ_SUBACCOUNT_POLICIES on its policy, and a refusal returns
// that read's own error code (for example AUTH_API_KEY_ACCESS_DENIED).
func (s *PoliciesService) Subscribe(ctx context.Context, accountID any) (*realtime.Subscription[realtime.Event[models.SubaccountPolicy]], error) {
	return SubscribeAccountProto(ctx, s.realtime, "private:auth:subaccount-policies:{account_id}:proto", accountID, s.defaultAccountID, decode.SubaccountPolicyFromBytes)
}

// SubscribeSubaccountPolicies is Subscribe: the account's own sub-account
// policies only.
func (s *PoliciesService) SubscribeSubaccountPolicies(ctx context.Context, accountID any) (*realtime.Subscription[realtime.Event[models.SubaccountPolicy]], error) {
	return s.Subscribe(ctx, accountID)
}

// SubscribeAPIPolicies subscribes to private API-key policy snapshots for an account.
//
// It carries the API-key policies of the account's own keys only. Policies of
// keys on sub-accounts the account administers through a delegated role are
// published on a separate private:auth:api-policies:delegated:{account_id}:proto
// stream, which only the account's signed-in session may subscribe to: an API
// key is refused there with AUTH_SESSION_KIND_NOT_ALLOWED, so this SDK does
// not expose it. The subscription token is issued exactly when the API-key
// policy read would answer the caller: an API key needs READ_API_POLICIES on
// its policy, and a refusal returns that read's own error code (for example
// AUTH_API_KEY_ACCESS_DENIED).
func (s *PoliciesService) SubscribeAPIPolicies(ctx context.Context, accountID any) (*realtime.Subscription[realtime.Event[models.ApiPolicy]], error) {
	return SubscribeAccountProto(ctx, s.realtime, "private:auth:api-policies:{account_id}:proto", accountID, s.defaultAccountID, decode.ApiPolicyFromBytes)
}
