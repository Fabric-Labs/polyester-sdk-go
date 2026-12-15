package polyester

import (
	"context"
	stderrors "errors"
	"net/http"
	"sync"
	"testing"

	"connectrpc.com/connect"
	"google.golang.org/protobuf/proto"

	"github.com/Fabric-Labs/polyester-sdk-go/auth"
	sdkerrors "github.com/Fabric-Labs/polyester-sdk-go/errors"
	authv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/auth/v1"
	"github.com/Fabric-Labs/polyester-sdk-go/gen/auth/v1/authv1connect"
	"github.com/Fabric-Labs/polyester-sdk-go/internal/hardening"
	"github.com/Fabric-Labs/polyester-sdk-go/publicid"
)

type fakePolicies struct {
	authv1connect.UnimplementedPolicyServiceHandler

	mu       sync.Mutex
	sent     []proto.Message
	unsigned int
	// subaccount and api answer every read of their kind; deny refuses them.
	subaccount []*authv1.SubaccountPolicyView
	api        []*authv1.ApiPolicyView
	deny       bool
}

func (f *fakePolicies) record(h http.Header, msg proto.Message) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if h.Get("X-API-KEY-ID") == "" || h.Get("X-API-SIGNATURE") == "" {
		f.unsigned++
	}
	f.sent = append(f.sent, proto.Clone(msg))
	if f.deny {
		// The API's refusal of a key without the read's permission.
		denied := connect.NewError(connect.CodePermissionDenied, stderrors.New("API key lacks READ_API_POLICIES"))
		detail, err := connect.NewErrorDetail(&authv1.AuthErrorDetail{
			Code:    authv1.AuthErrorCode_AUTH_API_KEY_ACCESS_DENIED,
			Message: "API key lacks READ_API_POLICIES",
		})
		if err != nil {
			return err
		}
		denied.AddDetail(detail)
		return denied
	}
	return nil
}

func (f *fakePolicies) ListSubaccountPolicies(_ context.Context, req *connect.Request[authv1.ListSubaccountPoliciesRequest]) (*connect.Response[authv1.ListSubaccountPoliciesResponse], error) {
	if err := f.record(req.Header(), req.Msg); err != nil {
		return nil, err
	}
	return connect.NewResponse(&authv1.ListSubaccountPoliciesResponse{Policies: f.subaccount}), nil
}

func (f *fakePolicies) GetSubaccountPolicy(_ context.Context, req *connect.Request[authv1.GetSubaccountPolicyRequest]) (*connect.Response[authv1.GetSubaccountPolicyResponse], error) {
	if err := f.record(req.Header(), req.Msg); err != nil {
		return nil, err
	}
	resp := &authv1.GetSubaccountPolicyResponse{}
	if len(f.subaccount) > 0 {
		resp.Policy = f.subaccount[0]
	}
	return connect.NewResponse(resp), nil
}

func (f *fakePolicies) ListApiPolicies(_ context.Context, req *connect.Request[authv1.ListApiPoliciesRequest]) (*connect.Response[authv1.ListApiPoliciesResponse], error) {
	if err := f.record(req.Header(), req.Msg); err != nil {
		return nil, err
	}
	return connect.NewResponse(&authv1.ListApiPoliciesResponse{Policies: f.api}), nil
}

func (f *fakePolicies) GetApiPolicy(_ context.Context, req *connect.Request[authv1.GetApiPolicyRequest]) (*connect.Response[authv1.GetApiPolicyResponse], error) {
	if err := f.record(req.Header(), req.Msg); err != nil {
		return nil, err
	}
	resp := &authv1.GetApiPolicyResponse{}
	if len(f.api) > 0 {
		resp.Policy = f.api[0]
	}
	return connect.NewResponse(resp), nil
}

func (f *fakePolicies) last() proto.Message {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.sent) == 0 {
		return nil
	}
	return f.sent[len(f.sent)-1]
}

