package services

import (
	"context"
	"encoding/base64"
	"errors"
	"net/http"
	"sync"
	"testing"
	"time"

	"connectrpc.com/connect"
	"github.com/Fabric-Labs/polyester-sdk-go/auth"
	"github.com/Fabric-Labs/polyester-sdk-go/codecs"
	sdkerrors "github.com/Fabric-Labs/polyester-sdk-go/errors"
	authv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/auth/v1"
	claimsv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/claims/v1"
	"github.com/Fabric-Labs/polyester-sdk-go/gen/claims/v1/claimsv1connect"
	typev1 "github.com/Fabric-Labs/polyester-sdk-go/gen/polyester/type/v1"
	"github.com/Fabric-Labs/polyester-sdk-go/internal/hardening"
	"github.com/Fabric-Labs/polyester-sdk-go/models"
	"github.com/Fabric-Labs/polyester-sdk-go/transport"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"
)

var (
	claimResetAt   = &timestamppb.Timestamp{Seconds: 1_796_169_600}
	claimClaimedAt = &timestamppb.Timestamp{Seconds: 1_796_100_000, Nanos: 123_456_789}
	claimCampaign  = &claimsv1.ClaimCampaign{CampaignId: "camp-1", Name: "Daily bonus", Description: "One reward per UTC day", ClaimPolicy: claimsv1.ClaimPolicy_UTC_DAILY}
	// 2^64 + 5 e18 units: the amount needs both words of the U128.
	claimRewards = []*claimsv1.DailyClaimReward{
		{AssetId: 1, AssetCode: "USDT", AmountE18: &typev1.U128{Lo: 1_500_000_000_000_000_000}},
		{AssetId: 7, AssetCode: "PLY", AmountE18: &typev1.U128{Hi: 1, Lo: 5}},
	}
)

// claimsHandler serves a day's claim as the contract does: the first claim
// creates it with the destination it names, and every later claim returns
// that claim and its destination.
type claimsHandler struct {
	claimsv1connect.UnimplementedClaimsServiceHandler
	mu        sync.Mutex
	statuses  int
	claims    []*claimsv1.ClaimDailyRewardRequest
	created   *claimsv1.ClaimDailyRewardResponse
	statusErr error
	claimErr  error
}

func (h *claimsHandler) GetDailyClaimStatus(_ context.Context, _ *connect.Request[claimsv1.GetDailyClaimStatusRequest]) (*connect.Response[claimsv1.GetDailyClaimStatusResponse], error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.statuses++
	if h.statusErr != nil {
		return nil, h.statusErr
	}
	return connect.NewResponse(&claimsv1.GetDailyClaimStatusResponse{
		State:             claimsv1.DailyClaimState_CLAIM_PAYOUT_DELAYED,
		ResetAt:           claimResetAt,
		Rewards:           claimRewards,
		ClaimId:           "claim-1",
		Campaign:          claimCampaign,
		SubaccountId:      42,
		PayoutDelayReason: claimsv1.ErrorCode_ERROR_CODE_CLAIM_PAYOUT_UNAVAILABLE,
	}), nil
}

func (h *claimsHandler) ClaimDailyReward(_ context.Context, req *connect.Request[claimsv1.ClaimDailyRewardRequest]) (*connect.Response[claimsv1.ClaimDailyRewardResponse], error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.claims = append(h.claims, proto.Clone(req.Msg).(*claimsv1.ClaimDailyRewardRequest))
	if h.claimErr != nil {
		return nil, h.claimErr
	}
	if h.created == nil {
		h.created = &claimsv1.ClaimDailyRewardResponse{
			ClaimId:      "claim-1",
			State:        claimsv1.DailyClaimState_CLAIM_CLAIMED,
			ClaimedAt:    claimClaimedAt,
			Rewards:      claimRewards,
			Transfers:    []*claimsv1.DailyClaimTransfer{{AssetId: 1, TransferId: "xfr-1"}, {AssetId: 7, TransferId: "xfr-2"}},
			ResetAt:      claimResetAt,
			Campaign:     claimCampaign,
			SubaccountId: req.Msg.GetSubaccountId(),
		}
	}
	return connect.NewResponse(proto.Clone(h.created).(*claimsv1.ClaimDailyRewardResponse)), nil
}

