package decode

import (
	"github.com/Fabric-Labs/polyester-sdk-go/catalogs"
	"github.com/Fabric-Labs/polyester-sdk-go/codecs"
	sdkerrors "github.com/Fabric-Labs/polyester-sdk-go/errors"
	authv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/auth/v1"
	"github.com/Fabric-Labs/polyester-sdk-go/models"
)

func spotMarketRules(rules []*authv1.SpotMarketRule, cats *catalogs.Manager) []models.SpotMarketRule {
	if len(rules) == 0 {
		return nil
	}
	out := make([]models.SpotMarketRule, 0, len(rules))
	for _, rule := range rules {
		if rule == nil {
			continue
		}
		id := rule.GetSymbolId()
		out = append(out, models.SpotMarketRule{
			SymbolID: id,
			Symbol:   catalogSymbol(cats, id),
		})
	}
	return out
}

func policyActions(actions []authv1.PolicyAction) []string {
	if len(actions) == 0 {
		return nil
	}
	out := make([]string, 0, len(actions))
	for _, action := range actions {
		if action == authv1.PolicyAction_UNSPECIFIED {
			continue
		}
		out = append(out, action.String())
	}
	return out
}

func marketScopeLabel(scope authv1.MarketScope_Value) string {
	switch scope {
	case authv1.MarketScope_ALL:
		return "ALL"
	case authv1.MarketScope_ALLOWLIST:
		return "ALLOWLIST"
	default:
		return ""
	}
}

func sourceTemplateID(id uint64) string {
	if id == 0 {
		return ""
	}
	return codecs.FormatUint64ID(id)
}

// requireTemplateLineage refuses a policy whose template lineage is
// incomplete: the contract sets source_template_id and
// source_template_revision together on a copy of a template, and neither on
// a policy that is no copy.
func requireTemplateLineage(operation string, templateID, revision uint64) error {
	switch {
	case templateID != 0 && revision == 0:
		return &sdkerrors.ResponseContractError{Operation: operation, Msg: "a policy copied from a template without the template's source_template_revision"}
	case templateID == 0 && revision != 0:
		return &sdkerrors.ResponseContractError{Operation: operation, Msg: "a policy with a source_template_revision but no source_template_id"}
	}
	return nil
}

// SubaccountPolicyFromView decodes one subaccount policy view.
func SubaccountPolicyFromView(msg *authv1.SubaccountPolicyView, cats *catalogs.Manager) *models.SubaccountPolicy {
	if msg == nil {
		return nil
	}
	return &models.SubaccountPolicy{
		PolicyID:               codecs.FormatUint64ID(msg.GetId()),
		Name:                   msg.GetName(),
		Description:            msg.GetDescription(),
		Revision:               msg.GetRevision(),
		SpotMarkets:            spotMarketRules(msg.GetSpotMarkets(), cats),
		SpotMarketScope:        marketScopeLabel(msg.GetSpotMarketScope()),
		Actions:                policyActions(msg.GetActions()),
		IsTemplate:             msg.GetIsTemplate(),
		SourceTemplateID:       sourceTemplateID(msg.GetSourceTemplateId()),
		SourceTemplateRevision: msg.GetSourceTemplateRevision(),
		MaxOrderNotional:       msg.GetMaxOrderNotional(),
		MaxOpenOrders:          msg.GetMaxOpenOrders(),
		TradingHalted:          msg.GetTradingHalted(),
		Locked:                 msg.GetLocked(),
		ReviewAt:               timestampTime(msg.GetReviewAt()),
		ExpiresAt:              timestampTime(msg.GetExpiresAt()),
		CreatedAt:              timestampTime(msg.GetCreatedAt()),
		UpdatedAt:              timestampTime(msg.GetUpdatedAt()),
	}
}

// SubaccountPolicyMessageFromProto decodes one subaccount policy message.
func SubaccountPolicyMessageFromProto(msg *authv1.SubaccountPolicyView) *models.SubaccountPolicy {
	return SubaccountPolicyFromView(msg, nil)
}