func newPoliciesClient(t *testing.T, fake *fakePolicies, defaultSub *string) *Client {
	t.Helper()
	mux := http.NewServeMux()
	path, handler := authv1connect.NewPolicyServiceHandler(fake)
	mux.Handle(path, handler)
	srv := hardening.NewTestServer(mux)
	t.Cleanup(srv.Close)
	keypair := auth.GenerateEd25519Keypair()
	client, err := New(Config{APIURL: srv.URL, APIKeyID: "ak_policies", APIPrivateKey: keypair.SecretKeyHex, DefaultSubAccountID: defaultSub, SkipCatalogHydration: true})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = client.Close() })
	return client
}

const (
	policyID   uint64 = 9_000_000_101
	otherID    uint64 = 9_000_000_102
	subID      uint64 = 9_000_000_201
	defaultID  uint64 = 9_000_000_202
	templateID uint64 = 9_000_000_301
)

func subaccountView(id uint64) *authv1.SubaccountPolicyView {
	return &authv1.SubaccountPolicyView{
		Id: id, Name: "desk", Revision: 3, MaxOpenOrders: 50, TradingHalted: true,
		Actions:          []authv1.PolicyAction{authv1.PolicyAction_TRADE_SPOT},
		SpotMarkets:      []*authv1.SpotMarketRule{{SymbolId: 1}},
		SpotMarketScope:  authv1.MarketScope_ALLOWLIST,
		SourceTemplateId: templateID, SourceTemplateRevision: 2,
	}
}

func apiView(id uint64) *authv1.ApiPolicyView {
	return &authv1.ApiPolicyView{
		Id: id, Name: "bot", Revision: 1,
		Actions:         []authv1.PolicyAction{authv1.PolicyAction_READ_PNL},
		SpotMarketScope: authv1.MarketScope_ALL,
	}
}

// The sub-account policy reads send the call's sub-account as other reads
// take it: none for the main account, the client's default sub-account when
// the call names none, and the one it names.
func TestPolicyReadsSendTheSubAccountScope(t *testing.T) {
	sub, def := publicid.Format(publicid.Account, subID), publicid.Format(publicid.Account, defaultID)
	for _, tc := range []struct {
		name       string
		defaultSub *string
		account    any
		subAccount *string
		want       *uint64
	}{
		{name: "none"},
		{name: "default", defaultSub: &def, want: &[]uint64{defaultID}[0]},
		{name: "active", defaultSub: &def, account: "active", want: &[]uint64{defaultID}[0]},
		{name: "main", defaultSub: &def, account: "main"},
		{name: "explicit", defaultSub: &def, subAccount: &sub, want: &[]uint64{subID}[0]},
		{name: "selector", account: map[string]string{"subaccountId": sub}, want: &[]uint64{subID}[0]},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fake := &fakePolicies{subaccount: []*authv1.SubaccountPolicyView{subaccountView(policyID)}}
			client := newPoliciesClient(t, fake, tc.defaultSub)
			if _, err := client.Policies.ListSubaccountPolicies(context.Background(), tc.account, tc.subAccount); err != nil {
				t.Fatal(err)
			}
			if got := fake.last().(*authv1.ListSubaccountPoliciesRequest).SubaccountId; !equalOptional(got, tc.want) {
				t.Fatalf("list subaccount_id = %v, want %v", deref(got), deref(tc.want))
			}
			if _, err := client.Policies.GetSubaccountPolicy(context.Background(), publicid.Format(publicid.Policy, policyID), tc.account, tc.subAccount); err != nil {
				t.Fatal(err)
			}
			got := fake.last().(*authv1.GetSubaccountPolicyRequest)
			if !equalOptional(got.SubaccountId, tc.want) || got.GetPolicyId() != policyID {
				t.Fatalf("get = %v, want subaccount_id %v and policy_id %d", got, deref(tc.want), policyID)
			}
			if fake.unsigned != 0 {
				t.Fatalf("%d unsigned requests", fake.unsigned)
			}
		})
	}
}

func equalOptional(got, want *uint64) bool {
	return (got == nil) == (want == nil) && (got == nil || *got == *want)
}

func deref(v *uint64) any {
	if v == nil {
		return nil
	}
	return *v
}