func newDailyClaimsServiceBehind(t *testing.T, handler http.Handler) *DailyClaimsService {
	t.Helper()
	srv := hardening.NewTestServer(handler)
	t.Cleanup(srv.Close)
	creds, err := auth.LoadCredentials("ak_test", auth.GenerateEd25519Keypair().SecretKeyHex.Reveal(), false)
	if err != nil {
		t.Fatal(err)
	}
	cfg := transport.DefaultConfig()
	cfg.APIURL = srv.URL
	return NewDailyClaimsService(transport.NewFactory(cfg, creds, nil))
}

func newDailyClaimsService(t *testing.T, handler claimsv1connect.ClaimsServiceHandler) *DailyClaimsService {
	t.Helper()
	mux := http.NewServeMux()
	path, h := claimsv1connect.NewClaimsServiceHandler(handler)
	mux.Handle(path, h)
	return newDailyClaimsServiceBehind(t, mux)
}

func claimError(t *testing.T, code connect.Code, detail proto.Message) error {
	t.Helper()
	err := connect.NewError(code, errors.New("claim refused"))
	wire, detailErr := connect.NewErrorDetail(detail)
	if detailErr != nil {
		t.Fatal(detailErr)
	}
	err.AddDetail(wire)
	return err
}

func checkRewards(t *testing.T, got []models.DailyClaimReward) {
	t.Helper()
	if len(got) != 2 || got[0].AssetID != 1 || got[0].AssetCode != "USDT" || got[1].AssetID != 7 || got[1].AssetCode != "PLY" {
		t.Fatalf("rewards = %+v", got)
	}
	for i, want := range []string{"1.5", "18.446744073709551621"} {
		amount, err := got[i].Amount.Format()
		if err != nil || amount != want {
			t.Fatalf("reward %d amount = %q, %v; want %q", i, amount, err, want)
		}
		if got[i].Amount.Domain() != models.QuantityDomainLedgerE18 || got[i].Amount.AssetID() == nil || *got[i].Amount.AssetID() != got[i].AssetID {
			t.Fatalf("reward %d amount domain %v asset %v", i, got[i].Amount.Domain(), got[i].Amount.AssetID())
		}
	}
}

func checkCampaign(t *testing.T, got *models.DailyClaimCampaign) {
	t.Helper()
	want := models.DailyClaimCampaign{CampaignID: "camp-1", Name: "Daily bonus", Description: "One reward per UTC day", ClaimPolicy: "utc_daily"}
	if got == nil || *got != want {
		t.Fatalf("campaign = %+v, want %+v", got, want)
	}
}

