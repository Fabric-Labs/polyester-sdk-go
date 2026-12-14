package polyester

import (
	"context"
	stderrors "errors"
	"net/http"
	"slices"
	"strings"
	"testing"

	"connectrpc.com/connect"
	"github.com/Fabric-Labs/polyester-sdk-go/auth"
	sdkerrors "github.com/Fabric-Labs/polyester-sdk-go/errors"
	transferv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/transfer/v1"
	"github.com/Fabric-Labs/polyester-sdk-go/gen/transfer/v1/transferv1connect"
	"github.com/Fabric-Labs/polyester-sdk-go/internal/hardening"
	"github.com/Fabric-Labs/polyester-sdk-go/services"
	"google.golang.org/protobuf/proto"
)

const dustRefusalMessage = "selected balances do not convert as dust: asset ids 1, 12"

// dustRefusalAPI refuses every quote with err.
type dustRefusalAPI struct {
	transferv1connect.UnimplementedDustConversionServiceHandler
	err error
}

func (a *dustRefusalAPI) QuoteDustConversion(context.Context, *connect.Request[transferv1.QuoteDustConversionRequest]) (*connect.Response[transferv1.QuoteDustConversionResponse], error) {
	return nil, a.err
}

// dustRefusal is a ConnectRPC refusal with code and details.
func dustRefusal(code transferv1.ErrorCode, details ...proto.Message) error {
	err := connect.NewError(connect.CodeFailedPrecondition, stderrors.New(dustRefusalMessage))
	for _, msg := range append([]proto.Message{&transferv1.ErrorDetail{Code: code}}, details...) {
		detail, detailErr := connect.NewErrorDetail(msg)
		if detailErr != nil {
			panic(detailErr)
		}
		err.AddDetail(detail)
	}
	return err
}

func dustNotEligibleDetail(sources ...*transferv1.DustIneligibleSource) *transferv1.DustNotEligibleDetail {
	return &transferv1.DustNotEligibleDetail{Sources: sources}
}

func dustSource(assetID uint32, eligibility transferv1.DustAssetEligibility) *transferv1.DustIneligibleSource {
	return &transferv1.DustIneligibleSource{AssetId: assetID, Eligibility: eligibility}
}

// quoteRefusal quotes a selection against handler and returns the
// *errors.APIError it is refused with.
func quoteRefusal(t *testing.T, handler http.Handler) *sdkerrors.APIError {
	t.Helper()
	srv := hardening.NewTestServer(handler)
	t.Cleanup(srv.Close)
	keypair := auth.GenerateEd25519Keypair()
	client, err := New(Config{APIURL: srv.URL, APIKeyID: "ak_dust", APIPrivateKey: keypair.SecretKeyHex, SkipCatalogHydration: true})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = client.Close() })
	_, err = client.DustConversions.QuoteWith(context.Background(), services.QuoteDustParams{TargetAssetID: 1, SourceAssetIDs: []uint32{1, 12}})
	var apiErr *sdkerrors.APIError
	if !stderrors.As(err, &apiErr) {
		t.Fatalf("err = %T %v, want an *errors.APIError", err, err)
	}
	return apiErr
}

func connectDustRefusal(t *testing.T, err error) *sdkerrors.APIError {
	t.Helper()
	mux := http.NewServeMux()
	path, handler := transferv1connect.NewDustConversionServiceHandler(&dustRefusalAPI{err: err})
	mux.Handle(path, handler)
	return quoteRefusal(t, mux)
}

// A DUST_NOT_ELIGIBLE refusal names each refused balance and why, from its
// DustNotEligibleDetail, in the order the detail lists them.
func TestDustNotEligibleRefusalNamesEachRefusedBalance(t *testing.T) {
	apiErr := connectDustRefusal(t, dustRefusal(transferv1.ErrorCode_ERROR_CODE_DUST_NOT_ELIGIBLE, dustNotEligibleDetail(
		dustSource(1, transferv1.DustAssetEligibility_DUST_ASSET_ELIGIBILITY_TARGET_ASSET),
		dustSource(12, transferv1.DustAssetEligibility_DUST_ASSET_ELIGIBILITY_TRADABLE),
	)))
	want := []sdkerrors.DustIneligibleSource{{AssetID: 1, Eligibility: "target_asset"}, {AssetID: 12, Eligibility: "tradable"}}
	if apiErr.Code != "ERROR_CODE_DUST_NOT_ELIGIBLE" || !slices.Equal(apiErr.DustNotEligible, want) {
		t.Fatalf("code %q, DustNotEligible %+v, want %+v", apiErr.Code, apiErr.DustNotEligible, want)
	}
	if !strings.Contains(apiErr.Error(), dustRefusalMessage) {
		t.Fatalf("message = %q", apiErr.Error())
	}
}

