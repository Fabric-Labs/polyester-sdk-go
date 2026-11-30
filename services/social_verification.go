package services

import (
	"context"
	"strconv"
	"strings"

	"github.com/Fabric-Labs/polyester-sdk-go/codecs/decode"
	"github.com/Fabric-Labs/polyester-sdk-go/errors"
	authv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/auth/v1"
	"github.com/Fabric-Labs/polyester-sdk-go/gen/auth/v1/authv1connect"
	"github.com/Fabric-Labs/polyester-sdk-go/models"
	"github.com/Fabric-Labs/polyester-sdk-go/transport"
)

type SocialVerificationService struct {
	transport *transport.Factory
}

func NewSocialVerificationService(factory *transport.Factory) *SocialVerificationService {
	return &SocialVerificationService{transport: factory}
}

func (s *SocialVerificationService) client() authv1connect.SocialVerificationServiceClient {
	return authv1connect.NewSocialVerificationServiceClient(s.transport.HTTP, s.transport.Config.APIURL, s.transport.ConnectOptions(true)...)
}

func startSocialVerificationRequest(provider, method, handle string) (*authv1.StartSocialVerificationRequest, error) {
	providerValue, err := providerEnum(provider)
	if err != nil {
		return nil, err
	}
	methodValue, err := methodEnum(method)
	if err != nil {
		return nil, err
	}
	return &authv1.StartSocialVerificationRequest{Provider: providerValue, Method: methodValue, Handle: handle}, nil
}

// Start begins verifying provider ("twitter", "discord" or "telegram").
// method is "profile", "channel" or "dm", or "" for the server's default;
// any other provider or method is refused before sending.
func (s *SocialVerificationService) Start(ctx context.Context, provider, method, handle string) (models.ApiData, error) {
	req, err := startSocialVerificationRequest(provider, method, handle)
	if err != nil {
		return models.ApiData{}, err
	}
	return UnaryAuth(ctx, s.transport, s.client().StartSocialVerification, req, func(msg *authv1.StartSocialVerificationResponse) models.ApiData {
		return decode.APIDataFromProtoMust(msg)
	})
}

func (s *SocialVerificationService) MarkReady(ctx context.Context, provider string) (models.ApiData, error) {
	providerValue, err := providerEnum(provider)
	if err != nil {
		return models.ApiData{}, err
	}
	req := &authv1.SocialVerificationReadyRequest{Provider: providerValue}
	return UnaryAuth(ctx, s.transport, s.client().SocialVerificationReady, req, func(msg *authv1.SocialVerificationReadyResponse) models.ApiData {
		return decode.APIDataFromProtoMust(msg)
	})
}

// Get returns the account's verification for provider ("twitter", "discord"
// or "telegram"). A Telegram link waiting for the user to confirm the
// Telegram account reads STATUS_AWAITING_CONFIRMATION with the handle of the
// Telegram account that sent the code; starting, marking ready, confirming
// and unlinking need an interactive session. An API key needs
// READ_SOCIAL_VERIFICATION on its policy and must be scoped to the main
// account; it reads the link status only (provider, method, handle, status and
// verified time), and every other field is empty.
func (s *SocialVerificationService) Get(ctx context.Context, provider string) (models.ApiData, error) {
	providerValue, err := providerEnum(provider)
	if err != nil {
		return models.ApiData{}, err
	}
	req := &authv1.GetSocialVerificationRequest{Provider: providerValue}
	return UnaryAuth(ctx, s.transport, s.client().GetSocialVerification, req, func(msg *authv1.GetSocialVerificationResponse) models.ApiData {
		return decode.APIDataFromProtoMust(msg)
	})
}

// providerEnum reads a provider, in any case. Any other value, "" included,
// is refused: the unspecified provider names no verification.
func providerEnum(v string) (authv1.SocialProvider, error) {
	switch strings.ToLower(v) {
	case "twitter":
		return authv1.SocialProvider_TWITTER, nil
	case "discord":
		return authv1.SocialProvider_DISCORD, nil
	case "telegram":
		return authv1.SocialProvider_TELEGRAM, nil
	default:
		return authv1.SocialProvider_PROVIDER_UNSPECIFIED, &errors.ValidationError{
			Msg: "provider must be twitter, discord or telegram; got " + strconv.Quote(v),
		}
	}
}

// methodEnum reads a verification method, in any case; "" leaves it to the
// server's default. Any other value is refused, never sent as unspecified.
func methodEnum(v string) (authv1.SocialVerificationMethod, error) {
	switch strings.ToLower(v) {
	case "":
		return authv1.SocialVerificationMethod_METHOD_UNSPECIFIED, nil
	case "profile":
		return authv1.SocialVerificationMethod_METHOD_PROFILE, nil
	case "channel":
		return authv1.SocialVerificationMethod_METHOD_CHANNEL, nil
	case "dm":
		return authv1.SocialVerificationMethod_METHOD_DM, nil
	default:
		return authv1.SocialVerificationMethod_METHOD_UNSPECIFIED, &errors.ValidationError{
			Msg: "method must be profile, channel or dm, or empty for the server default; got " + strconv.Quote(v),
		}
	}
}