// GetStatus decodes every field: the state, the reset time, exact amounts,
// the campaign, the destination as a public ID and the payout delay reason
// named as errors.APIError.Code names it.
func TestDailyClaimsGetStatusDecodesEveryField(t *testing.T) {
	handler := &claimsHandler{}
	status, err := newDailyClaimsService(t, handler).GetStatus(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if status.State != models.DailyClaimStatePayoutDelayed || status.ClaimID != "claim-1" {
		t.Fatalf("status = %+v", status)
	}
	if status.ResetAt == nil || !status.ResetAt.Equal(claimResetAt.AsTime()) || status.ResetAt.Location() != time.UTC {
		t.Fatalf("reset at = %v", status.ResetAt)
	}
	checkRewards(t, status.Rewards)
	checkCampaign(t, status.Campaign)
	if status.SubaccountID != codecs.FormatID(42) {
		t.Fatalf("sub-account = %q", status.SubaccountID)
	}
	if status.PayoutDelayReason != sdkerrors.CodeClaimPayoutUnavailable {
		t.Fatalf("payout delay reason = %q", status.PayoutDelayReason)
	}
	if handler.statuses != 1 {
		t.Fatalf("status reads = %d", handler.statuses)
	}
}

// A day with nothing claimed yet reads empty references, never "1" (the
// public ID of 0) or a zero-valued campaign; a newer state is kept as a label.
func TestDailyClaimStatusDecodesAnAvailableRewardAndAFutureState(t *testing.T) {
	status, err := decodeStatus(t, &claimsv1.GetDailyClaimStatusResponse{State: claimsv1.DailyClaimState_CLAIM_AVAILABLE, ResetAt: claimResetAt, Rewards: claimRewards[:1]})
	if err != nil {
		t.Fatal(err)
	}
	if status.State != models.DailyClaimStateAvailable || status.ClaimID != "" || status.SubaccountID != "" || status.Campaign != nil || status.PayoutDelayReason != "" || len(status.Rewards) != 1 {
		t.Fatalf("status = %+v", status)
	}
	status, err = decodeStatus(t, &claimsv1.GetDailyClaimStatusResponse{State: 99, PayoutDelayReason: 77})
	if err != nil {
		t.Fatal(err)
	}
	if status.State != "unknown(99)" || status.PayoutDelayReason != "UNKNOWN_ERROR_CODE(77)" || status.Rewards == nil {
		t.Fatalf("future status = %+v", status)
	}
}

func decodeStatus(t *testing.T, msg *claimsv1.GetDailyClaimStatusResponse) (models.DailyClaimStatus, error) {
	t.Helper()
	return newDailyClaimsService(t, &statusReply{msg: msg}).GetStatus(context.Background())
}

type statusReply struct {
	claimsv1connect.UnimplementedClaimsServiceHandler
	msg *claimsv1.GetDailyClaimStatusResponse
}

func (h *statusReply) GetDailyClaimStatus(context.Context, *connect.Request[claimsv1.GetDailyClaimStatusRequest]) (*connect.Response[claimsv1.GetDailyClaimStatusResponse], error) {
	return connect.NewResponse(h.msg), nil
}

// Claim sends the destination sub-account and decodes the claim: transfers,
// the completion time and the destination it was paid to.
func TestDailyClaimsClaimSendsDestinationAndDecodesTheClaim(t *testing.T) {
	handler := &claimsHandler{}
	sub := codecs.FormatID(42)
	claim, err := newDailyClaimsService(t, handler).Claim(context.Background(), ClaimDailyRewardParams{SubAccountID: &sub})
	if err != nil {
		t.Fatal(err)
	}
	if len(handler.claims) != 1 || handler.claims[0].GetSubaccountId() != 42 {
		t.Fatalf("claim requests = %v", handler.claims)
	}
	if claim.ClaimID != "claim-1" || claim.State != models.DailyClaimStateClaimed || claim.SubaccountID != sub {
		t.Fatalf("claim = %+v", claim)
	}
	if claim.ClaimedAt == nil || !claim.ClaimedAt.Equal(claimClaimedAt.AsTime()) || claim.ResetAt == nil || !claim.ResetAt.Equal(claimResetAt.AsTime()) {
		t.Fatalf("claimed at %v reset at %v", claim.ClaimedAt, claim.ResetAt)
	}
	checkRewards(t, claim.Rewards)
	checkCampaign(t, claim.Campaign)
	want := []models.DailyClaimTransfer{{AssetID: 1, TransferID: "xfr-1"}, {AssetID: 7, TransferID: "xfr-2"}}
	if len(claim.Transfers) != 2 || claim.Transfers[0] != want[0] || claim.Transfers[1] != want[1] {
		t.Fatalf("transfers = %+v", claim.Transfers)
	}
}

// Claiming again the same day returns the same claim, with its first
// destination, and each call sends exactly one request: nothing is retried.
func TestDailyClaimsRepeatedClaimReturnsTheSameClaim(t *testing.T) {
	handler := &claimsHandler{}
	service := newDailyClaimsService(t, handler)
	first, err := service.Claim(context.Background(), ClaimDailyRewardParams{})
	if err != nil {
		t.Fatal(err)
	}
	other := codecs.FormatID(43)
	second, err := service.Claim(context.Background(), ClaimDailyRewardParams{SubAccountID: &other})
	if err != nil {
		t.Fatal(err)
	}
	if len(handler.claims) != 2 || handler.claims[0].GetSubaccountId() != 0 || handler.claims[1].GetSubaccountId() != 43 {
		t.Fatalf("claim requests = %v", handler.claims)
	}
	if second.ClaimID != first.ClaimID || second.SubaccountID != "" || first.SubaccountID != "" ||
		len(second.Transfers) != len(first.Transfers) || second.Transfers[0] != first.Transfers[0] || second.Transfers[1] != first.Transfers[1] {
		t.Fatalf("first %+v, second %+v", first, second)
	}
}

// An unknown claim outcome (Connect unavailable) is returned after one
// request, never retried, as an *errors.APIError naming the claim that
// errors.MutationOutcomeUnknown reports.
func TestDailyClaimsOutcomeUnknownIsNotRetriedAndNamesTheClaim(t *testing.T) {
	handler := &claimsHandler{claimErr: claimError(t, connect.CodeUnavailable, &claimsv1.ErrorDetail{Code: claimsv1.ErrorCode_ERROR_CODE_CLAIM_OUTCOME_UNKNOWN, ClaimId: "claim-1"})}
	_, err := newDailyClaimsService(t, handler).Claim(context.Background(), ClaimDailyRewardParams{})
	var apiErr *sdkerrors.APIError
	if !errors.As(err, &apiErr) || apiErr.Code != sdkerrors.CodeClaimOutcomeUnknown || apiErr.ClaimID != "claim-1" {
		t.Fatalf("err = %#v", err)
	}
	if !sdkerrors.MutationOutcomeUnknown(err) || sdkerrors.IsRetryable(err) {
		t.Fatalf("outcome unknown %v retryable %v", sdkerrors.MutationOutcomeUnknown(err), sdkerrors.IsRetryable(err))
	}
	if len(handler.claims) != 1 {
		t.Fatalf("claim requests = %d, want 1", len(handler.claims))
	}
}

// Claims error codes reach the SDK's normal error types, each after one
// request.
func TestDailyClaimsServiceErrorsMapToSDKErrors(t *testing.T) {
	for _, tc := range []struct {
		name  string
		code  connect.Code
		claim claimsv1.ErrorCode
		check func(error) bool
	}{
		{"no reward today", connect.CodeFailedPrecondition, claimsv1.ErrorCode_ERROR_CODE_CLAIM_UNAVAILABLE, func(err error) bool {
			var apiErr *sdkerrors.APIError
			return errors.As(err, &apiErr) && apiErr.Code == sdkerrors.CodeClaimUnavailable && !sdkerrors.IsRetryable(err)
		}},
		{"social verification", connect.CodeFailedPrecondition, claimsv1.ErrorCode_ERROR_CODE_SOCIAL_VERIFICATION_REQUIRED, func(err error) bool {
			var apiErr *sdkerrors.APIError
			return errors.As(err, &apiErr) && apiErr.Code == sdkerrors.CodeSocialVerificationRequired
		}},
		{"payouts paused", connect.CodeUnavailable, claimsv1.ErrorCode_ERROR_CODE_CLAIM_PAYOUT_UNAVAILABLE, func(err error) bool {
			var apiErr *sdkerrors.APIError
			return errors.As(err, &apiErr) && apiErr.Code == sdkerrors.CodeClaimPayoutUnavailable &&
				!sdkerrors.MutationOutcomeUnknown(err) && !sdkerrors.IsRetryable(err)
		}},
		{"temporarily unavailable", connect.CodeUnavailable, claimsv1.ErrorCode_ERROR_CODE_CLAIM_TEMPORARILY_UNAVAILABLE, func(err error) bool {
			var apiErr *sdkerrors.APIError
			return errors.As(err, &apiErr) && apiErr.Code == sdkerrors.CodeClaimTemporarilyUnavailable &&
				!sdkerrors.MutationOutcomeUnknown(err) && sdkerrors.IsRetryable(err)
		}},
		// A typed code answered unavailable changed nothing: the server's
		// decision, to retry later.
		{"service unavailable", connect.CodeUnavailable, claimsv1.ErrorCode_ERROR_CODE_SERVICE_UNAVAILABLE, func(err error) bool {
			var serverErr *sdkerrors.ServerError
			return errors.As(err, &serverErr) && serverErr.Code == "ERROR_CODE_SERVICE_UNAVAILABLE" &&
				!sdkerrors.MutationOutcomeUnknown(err) && sdkerrors.IsRetryable(err)
		}},
		{"rate limited", connect.CodeResourceExhausted, claimsv1.ErrorCode_ERROR_CODE_RATE_LIMIT_EXCEEDED, func(err error) bool {
			var rateErr *sdkerrors.RateLimitError
			return errors.As(err, &rateErr) && rateErr.Code == "ERROR_CODE_RATE_LIMIT_EXCEEDED"
		}},
		{"sub-account not owned", connect.CodeNotFound, claimsv1.ErrorCode_ERROR_CODE_SUBACCOUNT_NOT_FOUND, func(err error) bool {
			var apiErr *sdkerrors.APIError
			return errors.As(err, &apiErr) && apiErr.Code == "ERROR_CODE_SUBACCOUNT_NOT_FOUND"
		}},
		{"claim not permitted", connect.CodePermissionDenied, claimsv1.ErrorCode_ERROR_CODE_PERMISSION_DENIED, func(err error) bool {
			var authErr *sdkerrors.AuthError
			return errors.As(err, &authErr) && authErr.Code == "ERROR_CODE_PERMISSION_DENIED"
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			handler := &claimsHandler{claimErr: claimError(t, tc.code, &claimsv1.ErrorDetail{Code: tc.claim})}
			_, err := newDailyClaimsService(t, handler).Claim(context.Background(), ClaimDailyRewardParams{})
			if !tc.check(err) {
				t.Fatalf("err = %#v", err)
			}
			if len(handler.claims) != 1 {
				t.Fatalf("claim requests = %d, want 1", len(handler.claims))
			}
		})
	}
}

// The payout delay refusals read the same from a REST problem: a known
// outcome. CLAIM_TEMPORARILY_UNAVAILABLE ("Please try again later.") is
// retryable; CLAIM_PAYOUT_UNAVAILABLE, whose claim is kept, is not.
func TestDailyClaimsRESTPayoutDelayRefusalsHaveAKnownOutcome(t *testing.T) {
	for _, code := range []string{"CLAIM_TEMPORARILY_UNAVAILABLE", "CLAIM_PAYOUT_UNAVAILABLE"} {
		t.Run(code, func(t *testing.T) {
			requests := 0
			rest := newDailyClaimsServiceBehind(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				requests++
				w.Header().Set("Content-Type", "application/problem+json")
				w.WriteHeader(http.StatusServiceUnavailable)
				_, _ = w.Write([]byte(`{"title":"Service Unavailable","status":503,"detail":"refused","code":"` + code + `"}`))
			}))
			_, err := rest.Claim(context.Background(), ClaimDailyRewardParams{})
			var apiErr *sdkerrors.APIError
			if !errors.As(err, &apiErr) || apiErr.Code != "ERROR_CODE_"+code ||
				sdkerrors.MutationOutcomeUnknown(err) || sdkerrors.IsRetryable(err) != (code == "CLAIM_TEMPORARILY_UNAVAILABLE") {
				t.Fatalf("err = %#v", err)
			}
			if requests != 1 {
				t.Fatalf("requests = %d, want 1", requests)
			}
		})
	}
}

