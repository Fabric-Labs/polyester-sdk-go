package services

import (
	sdkerrors "github.com/Fabric-Labs/polyester-sdk-go/errors"
	"github.com/Fabric-Labs/polyester-sdk-go/models"
)

// dryRunOption reads a write's trailing options: at most one, whose DryRun
// asks for a dry run.
func dryRunOption(operation string, opts []models.DryRunOptions) (bool, error) {
	switch len(opts) {
	case 0:
		return false, nil
	case 1:
		return opts[0].DryRun, nil
	default:
		return false, &sdkerrors.ValidationError{Msg: operation + " accepts at most one DryRunOptions value"}
	}
}

// dryRunAnswered refuses a dry run answered without what it would do: the
// reply would read as a write that was made.
func dryRunAnswered(operation string, dryRun bool, result *models.DryRunResult) error {
	if dryRun && result == nil {
		return &sdkerrors.ResponseContractError{Operation: operation, Msg: "dry run answered without dry_run_result"}
	}
	return nil
}