// ApiPolicyFromView decodes one API key policy view.
func ApiPolicyFromView(msg *authv1.ApiPolicyView, cats *catalogs.Manager) *models.ApiPolicy {
	if msg == nil {
		return nil
	}
	return &models.ApiPolicy{
		PolicyID:               codecs.FormatUint64ID(msg.GetId()),
		Name:                   msg.GetName(),
		Description:            msg.GetDescription(),
		Revision:               msg.GetRevision(),
		SpotMarkets:            spotMarketRules(msg.GetSpotMarkets(), cats),
		SpotMarketScope:        marketScopeLabel(msg.GetSpotMarketScope()),
		Actions:                policyActions(msg.GetActions()),
		IsTemplate:             msg.GetIsTemplate(),
		SourceTemplateID:       sourceTemplateID(msg.GetSourceTemplateId()),
		SourceTemplateRevision: msg.GetSourceTemplateRevision(),
		CreatedAt:              timestampTime(msg.GetCreatedAt()),
		UpdatedAt:              timestampTime(msg.GetUpdatedAt()),
	}
}

// ApiPolicyMessageFromProto decodes one API key policy message.
func ApiPolicyMessageFromProto(msg *authv1.ApiPolicyView) *models.ApiPolicy {
	return ApiPolicyFromView(msg, nil)
}

// policyView checks a policy a read returns: present, with its ID and its
// template lineage complete.
func policyView(op string, present bool, id, templateID, revision uint64) error {
	if !present {
		return &sdkerrors.ResponseContractError{Operation: op, Msg: "missing policy"}
	}
	if err := requireID(op, "policy id", id); err != nil {
		return err
	}
	return requireTemplateLineage(op, templateID, revision)
}

func subaccountPolicy(op string, msg *authv1.SubaccountPolicyView, cats *catalogs.Manager) (models.SubaccountPolicy, error) {
	if err := policyView(op, msg != nil, msg.GetId(), msg.GetSourceTemplateId(), msg.GetSourceTemplateRevision()); err != nil {
		return models.SubaccountPolicy{}, err
	}
	return *SubaccountPolicyFromView(msg, cats), nil
}

func apiPolicy(op string, msg *authv1.ApiPolicyView, cats *catalogs.Manager) (models.ApiPolicy, error) {
	if err := policyView(op, msg != nil, msg.GetId(), msg.GetSourceTemplateId(), msg.GetSourceTemplateRevision()); err != nil {
		return models.ApiPolicy{}, err
	}
	return *ApiPolicyFromView(msg, cats), nil
}

// SubaccountPoliciesListFromProto decodes a ListSubaccountPolicies reply. A
// policy without its ID or with half a template lineage returns a
// *errors.ResponseContractError.
func SubaccountPoliciesListFromProto(msg *authv1.ListSubaccountPoliciesResponse, cats *catalogs.Manager) (models.SubaccountPoliciesList, error) {
	out := models.SubaccountPoliciesList{Policies: make([]models.SubaccountPolicy, 0, len(msg.GetPolicies()))}
	for _, view := range msg.GetPolicies() {
		policy, err := subaccountPolicy("ListSubaccountPolicies", view, cats)
		if err != nil {
			return models.SubaccountPoliciesList{}, err
		}
		out.Policies = append(out.Policies, policy)
	}
	return out, nil
}

// SubaccountPolicyFromGet decodes a GetSubaccountPolicy reply; one without
// its policy returns a *errors.ResponseContractError.
func SubaccountPolicyFromGet(msg *authv1.GetSubaccountPolicyResponse, cats *catalogs.Manager) (models.SubaccountPolicy, error) {
	return subaccountPolicy("GetSubaccountPolicy", msg.GetPolicy(), cats)
}

// ApiPoliciesListFromProto decodes a ListApiPolicies reply, as
// SubaccountPoliciesListFromProto does.
func ApiPoliciesListFromProto(msg *authv1.ListApiPoliciesResponse, cats *catalogs.Manager) (models.ApiPoliciesList, error) {
	out := models.ApiPoliciesList{Policies: make([]models.ApiPolicy, 0, len(msg.GetPolicies()))}
	for _, view := range msg.GetPolicies() {
		policy, err := apiPolicy("ListApiPolicies", view, cats)
		if err != nil {
			return models.ApiPoliciesList{}, err
		}
		out.Policies = append(out.Policies, policy)
	}
	return out, nil
}

// ApiPolicyFromGet decodes a GetApiPolicy reply; one without its policy
// returns a *errors.ResponseContractError.
func ApiPolicyFromGet(msg *authv1.GetApiPolicyResponse, cats *catalogs.Manager) (models.ApiPolicy, error) {
	return apiPolicy("GetApiPolicy", msg.GetPolicy(), cats)
}
