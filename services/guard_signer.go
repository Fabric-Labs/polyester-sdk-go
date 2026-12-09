package services

import (
	"context"
	"fmt"

	"connectrpc.com/connect"

	"github.com/Fabric-Labs/polyester-sdk-go/codecs"
	"github.com/Fabric-Labs/polyester-sdk-go/codecs/decode"
	"github.com/Fabric-Labs/polyester-sdk-go/errors"
	guardv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/chain/guard/v1"
	"github.com/Fabric-Labs/polyester-sdk-go/gen/chain/guard/v1/chainguardv1connect"
	"github.com/Fabric-Labs/polyester-sdk-go/internal/localrefusal"
	"github.com/Fabric-Labs/polyester-sdk-go/models"
	"github.com/Fabric-Labs/polyester-sdk-go/transport"
)

type GuardSignerService struct {
	transport *transport.Factory
	scoped    ScopedSubAccount
}

func NewGuardSignerService(factory *transport.Factory, defaultSubAccountID *string) *GuardSignerService {
	return &GuardSignerService{transport: factory, scoped: ScopedSubAccount{DefaultSubAccountID: defaultSubAccountID}}
}

func (s *GuardSignerService) client() chainguardv1connect.GuardSignerServiceClient {
	return chainguardv1connect.NewGuardSignerServiceClient(s.transport.HTTP, s.transport.Config.APIURL, s.transport.ConnectOptions(true)...)
}

func (s *GuardSignerService) CreateWallet(ctx context.Context, account AccountScope, subAccountID *string) (models.CreateGuardSignerWalletResult, error) {
	req := &guardv1.CreateGuardSignerWalletRequest{}
	if err := s.scoped.ApplyOptionalSubaccountID(&req.SubaccountId, account, subAccountID); err != nil {
		return models.CreateGuardSignerWalletResult{}, err
	}
	return UnaryAuth(ctx, s.transport, s.client().CreateGuardSignerWallet, req, decode.CreateWalletFromProto)
}

// GetStatus reads the Guard Signer status of the account or a sub-account.
// An API key needs READ_GUARD_SIGNER_STATUS on its policy. A key is refused
// (permission_denied, AUTH_API_KEY_ACCESS_DENIED) for a sub-account another
// main account owns, even when it is shared with the key's main account: use
// a key of the owning main account.
func (s *GuardSignerService) GetStatus(ctx context.Context, account AccountScope, subAccountID *string) (*models.GuardSignerStatus, error) {
	req := &guardv1.GetGuardSignerStatusRequest{}
	if err := s.scoped.ApplyOptionalSubaccountID(&req.SubaccountId, account, subAccountID); err != nil {
		return nil, err
	}
	return UnaryAuth(ctx, s.transport, s.client().GetGuardSignerStatus, req, decode.StatusFromProto)
}

func (s *GuardSignerService) SignProtectedAction(ctx context.Context, action string, account AccountScope, subAccountID *string, externalPolychainChainID *int, externalAddresses, internalAddresses []string, whitelistRequired *bool) (*models.GuardApproval, error) {
	args, err := codecs.ProtectedActionArgsToProto(
		externalPolychainChainID,
		externalAddresses,
		internalAddresses,
		whitelistRequired,
	)
	if err != nil {
		return nil, err
	}
	protected, err := codecs.ProtectedActionFromLabel(action)
	if err != nil {
		return nil, err
	}
	req := &guardv1.SignProtectedActionRequest{
		Action: protected,
		Args:   args,
	}
	if err := s.scoped.ApplyOptionalSubaccountID(&req.SubaccountId, account, subAccountID); err != nil {
		return nil, err
	}
	return UnaryAuth(ctx, s.transport, s.client().SignProtectedAction, req, decode.SignProtectedActionFromProto)
}