// A key without the permission is refused with AUTH_API_KEY_ACCESS_DENIED,
// over ConnectRPC as from a REST problem, and the message names the
// permission.
func TestDailyClaimsPermissionRefusal(t *testing.T) {
	denied := func(permission string) error {
		return claimError(t, connect.CodePermissionDenied, &authv1.AuthErrorDetail{
			Code:    authv1.AuthErrorCode_AUTH_API_KEY_ACCESS_DENIED,
			Message: "api key policy does not grant " + permission,
		})
	}
	handler := &claimsHandler{statusErr: denied("READ_DAILY_CLAIMS"), claimErr: denied("CLAIM_DAILY_REWARD")}
	service := newDailyClaimsService(t, handler)
	_, statusErr := service.GetStatus(context.Background())
	_, claimErr := service.Claim(context.Background(), ClaimDailyRewardParams{})
	for permission, err := range map[string]error{"READ_DAILY_CLAIMS": statusErr, "CLAIM_DAILY_REWARD": claimErr} {
		if sdkerrors.AuthErrorCode(err) != "AUTH_API_KEY_ACCESS_DENIED" || sdkerrors.IsRetryable(err) || !errors.Is(err, sdkerrors.ErrPolyester) {
			t.Fatalf("%s: err = %#v", permission, err)
		}
		if got := err.Error(); got != "api key policy does not grant "+permission {
			t.Fatalf("%s: message %q", permission, got)
		}
	}
	if handler.statuses != 1 || len(handler.claims) != 1 {
		t.Fatalf("status reads %d, claims %d", handler.statuses, len(handler.claims))
	}

	rest := newDailyClaimsServiceBehind(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/problem+json")
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`{"title":"Forbidden","status":403,"detail":"api key policy does not grant CLAIM_DAILY_REWARD","code":"AUTH_API_KEY_ACCESS_DENIED"}`))
	}))
	_, err := rest.Claim(context.Background(), ClaimDailyRewardParams{})
	if sdkerrors.AuthErrorCode(err) != "AUTH_API_KEY_ACCESS_DENIED" || sdkerrors.AnswerStatus(err) != http.StatusForbidden || sdkerrors.IsRetryable(err) {
		t.Fatalf("REST refusal: err = %#v", err)
	}
}