// The API-key policy reads take no sub-account: key_id is sent as given,
// and left out when the call names none.
func TestAPIPolicyReadsSendTheKeyAsGiven(t *testing.T) {
	key := "ak_0123456789abcdef0123456789abcdef"
	for _, keyID := range []*string{nil, &key} {
		fake := &fakePolicies{api: []*authv1.ApiPolicyView{apiView(policyID)}}
		def := publicid.Format(publicid.Account, defaultID)
		client := newPoliciesClient(t, fake, &def)
		if _, err := client.Policies.ListAPIPolicies(context.Background(), keyID); err != nil {
			t.Fatal(err)
		}
		if got := fake.last().(*authv1.ListApiPoliciesRequest).KeyId; (got == nil) != (keyID == nil) || (got != nil && *got != key) {
			t.Fatalf("list key_id = %v, want %v", got, keyID)
		}
		if _, err := client.Policies.GetAPIPolicy(context.Background(), publicid.Format(publicid.Policy, policyID), keyID); err != nil {
			t.Fatal(err)
		}
		got := fake.last().(*authv1.GetApiPolicyRequest)
		if (got.KeyId == nil) != (keyID == nil) || got.GetPolicyId() != policyID {
			t.Fatalf("get = %v, want key_id %v and policy_id %d", got, keyID, policyID)
		}
	}
}