// BatchSignProtectedActions signs up to BatchSignProtectedActionsMax (20)
// protected actions in one request, one map per action. Before sending, it
// refuses what the request can't carry, with *errors.ValidationError and no
// code: a nil action ("actions[i]: each batch sign protected actions item
// must be a map, not nil", checked for every action first), an action's own
// scope, an action label that names no action or is no string, and an
// external chain ID out of range. It then refuses what the contract's request
// validation refuses, as the API does, with code invalid_argument and one
// violation in protovalidate's words: no action or more than 20
// (repeated.min_items / repeated.max_items on actions), then the first action
// whose action is missing, empty or unspecified (required on
// actions[i].action, "actions[i]: action is required"). The sub-account
// comes after all of them.
func (s *GuardSignerService) BatchSignProtectedActions(ctx context.Context, actions []map[string]any, account AccountScope, subAccountID *string) (models.BatchSignProtectedActionsResult, error) {
	req, err := batchSignRequest(actions)
	if err != nil {
		return models.BatchSignProtectedActionsResult{}, err
	}
	if err := s.scoped.ApplyOptionalSubaccountID(&req.SubaccountId, account, subAccountID); err != nil {
		return models.BatchSignProtectedActionsResult{}, err
	}
	return UnaryAuth(ctx, s.transport, s.client().BatchSignProtectedActions, req, decode.BatchSignFromProto)
}

// batchSignRequest is the request BatchSignProtectedActions sends for
// actions, or the refusal of what the request can't carry or its contract
// refuses, in the API's order; the sub-account is checked after it.
func batchSignRequest(actions []map[string]any) (*guardv1.BatchSignProtectedActionsRequest, error) {
	for i, item := range actions {
		if item == nil {
			return nil, &errors.ValidationError{
				Msg: fmt.Sprintf("actions[%d]: each batch sign protected actions item must be a map, not nil", i),
			}
		}
	}
	items := make([]*guardv1.BatchSignProtectedActionItem, 0, len(actions))
	missingAction := -1
	for i, item := range actions {
		parsed, err := codecs.BatchProtectedActionFromMap(item)
		if err != nil {
			return nil, err
		}
		encoded, err := codecs.BatchProtectedActionItemToProto(parsed)
		if err != nil {
			return nil, err
		}
		if encoded.GetAction() == guardv1.ProtectedAction_PROTECTED_ACTION_UNSPECIFIED && missingAction < 0 {
			missingAction = i
		}
		items = append(items, encoded)
	}
	req := &guardv1.BatchSignProtectedActionsRequest{Actions: items}
	// The request's own rules, then each action's, as its validation reads
	// them: the list's bounds before any action.
	switch {
	case len(items) < codecs.BatchSignProtectedActionsMin:
		return nil, localrefusal.Contract(connect.CodeInvalidArgument,
			"BatchSignProtectedActions requires at least one action", req, "actions", "repeated.min_items")
	case len(items) > codecs.BatchSignProtectedActionsMax:
		return nil, localrefusal.Contract(connect.CodeInvalidArgument,
			fmt.Sprintf("BatchSignProtectedActions accepts at most %d actions; received %d", codecs.BatchSignProtectedActionsMax, len(items)),
			req, "actions", "repeated.max_items")
	case missingAction >= 0:
		return nil, localrefusal.Contract(connect.CodeInvalidArgument,
			fmt.Sprintf("actions[%d]: action is required", missingAction),
			req, fmt.Sprintf("actions[%d].action", missingAction), "required")
	}
	return req, nil
}

func (s *GuardSignerService) RotateWallet(ctx context.Context, account AccountScope, subAccountID *string) (models.RotateGuardSignerWalletResult, error) {
	req := &guardv1.RotateGuardSignerWalletRequest{}
	if err := s.scoped.ApplyOptionalSubaccountID(&req.SubaccountId, account, subAccountID); err != nil {
		return models.RotateGuardSignerWalletResult{}, err
	}
	return UnaryAuth(ctx, s.transport, s.client().RotateGuardSignerWallet, req, decode.RotateWalletFromProto)
}

func (s *GuardSignerService) ExportWallet(ctx context.Context, account AccountScope, subAccountID *string) (models.ExportGuardSignerWalletResult, error) {
	req := &guardv1.ExportGuardSignerWalletRequest{}
	if err := s.scoped.ApplyOptionalSubaccountID(&req.SubaccountId, account, subAccountID); err != nil {
		return models.ExportGuardSignerWalletResult{}, err
	}
	return UnaryAuth(ctx, s.transport, s.client().ExportGuardSignerWallet, req, decode.ExportWalletFromProto)
}