// A destination that is not a canonical public ID is refused before sending,
// never sent as the main account.
func TestDailyClaimsClaimRefusesAnInvalidDestination(t *testing.T) {
	handler := &claimsHandler{}
	service := newDailyClaimsService(t, handler)
	for _, sub := range []string{"", " ", "1", "0", "not-an-id"} {
		_, err := service.Claim(context.Background(), ClaimDailyRewardParams{SubAccountID: &sub})
		var validation *sdkerrors.ValidationError
		if !errors.As(err, &validation) {
			t.Fatalf("sub-account %q: err = %v", sub, err)
		}
	}
	if len(handler.claims) != 0 {
		t.Fatalf("sent %d claims", len(handler.claims))
	}
}

// A claim reply without its claim ID, or with a campaign without its ID, is
// a response contract error, never a claim with an empty ID.
func TestDailyClaimsClaimRefusesAReplyWithoutItsIDs(t *testing.T) {
	for name, reply := range map[string]*claimsv1.ClaimDailyRewardResponse{
		"claim_id":    {State: claimsv1.DailyClaimState_CLAIM_PROCESSING},
		"campaign_id": {ClaimId: "claim-1", Campaign: &claimsv1.ClaimCampaign{Name: "x"}},
	} {
		handler := &claimsHandler{created: reply}
		_, err := newDailyClaimsService(t, handler).Claim(context.Background(), ClaimDailyRewardParams{})
		var contractErr *sdkerrors.ResponseContractError
		if !errors.As(err, &contractErr) {
			t.Fatalf("%s: err = %v", name, err)
		}
	}
}