// The reads return the models the subscriptions deliver.
func TestPolicyReadsDecodeThePolicies(t *testing.T) {
	fake := &fakePolicies{
		subaccount: []*authv1.SubaccountPolicyView{subaccountView(policyID), subaccountView(otherID)},
		api:        []*authv1.ApiPolicyView{apiView(policyID)},
	}
	client := newPoliciesClient(t, fake, nil)
	ctx := context.Background()
	subs, err := client.Policies.ListSubaccountPolicies(ctx, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(subs.Policies) != 2 || subs.Policies[1].PolicyID != publicid.Format(publicid.Policy, otherID) {
		t.Fatalf("subaccount policies = %+v", subs)
	}
	p := subs.Policies[0]
	if p.PolicyID != publicid.Format(publicid.Policy, policyID) || p.Name != "desk" || p.Revision != 3 || p.MaxOpenOrders != 50 || !p.TradingHalted ||
		p.SpotMarketScope != "ALLOWLIST" || len(p.Actions) != 1 || p.Actions[0] != "TRADE_SPOT" ||
		len(p.SpotMarkets) != 1 || p.SpotMarkets[0].SymbolID != 1 ||
		p.SourceTemplateID != publicid.Format(publicid.Policy, templateID) || p.SourceTemplateRevision != 2 {
		t.Fatalf("subaccount policy = %+v", p)
	}
	got, err := client.Policies.GetSubaccountPolicy(ctx, publicid.Format(publicid.Policy, policyID), nil, nil)
	if err != nil || got.PolicyID != p.PolicyID || got.Name != "desk" {
		t.Fatalf("get subaccount policy = %+v, %v", got, err)
	}
	apis, err := client.Policies.ListAPIPolicies(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(apis.Policies) != 1 || apis.Policies[0].PolicyID != publicid.Format(publicid.Policy, policyID) || apis.Policies[0].Name != "bot" ||
		apis.Policies[0].SpotMarketScope != "ALL" || apis.Policies[0].Actions[0] != "READ_PNL" {
		t.Fatalf("API policies = %+v", apis)
	}
	api, err := client.Policies.GetAPIPolicy(ctx, publicid.Format(publicid.Policy, policyID), nil)
	if err != nil || api.PolicyID != publicid.Format(publicid.Policy, policyID) || api.Name != "bot" {
		t.Fatalf("get API policy = %+v, %v", api, err)
	}
}

// A policy ID that names no ID, and a sub-account selector that names none,
// are refused before sending.
func TestPolicyReadsRefuseBadIDsBeforeSending(t *testing.T) {
	fake := &fakePolicies{}
	client := newPoliciesClient(t, fake, nil)
	ctx := context.Background()
	blank := ""
	for _, id := range []string{"", "1", "0", "not-base58!"} {
		if _, err := client.Policies.GetSubaccountPolicy(ctx, id, nil, nil); !isValidation(err) {
			t.Fatalf("GetSubaccountPolicy(%q) = %v, want a ValidationError", id, err)
		}
		if _, err := client.Policies.GetAPIPolicy(ctx, id, nil); !isValidation(err) {
			t.Fatalf("GetAPIPolicy(%q) = %v, want a ValidationError", id, err)
		}
	}
	if _, err := client.Policies.ListSubaccountPolicies(ctx, nil, &blank); !isValidation(err) {
		t.Fatalf("blank sub-account = %v, want a ValidationError", err)
	}
	if _, err := client.Policies.ListSubaccountPolicies(ctx, "main", &blank); !isValidation(err) {
		t.Fatalf("both selectors = %v, want a ValidationError", err)
	}
	if fake.last() != nil {
		t.Fatalf("sent %v, want nothing sent", fake.last())
	}
}

// A get reply naming another policy or none, and a policy without its ID or
// with half a template lineage, break the response contract.
func TestPolicyReadsRefuseAReplyThatBreaksTheContract(t *testing.T) {
	ctx := context.Background()
	half := subaccountView(policyID)
	half.SourceTemplateRevision = 0
	for name, fake := range map[string]*fakePolicies{
		"another policy": {subaccount: []*authv1.SubaccountPolicyView{subaccountView(otherID)}, api: []*authv1.ApiPolicyView{apiView(otherID)}},
		"no policy":      {},
		"no ID":          {subaccount: []*authv1.SubaccountPolicyView{subaccountView(0)}, api: []*authv1.ApiPolicyView{apiView(0)}},
		"half a lineage": {subaccount: []*authv1.SubaccountPolicyView{half}},
	} {
		t.Run(name, func(t *testing.T) {
			client := newPoliciesClient(t, fake, nil)
			var contract *sdkerrors.ResponseContractError
			if _, err := client.Policies.GetSubaccountPolicy(ctx, publicid.Format(publicid.Policy, policyID), nil, nil); !stderrors.As(err, &contract) {
				t.Fatalf("GetSubaccountPolicy = %v, want a ResponseContractError", err)
			}
			if name == "half a lineage" {
				if _, err := client.Policies.ListSubaccountPolicies(ctx, nil, nil); !stderrors.As(err, &contract) {
					t.Fatalf("ListSubaccountPolicies = %v, want a ResponseContractError", err)
				}
				return
			}
			if _, err := client.Policies.GetAPIPolicy(ctx, publicid.Format(publicid.Policy, policyID), nil); !stderrors.As(err, &contract) {
				t.Fatalf("GetAPIPolicy = %v, want a ResponseContractError", err)
			}
			if name == "no ID" {
				if _, err := client.Policies.ListSubaccountPolicies(ctx, nil, nil); !stderrors.As(err, &contract) {
					t.Fatalf("ListSubaccountPolicies = %v, want a ResponseContractError", err)
				}
				if _, err := client.Policies.ListAPIPolicies(ctx, nil); !stderrors.As(err, &contract) {
					t.Fatalf("ListAPIPolicies = %v, want a ResponseContractError", err)
				}
			}
		})
	}
}

// A key without the read's permission is refused with the API's typed
// denial, an *errors.APIError naming AUTH_API_KEY_ACCESS_DENIED, as on every
// other read.
func TestPolicyReadsReturnTheRefusal(t *testing.T) {
	client := newPoliciesClient(t, &fakePolicies{deny: true}, nil)
	ctx := context.Background()
	for name, call := range map[string]func() error{
		"ListSubaccountPolicies": func() error { _, err := client.Policies.ListSubaccountPolicies(ctx, nil, nil); return err },
		"GetSubaccountPolicy": func() error {
			_, err := client.Policies.GetSubaccountPolicy(ctx, publicid.Format(publicid.Policy, policyID), nil, nil)
			return err
		},
		"ListAPIPolicies": func() error { _, err := client.Policies.ListAPIPolicies(ctx, nil); return err },
		"GetAPIPolicy": func() error {
			_, err := client.Policies.GetAPIPolicy(ctx, publicid.Format(publicid.Policy, policyID), nil)
			return err
		},
	} {
		err := call()
		var apiErr *sdkerrors.APIError
		if !stderrors.As(err, &apiErr) || sdkerrors.AuthErrorCode(err) != authv1.AuthErrorCode_AUTH_API_KEY_ACCESS_DENIED.String() {
			t.Fatalf("%s = %T %v, want an *errors.APIError naming AUTH_API_KEY_ACCESS_DENIED", name, err, err)
		}
	}
}