// An eligibility newer than this SDK reads "unknown(n)", as a balance's does,
// and never fails the refusal.
func TestDustNotEligibleRefusalReadsAnUnknownEligibility(t *testing.T) {
	apiErr := connectDustRefusal(t, dustRefusal(transferv1.ErrorCode_ERROR_CODE_DUST_NOT_ELIGIBLE, dustNotEligibleDetail(
		dustSource(1, transferv1.DustAssetEligibility_DUST_ASSET_ELIGIBILITY_TRADABLE),
		dustSource(12, transferv1.DustAssetEligibility(99)),
	)))
	want := []sdkerrors.DustIneligibleSource{{AssetID: 1, Eligibility: "tradable"}, {AssetID: 12, Eligibility: "unknown(99)"}}
	if apiErr.Code != "ERROR_CODE_DUST_NOT_ELIGIBLE" || !slices.Equal(apiErr.DustNotEligible, want) {
		t.Fatalf("code %q, DustNotEligible %+v, want %+v", apiErr.Code, apiErr.DustNotEligible, want)
	}
}

// Without the detail, and for every other refusal, DustNotEligible is nil.
func TestDustNotEligibleIsNilWithoutItsDetail(t *testing.T) {
	for name, err := range map[string]error{
		"DUST_NOT_ELIGIBLE without its detail": dustRefusal(transferv1.ErrorCode_ERROR_CODE_DUST_NOT_ELIGIBLE),
		"DUST_QUOTE_EXPIRED":                   dustRefusal(transferv1.ErrorCode_ERROR_CODE_DUST_QUOTE_EXPIRED),
	} {
		apiErr := connectDustRefusal(t, err)
		if apiErr.DustNotEligible != nil {
			t.Fatalf("%s: DustNotEligible = %+v, want nil", name, apiErr.DustNotEligible)
		}
	}
}

// A REST problem carries no DustNotEligibleDetail: the refusal keeps its code
// and message, which names the refused IDs, and DustNotEligible is nil.
func TestDustNotEligibleRESTProblemNamesNoBalance(t *testing.T) {
	apiErr := quoteRefusal(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/problem+json")
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"status":400,"code":"DUST_NOT_ELIGIBLE","detail":"` + dustRefusalMessage + `"}`))
	}))
	if apiErr.Code != "ERROR_CODE_DUST_NOT_ELIGIBLE" || apiErr.DustNotEligible != nil || !strings.Contains(apiErr.Error(), dustRefusalMessage) {
		t.Fatalf("code %q, DustNotEligible %+v, message %q", apiErr.Code, apiErr.DustNotEligible, apiErr.Error())
	}
}

// A payout that rounds down to zero names no balance: DustPayoutRoundsToZero
// is true and DustNotEligible empty but not nil.
func TestDustPayoutRoundsToZeroNamesNoBalance(t *testing.T) {
	apiErr := connectDustRefusal(t, dustRefusal(transferv1.ErrorCode_ERROR_CODE_DUST_NOT_ELIGIBLE, &transferv1.DustNotEligibleDetail{PayoutRoundsToZero: true}))
	if apiErr.Code != "ERROR_CODE_DUST_NOT_ELIGIBLE" || !apiErr.DustPayoutRoundsToZero || apiErr.DustNotEligible == nil || len(apiErr.DustNotEligible) != 0 {
		t.Fatalf("code %q, DustPayoutRoundsToZero %v, DustNotEligible %#v", apiErr.Code, apiErr.DustPayoutRoundsToZero, apiErr.DustNotEligible)
	}
}

// Refused balances, a refusal without the detail and another refusal do not
// read as a payout rounding to zero.
func TestDustPayoutRoundsToZeroIsFalseOtherwise(t *testing.T) {
	for name, err := range map[string]error{
		"refused balances": dustRefusal(transferv1.ErrorCode_ERROR_CODE_DUST_NOT_ELIGIBLE, dustNotEligibleDetail(
			dustSource(12, transferv1.DustAssetEligibility_DUST_ASSET_ELIGIBILITY_TRADABLE),
		)),
		"DUST_NOT_ELIGIBLE without its detail": dustRefusal(transferv1.ErrorCode_ERROR_CODE_DUST_NOT_ELIGIBLE),
		"DUST_QUOTE_EXPIRED":                   dustRefusal(transferv1.ErrorCode_ERROR_CODE_DUST_QUOTE_EXPIRED),
	} {
		if apiErr := connectDustRefusal(t, err); apiErr.DustPayoutRoundsToZero {
			t.Fatalf("%s: DustPayoutRoundsToZero is true", name)
		}
	}
}