// CLAIM_OUTCOME_UNKNOWN keeps its claim whatever shape the answer takes: a
// typed detail under a code-only ConnectRPC message, or a REST problem.
func TestDailyClaimsOutcomeUnknownKeepsItsClaimOnEveryShape(t *testing.T) {
	check := func(t *testing.T, err error) {
		t.Helper()
		var apiErr *sdkerrors.APIError
		if !errors.As(err, &apiErr) || apiErr.Code != sdkerrors.CodeClaimOutcomeUnknown || apiErr.ClaimID != "clm_1" ||
			!sdkerrors.MutationOutcomeUnknown(err) || sdkerrors.IsRetryable(err) {
			t.Fatalf("err = %#v", err)
		}
	}
	for _, message := range []string{"ERROR_CODE_CLAIM_OUTCOME_UNKNOWN", "CLAIM_OUTCOME_UNKNOWN"} {
		t.Run("connect "+message, func(t *testing.T) {
			connectErr := connect.NewError(connect.CodeUnavailable, errors.New(message))
			detail, err := connect.NewErrorDetail(&claimsv1.ErrorDetail{
				Code: claimsv1.ErrorCode_ERROR_CODE_CLAIM_OUTCOME_UNKNOWN, ClaimId: "clm_1",
			})
			if err != nil {
				t.Fatal(err)
			}
			connectErr.AddDetail(detail)
			_, err = newDailyClaimsService(t, &claimsHandler{claimErr: connectErr}).Claim(context.Background(), ClaimDailyRewardParams{})
			check(t, err)
		})
	}
	for _, status := range []int{http.StatusServiceUnavailable, http.StatusGatewayTimeout} {
		t.Run("rest "+http.StatusText(status), func(t *testing.T) {
			rest := newDailyClaimsServiceBehind(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "application/problem+json")
				w.WriteHeader(status)
				_, _ = w.Write([]byte(`{"status":503,"detail":"claim payout result is not confirmed yet","code":"CLAIM_OUTCOME_UNKNOWN","claim_id":"clm_1"}`))
			}))
			_, err := rest.Claim(context.Background(), ClaimDailyRewardParams{})
			check(t, err)
		})
	}
}

// A typed claims detail answered at HTTP 504 keeps its code and claim,
// whether the ConnectRPC message is human text or the bare code.
func TestDailyClaimsTypedOutcomeUnknownAt504KeepsItsClaim(t *testing.T) {
	detail, err := proto.Marshal(&claimsv1.ErrorDetail{
		Code: claimsv1.ErrorCode_ERROR_CODE_CLAIM_OUTCOME_UNKNOWN, ClaimId: "clm_1",
	})
	if err != nil {
		t.Fatal(err)
	}
	value := base64.RawStdEncoding.EncodeToString(detail)
	for _, message := range []string{"claim payout result is not confirmed yet", "ERROR_CODE_CLAIM_OUTCOME_UNKNOWN"} {
		t.Run(message, func(t *testing.T) {
			requests := 0
			rest := newDailyClaimsServiceBehind(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				requests++
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusGatewayTimeout)
				_, _ = w.Write([]byte(`{"code":"unavailable","message":"` + message + `","details":[{"type":"claims.v1.ErrorDetail","value":"` + value + `"}]}`))
			}))
			_, err := rest.Claim(context.Background(), ClaimDailyRewardParams{})
			var apiErr *sdkerrors.APIError
			if !errors.As(err, &apiErr) || apiErr.Code != sdkerrors.CodeClaimOutcomeUnknown || apiErr.ClaimID != "clm_1" ||
				!sdkerrors.MutationOutcomeUnknown(err) || sdkerrors.IsRetryable(err) {
				t.Fatalf("err = %#v", err)
			}
			if requests != 1 {
				t.Fatalf("requests = %d, want 1", requests)
			}
		})
	}
}
